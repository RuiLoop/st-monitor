# st-monitor

ST Monitor 是一个面向 Stripchat 主播的直播监控与录制工具，提供 Web 控制台、自动录制和 HLS 直播片段下载功能。

程序会轮询主播状态，检测公开直播后可手动或自动开始录制。录制过程中会保存 fMP4 分片，任务停止或异常结束后再封装为可播放的 MP4 文件。

## 功能

- 实时监控 Stripchat 主播在线状态、公开房间状态和快照预览
- 手动添加、移除监控主播
- 手动开始或停止录制
- 开启自动录制：主播进入公开直播时自动录制，离线或离开公开房间时自动停止
- 通过 SSE 实时推送录制和监控状态
- 持久保存监控列表到本地 JSON 文件
- 自动选择合适的直播画质，并处理 Mouflon 加密 HLS 分片
- 偶尔发生的分片下载错误支持重试与连续错误自动停止
- 优先使用 ffmpeg 或 MP4Box 封装；外部工具不可用时回退到 Go 原生 MP4 重封装

## 环境要求

- 可访问 Stripchat 的网络环境
- 可选代理：支持 HTTP/HTTPS 代理
- 可选封装工具：`ffmpeg` 或 `MP4Box`

项目也包含 Go 原生 MP4 重封装逻辑，但安装 `ffmpeg` 可获得更稳定的封装兼容性。

> 建议将 `ffmpeg` 或 `MP4Box` 安装到系统的 PATH 路径中（例如 Linux/macOS 的 `/usr/local/bin` 或 Windows 的系统环境变量 `PATH`），并确认终端中可直接执行 `ffmpeg -version` 或 `MP4Box -version`。程序启动后会优先调用这些系统工具进行 MP4 封装。

## 快速开始

在命令行终端运行：

```bash
./st-monitor -proxy http://127.0.0.1:7890
```

启动后访问：

```text
http://127.0.0.1:8135
```

## 桌面版

桌面版使用 Wails 3.1，将现有 Go Web handler 直接接入原生 WebView，不额外监听本地端口。命令行版仍可按上面的方式单独运行。

先安装 Wails 3 CLI：

```bash
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
```

开发和构建桌面版：

```bash
cd cmd/desktop
export WAILS_EXP_USE_WAKE=1
wails3 dev
wails3 build macos-arm64
```

Wails 需要各操作系统对应的原生 WebView 构建依赖。桌面版的 JSON 数据保存在系统用户配置目录下的 `st-monitor` 子目录中，包括 `monitors.json`、`model-cache.json` 和 `desktop-settings.json`；旧版工作目录中的 `model-cache.json` 会迁入此处。命令行版则将 `monitors.json` 和 `model-cache.json` 保存在启动目录下的 `./data/` 中；旧版放在启动目录根部的 JSON 文件会迁入 `./data/`，不会覆盖已有文件。桌面程序首次启动时需要设置代理地址和录制保存目录；之后启动将直接进入控制台。可在控制台左下角的“设置”按钮中修改这两项；设置有变化时会保存并重启录制服务。`-proxy` 和 `-out-dir` 启动参数可用于覆盖本次启动设置；桌面版不需要设置 `-addr`。

关闭桌面窗口时，程序会先停止所有录制任务并等待 MP4 封装完成，然后退出。

macOS arm64 构建使用 ad-hoc 签名以避免未签名应用导致的“已损坏”提示，但没有 Apple Developer ID 签名或公证；首次打开时 macOS 仍可能显示安全确认。

录制文件保存在默认目录或通过 `-out-dir`、桌面设置指定的目录中。

## 命令行参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-addr` | `127.0.0.1:8135` | Web 服务监听地址 |
| `-out-dir` | `out` | MP4 和临时录制文件的输出目录 |
| `-proxy` | 空 | HTTP/HTTPS 代理地址；设置后使用指定代理 |
| `-v` | 关闭 | 输出当前版本后退出 |

也可以查看全部参数：

```bash
./st-monitor -h
```

## 使用方式

1. 打开 Web 控制台。
2. 在“ST 监控”中输入 Stripchat 主播用户名并添加监控。
3. 使用“开始录制”手动启动录制。
4. 或开启“自动录制”，让主播公开直播时自动录制。
5. 停止任务后，程序会关闭分片文件并封装为 MP4。

监控信息每 3 分钟刷新一次（与录制任务状态同步）。页面会通过 SSE 实时更新；浏览器也可以使用“手动拉取”立即刷新。

封装完成后，最终 MP4 位于 `-out-dir` 指定的目录。录制中的碎片位于该目录下的 `.partial` 子目录。

## 常见问题

### 无法访问 Stripchat 或收到 HTTP 403

- 检查代理是否可用以及 `-proxy` 参数是否正确。
- 检查代理出口是否能够访问 Stripchat。
- 重新启动程序以重新建立 Cookie 会话。

### 已开始录制但没有生成 MP4

- 录制中的文件保存在 `out/.partial/`。
- 停止或异常结束后会进入转封装状态。
- 确保磁盘空间充足，并检查日志中的 ffmpeg、MP4Box 或 Go 原生封装错误。


## 许可证

本项目采用 [GNU GPL v3](LICENSE)。
