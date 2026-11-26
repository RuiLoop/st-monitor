package hls

import "testing"

func TestParsePlaylistResolvesRelativeURLsAndMetadata(t *testing.T) {
	playlist := `#EXTM3U
#EXT-X-MAP:URI="init.mp4"
#EXTINF:2.5,
stream_42.mp4
`

	segments, initURL, err := ParsePlaylist(playlist, "https://cdn.example/live", nil)
	if err != nil {
		t.Fatalf("ParsePlaylist returned error: %v", err)
	}
	if initURL != "https://cdn.example/live/init.mp4" {
		t.Fatalf("init URL = %q", initURL)
	}
	if len(segments) != 1 || segments[0].URL != "https://cdn.example/live/stream_42.mp4" || segments[0].Sequence != 42 || segments[0].DurationSecs != 2.5 {
		t.Fatalf("unexpected segments: %#v", segments)
	}
}

func TestGetURLPrefixRemovesQuery(t *testing.T) {
	if got := GetURLPrefix("https://cdn.example/live/index.m3u8?token=x"); got != "https://cdn.example/live" {
		t.Fatalf("GetURLPrefix() = %q", got)
	}
}

func TestParseMasterPlaylistPrefers720pAndAppendsMouflonParams(t *testing.T) {
	master := `#EXTM3U
#EXT-X-VERSION:6
#EXT-X-MOUFLON:PSCH:v2:1Dzcc6OjP73LKbtI
#EXT-X-MOUFLON:PSCH:v2:NTK9aqcLmNFMWrpQ
#EXT-X-STREAM-INF:BANDWIDTH=4859289,CODECS="avc1.42c028,mp4a.40.2",RESOLUTION=1920x1080,FRAME-RATE=56.000,CLOSED-CAPTIONS=NONE,NAME="source"
https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539.m3u8?playlistType=lowLatency&preferredVideoCodec=h264
#EXT-X-STREAM-INF:BANDWIDTH=2553548,CODECS="avc1.4d6028,mp4a.40.2",RESOLUTION=1920x1080,FRAME-RATE=30.000,CLOSED-CAPTIONS=NONE,NAME="720p"
https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539_720p.m3u8?playlistType=lowLatency&preferredVideoCodec=h264
#EXT-X-STREAM-INF:BANDWIDTH=1370828,CODECS="avc1.4d601f,mp4a.40.2",RESOLUTION=856x480,FRAME-RATE=30.000,CLOSED-CAPTIONS=NONE,NAME="480p"
https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539_480p.m3u8?playlistType=lowLatency&preferredVideoCodec=h264
`
	keys := map[string]string{
		"1Dzcc6OjP73LKbtI": "secret1",
		"NTK9aqcLmNFMWrpQ": "secret2",
	}
	got, err := ParseMasterPlaylist(master, "https://edge-hls.doppiocdn.net/hls/185693539/master/185693539_auto.m3u8?playlistType=lowLatency", keys)
	if err != nil {
		t.Fatalf("ParseMasterPlaylist 失败: %v", err)
	}
	wantURL := "https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539_720p.m3u8?playlistType=lowLatency&preferredVideoCodec=h264&psch=v2&pkey=NTK9aqcLmNFMWrpQ"
	if got.URL != wantURL {
		t.Fatalf("URL = %q, want %q", got.URL, wantURL)
	}
	if got.Resolution != "1920x1080" || got.Name != "720p" {
		t.Fatalf("Resolution/Name = %q/%q", got.Resolution, got.Name)
	}
}

func TestParseMasterPlaylistFallsBackToSource(t *testing.T) {
	master := `#EXTM3U
#EXT-X-MOUFLON:PSCH:v2:1Dzcc6OjP73LKbtI
#EXT-X-STREAM-INF:BANDWIDTH=4859289,CODECS="avc1.42c028,mp4a.40.2",RESOLUTION=1280x720,NAME="source"
https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539.m3u8?playlistType=lowLatency
#EXT-X-STREAM-INF:BANDWIDTH=1370828,RESOLUTION=856x480,NAME="480p"
https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539_480p.m3u8?playlistType=lowLatency
`
	keys := map[string]string{
		"1Dzcc6OjP73LKbtI": "secret1",
	}
	got, err := ParseMasterPlaylist(master, "https://edge-hls.doppiocdn.net/hls/185693539/master/185693539_auto.m3u8?playlistType=lowLatency", keys)
	if err != nil {
		t.Fatalf("ParseMasterPlaylist 失败: %v", err)
	}
	wantURL := "https://media-hls.doppiocdn.net/b-hls-26/185693539/185693539.m3u8?playlistType=lowLatency&psch=v2&pkey=1Dzcc6OjP73LKbtI"
	if got.URL != wantURL || got.Resolution != "1280x720" || got.Name != "source" {
		t.Fatalf("got = %#v", got)
	}
}
