package service

import (
	"context"
	"testing"
	"time"
)

func TestStartRejectsInvalidPollingIntervals(t *testing.T) {
	tests := []struct {
		name        string
		defaultPoll time.Duration
		overrideSec int
	}{
		{name: "non-positive default", defaultPoll: 0},
		{name: "negative override", defaultPoll: time.Second, overrideSec: -1},
		{name: "excessive override", defaultPoll: time.Second, overrideSec: 24*60*60 + 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewRecordingService(nil, nil, t.TempDir(), tt.defaultPoll)
			_, _, err := svc.Start(context.Background(), StartRecordingRequest{
				ModelName:   "Alice",
				PlaylistURL: "https://example.com/playlist.m3u8",
				IntervalSec: tt.overrideSec,
			})
			if err == nil {
				t.Fatal("Start should reject invalid polling interval")
			}
		})
	}
}
