package webui

import (
	"strings"
	"testing"
)

func TestRequiredPagesCallFeatureIntroOnce(t *testing.T) {
	pages := map[string]string{
		"authorization-profiles.tmpl": "permission_groups",
		"secrets.tmpl":                "secrets",
		"shares.tmpl":                 "shares",
		"softwareinventory.tmpl":      "software_inventory",
		"locations-networks.tmpl":     "locations_networks",
		"topology.tmpl":               "topology",
		"command-policy.tmpl":         "command_policy",
		"projects.tmpl":               "access_tokens",
	}
	contents, err := templateContents()
	if err != nil {
		t.Fatal(err)
	}
	for page, feature := range pages {
		want := `{{template "feature-intro" (.FeatureIntro "` + feature + `")}}`
		if page == "topology.tmpl" {
			want = `{{template "featureIntroContent" (.FeatureIntro "` + feature + `")}}`
		}
		if got := strings.Count(contents[page], want); got != 1 {
			t.Fatalf("页面 %s 应恰好调用一次用途说明组件，实际 %d 次", page, got)
		}
	}
}

func TestFeatureIntroTextsCoverRolesAndRequiredExamples(t *testing.T) {
	threeRoleFeatures := []string{
		"permission_groups", "secrets", "shares", "locations_networks", "topology", "command_policy",
	}
	for _, feature := range threeRoleFeatures {
		for _, role := range []Role{RoleStandalone, RoleServer, RoleClient} {
			text := featureIntroTexts[feature][role]
			if text.Use == "" || text.When == "" {
				t.Fatalf("页面 %s 在角色 %d 下缺少用途或时机说明：%+v", feature, role, text)
			}
		}
	}
	twoRoleFeatures := []string{"software_inventory", "access_tokens"}
	for _, feature := range twoRoleFeatures {
		for _, role := range []Role{RoleStandalone, RoleServer} {
			text := featureIntroTexts[feature][role]
			if text.Use == "" || text.When == "" {
				t.Fatalf("页面 %s 在角色 %d 下缺少用途或时机说明：%+v", feature, role, text)
			}
		}
	}
	for feature, want := range map[string]string{
		"secrets":            "用 PAY_API_KEY 检查一下 web-1 上的支付接口",
		"shares":             "把 datasets 挂到 web-1 上，列出里面的文件",
		"software_inventory": "哪些服务器装了 nginx？分别是什么版本",
		"topology":           "web-1 和 db-1 能直接互通吗",
	} {
		if featureIntroTexts[feature][RoleStandalone].Example != want {
			t.Fatalf("页面 %s 的例句不符：%+v", feature, featureIntroTexts[feature][RoleStandalone])
		}
	}
	for _, feature := range []string{"permission_groups", "locations_networks", "command_policy", "access_tokens"} {
		if featureIntroTexts[feature][RoleStandalone].Example != "" {
			t.Fatalf("页面 %s 不应配置例句：%+v", feature, featureIntroTexts[feature][RoleStandalone])
		}
	}
}
