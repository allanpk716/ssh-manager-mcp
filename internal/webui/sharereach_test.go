package webui

import "testing"

func TestShareReachServerTextAndLineText(t *testing.T) {
	cases := []struct {
		name   string
		result ShareReachServerResult
		want   string
	}{
		{
			name: "局域网不到一毫秒",
			result: ShareReachServerResult{
				Outcome: ShareReachOutcomeReachable,
				Lines: []ShareReachLine{{
					Route: "same-lan", Reachable: true, MedianMilli: 0, Recommended: true,
				}},
			},
			want: "能连，走局域网，不到 1 毫秒",
		},
		{
			name: "虚拟局域网带软件名",
			result: ShareReachServerResult{
				Outcome: ShareReachOutcomeReachable,
				Lines: []ShareReachLine{{
					Route: "virtual-lan", NetworkName: "Tailscale",
					Reachable: true, MedianMilli: 12, Recommended: true,
				}},
			},
			want: "能连，走虚拟局域网 Tailscale，12 毫秒",
		},
		{
			name: "连不上只写原因不写等待时间",
			result: ShareReachServerResult{
				Outcome: ShareReachOutcomeUnreachable, Reason: "连接超时",
				Lines: []ShareReachLine{{
					Route: "same-lan", Reachable: false, MedianMilli: 5006,
				}},
			},
			want: "连不上（连接超时）",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ShareReachServerText(testCase.result); got != testCase.want {
				t.Fatalf("ShareReachServerText = %q，想要 %q", got, testCase.want)
			}
		})
	}
	line := ShareReachLine{Route: "virtual-lan", NetworkName: "Tailscale", Reachable: true, MedianMilli: 12}
	if got := ShareReachLineText(line); got != "走虚拟局域网 Tailscale，12 毫秒" {
		t.Fatalf("ShareReachLineText = %q", got)
	}
	unreachable := ShareReachLine{Route: "same-lan", Reachable: false, MedianMilli: 5006, Reason: "连接超时"}
	if got := ShareReachLineText(unreachable); got != "走局域网，连不上（连接超时）" {
		t.Fatalf("连不上的线路不应显示等待时间：%q", got)
	}
}

func TestShareReachAdviceDependsOnServerVirtualNetwork(t *testing.T) {
	withVirtual := []ShareReachServerResult{{
		ServerName: "gpu-1", Outcome: ShareReachOutcomeUnreachable,
		Reason: "连接超时", VirtualNetworkName: "Tailscale",
	}}
	want := "gpu-1 已经装了 Tailscale。给网络硬盘也装上 Tailscale，再把网络硬盘的虚拟局域网地址填进来就能用。"
	if got := ShareReachAdvice(withVirtual); got != want {
		t.Fatalf("已有虚拟局域网时的办法 = %q，想要 %q", got, want)
	}
	withoutVirtual := []ShareReachServerResult{{
		ServerName: "gpu-2", Outcome: ShareReachOutcomeUnreachable, Reason: "连接超时",
	}}
	wantGeneric := "给网络硬盘和这台服务器都装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird），点一次『自动整理』，再填网络硬盘的虚拟局域网地址"
	if got := ShareReachAdvice(withoutVirtual); got != wantGeneric {
		t.Fatalf("没有虚拟局域网时的办法 = %q", got)
	}
}
