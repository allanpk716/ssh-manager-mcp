package netdetect

import "strings"

// ClassifyDetectReason 把识别失败时的原始原因归类成一句给使用者看的中
// 文说明。第二个返回值是原始文字，只在归类后的说明不同于原文时非空，
// 供页面折叠在「技术细节」里显示。归类结果不包含 ssh dial、握手失败原
// 文或脱敏占位符。
func ClassifyDetectReason(reason string) (friendly, technical string) {
	raw := strings.TrimSpace(reason)
	if raw == "" {
		return "连不上这台机器。", ""
	}
	lower := strings.ToLower(raw)
	containsAny := func(parts ...string) bool {
		for _, part := range parts {
			if strings.Contains(lower, part) {
				return true
			}
		}
		return false
	}
	switch {
	case containsAny("timed out", "timeout", "超时", "deadline exceeded"):
		return "连接超时，这台机器没有响应。", raw
	case containsAny("connection refused", "拒绝连接", "refused"):
		return "对方拒绝了连接。", raw
	case containsAny("dns lookup failed", "no such host", "name or service", "名字解析失败"):
		return "找不到这台机器的地址。", raw
	case containsAny(
		"no route", "network is unreachable", "host is unreachable", "host is down",
		"网络不可达", "主机不在线", "没有到主机的路由", "无法到达",
	):
		return "这台机器不在线，或网络不通。", raw
	case strings.Contains(raw, "没有可用的登录信息"):
		return "没有可用的登录信息，无法登录。", raw
	case strings.Contains(raw, "没有保存登录信息"):
		return "没有保存登录信息，无法登录。", raw
	case containsAny(
		"permission denied", "authentication failed", "authentication", "认证",
		"登录被拒", "登录失败", "publickey", "unauthorized", "密码错误", "凭据",
	):
		return "登录被拒绝，请检查登录用户名、密码或密钥。", raw
	case containsAny(
		"handshake failed: eof", "connection reset", "broken pipe", "connection closed",
		"对方断开", "eof",
	):
		return "对方断开了连接。", raw
	case containsAny("ssh dial:", "handshake failed", "[redacted]", "dial tcp"):
		return "连不上这台机器。", raw
	default:
		return raw, ""
	}
}
