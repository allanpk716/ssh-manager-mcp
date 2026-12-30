package webui

import "net/http"

// NextStep 是单机首页「下一步引导」卡片中的一步。
type NextStep struct {
	Title       string
	Description string
	Href        string
}

// standaloneNextSteps 固定返回空列表。单机新手引导已移到主页；服务器页
// 模板仍由其他任务调整，这里先保证页面不再拿到旧步骤。
func (h *handler) standaloneNextSteps(r *http.Request) ([]NextStep, error) {
	return nil, nil
}
