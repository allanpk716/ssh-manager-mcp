package models

import (
	"testing"
	"time"
)

func TestFormatDurationMilliseconds(t *testing.T) {
	cases := []struct {
		duration time.Duration
		want     string
	}{
		{0, "不到 1 毫秒"},
		{600 * time.Microsecond, "不到 1 毫秒"},
		{999 * time.Microsecond, "不到 1 毫秒"},
		{1 * time.Millisecond, "1.0"},
		{9600 * time.Microsecond, "9.6"},
		{10 * time.Millisecond, "10"},
		{64 * time.Millisecond, "64"},
		{1500 * time.Millisecond, "1500"},
		{-time.Millisecond, ""},
	}
	for _, testCase := range cases {
		if got := FormatDurationMilliseconds(testCase.duration); got != testCase.want {
			t.Errorf("FormatDurationMilliseconds(%v) = %q，想要 %q", testCase.duration, got, testCase.want)
		}
	}
	if got := FormatDurationMillisecondsLabel(600 * time.Microsecond); got != "不到 1 毫秒" {
		t.Errorf("中文单位耗时 = %q", got)
	}
	if got := FormatDurationMillisecondsCompact(600 * time.Microsecond); got != "不到 1 毫秒" {
		t.Errorf("紧凑单位耗时 = %q", got)
	}
	if got := FormatDurationMillisecondsCompact(5 * time.Millisecond); got != "5.0ms" {
		t.Errorf("紧凑单位耗时 = %q", got)
	}
	if got := FormatDurationMillisecondsLabel(-time.Millisecond); got != "" {
		t.Errorf("耗时未知时应返回空字符串 = %q", got)
	}
}
