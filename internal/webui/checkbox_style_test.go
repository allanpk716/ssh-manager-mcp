package webui

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestCheckboxStyleOnlyInAppCSS 防止其他样式表给复选框另写边框或底色：那样
// 会盖掉 app.css 里的选中样式，页面上就看不出有没有勾上。
func TestCheckboxStyleOnlyInAppCSS(t *testing.T) {
	files, err := filepath.Glob("static/*.css")
	if err != nil || len(files) == 0 {
		t.Fatalf("找不到样式表：%v", err)
	}
	rule := regexp.MustCompile(`(?s)input\[type="(?:checkbox|radio)"\][^{};]*\{[^}]*(?:border|background|appearance)[^}]*\}`)
	for _, file := range files {
		if filepath.Base(file) == "app.css" {
			continue
		}
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if found := rule.Find(content); found != nil {
			t.Errorf("%s 不应改写复选框的边框或底色：\n%s", file, found)
		}
	}
}
