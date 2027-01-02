package hotswap

import (
	"testing"
	"time"
)

// TestFeederIdleBackoff 钉住无平台等待能力时的退避节奏:短暂空闲保持
// 2 毫秒,连续空闲超过 1 秒后退到 25 毫秒。
func TestFeederIdleBackoff(t *testing.T) {
	tests := []struct {
		name string
		idle time.Duration
		want time.Duration
	}{
		{name: "idle starts", idle: 0, want: 2 * time.Millisecond},
		{name: "just before one second", idle: time.Second - time.Millisecond, want: 2 * time.Millisecond},
		{name: "one second", idle: time.Second, want: 25 * time.Millisecond},
		{name: "long idle", idle: 10 * time.Second, want: 25 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := feederIdleBackoff(tt.idle); got != tt.want {
				t.Fatalf("feederIdleBackoff(%v) = %v, want %v", tt.idle, got, tt.want)
			}
		})
	}
}
