package models

import (
	"strconv"
	"strings"
	"time"
)

// FormatDurationMilliseconds 把耗时格式化成给使用者看的数字：小于 10 毫
// 秒保留一位小数，其余取整；小于 1 毫秒时写成「不到 1 毫秒」，因为远程
// 探测只有整毫秒精度。负值表示耗时未知，返回空字符串，由调用方决定是
// 否显示。
func FormatDurationMilliseconds(duration time.Duration) string {
	if duration < 0 {
		return ""
	}
	if duration < time.Millisecond {
		return "不到 1 毫秒"
	}
	milliseconds := float64(duration) / float64(time.Millisecond)
	if milliseconds < 10 {
		return strconv.FormatFloat(milliseconds, 'f', 1, 64)
	}
	return strconv.FormatInt(duration.Milliseconds(), 10)
}

// FormatDurationMillisecondsLabel 返回「0.6 毫秒」这类带中文单位的耗时
// 文本；耗时未知时返回空字符串。
func FormatDurationMillisecondsLabel(duration time.Duration) string {
	value := FormatDurationMilliseconds(duration)
	if value == "" || strings.HasSuffix(value, "毫秒") {
		return value
	}
	return value + " 毫秒"
}

// FormatDurationMillisecondsCompact 返回「0.6ms」这类紧凑耗时文本；
// 耗时未知时返回空字符串。
func FormatDurationMillisecondsCompact(duration time.Duration) string {
	value := FormatDurationMilliseconds(duration)
	if value == "" || strings.HasSuffix(value, "毫秒") {
		return value
	}
	return value + "ms"
}
