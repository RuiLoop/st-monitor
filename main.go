package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"st-monitor/internal/appdata"
	"st-monitor/internal/config"
	"st-monitor/internal/httpclient"
	"st-monitor/internal/monitor"
	"st-monitor/internal/service"
	"st-monitor/internal/web"
)

var version = "dev"

func main() {
	addr := flag.String("addr", "127.0.0.1:8135", "Web 服务监听地址")
	outDir := flag.String("out-dir", "out", "录制文件保存目录")
	proxyAddr := flag.String("proxy", "", "HTTP/HTTPS 代理地址")
	showVersion := flag.Bool("v", false, "显示当前版本")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	dataDir, err := appdata.RelativeDirectory()
	if err != nil {
		log.Printf("初始化应用数据目录失败: %v", err)
		os.Exit(1)
	}
	monitorStorePath := filepath.Join(dataDir, "monitors.json")
	if err := appdata.MigrateFile("monitors.json", monitorStorePath); err != nil {
		log.Printf("迁移旧监控列表失败: %v", err)
		os.Exit(1)
	}

	client, err := httpclient.New(*proxyAddr, 20*time.Second)
	if err != nil {
		log.Printf("初始化 HTTP 客户端失败: %v", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	keys := config.MouflonKeys()
	svc := service.NewRecordingService(client, keys, *outDir, 3*time.Second)
	monitors, err := monitor.NewWithStore(client, svc, monitorStorePath)
	if err != nil {
		log.Printf("加载监控列表失败: %v", err)
		os.Exit(1)
	}
	monitors.Start(ctx, 3*time.Minute)
	srv := &http.Server{Addr: *addr, Handler: web.NewHandler(ctx, svc, monitors)}
	shutdownDone := make(chan struct{})
	go shutdownOnSignal(ctx, srv, svc, shutdownDone)

	log.Printf("Web 服务已启动: http://%s | 代理: %s | 输出目录: %s | 密钥数: %d | 监控数: %d", *addr, *proxyAddr, *outDir, len(keys), len(monitors.List()))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("HTTP 服务异常退出: %v", err)
		os.Exit(1)
	}
	<-shutdownDone
}

func shutdownOnSignal(ctx context.Context, srv *http.Server, svc *service.RecordingService, done chan<- struct{}) {
	defer close(done)
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	svc.StopAll()
}
