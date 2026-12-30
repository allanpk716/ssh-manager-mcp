package webui

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// serverAssistantRow 是单机界面里一行「谁能用」数据：一个权限分组
// （Profile）加上绑定它的 AI 助手名字。单机里 AI 助手就是一个未吊销的
// 项目令牌；这里只用现有 AccessStore 方法计算，不新增接口方法。
type serverAssistantRow struct {
	ProfileID      string
	ProfileName    string
	AssistantNames []string
}

// AssistantNamesText 返回这一行 AI 助手名字的并列展示；模板直接使用。
func (r serverAssistantRow) AssistantNamesText() string {
	return strings.Join(r.AssistantNames, "、")
}

// HasAssistants 表示这个权限分组（Profile）至少有一个 AI 助手在用。
func (r serverAssistantRow) HasAssistants() bool {
	return len(r.AssistantNames) > 0
}

// standaloneAssistantRows 读取权限分组，把每个分组绑定且未吊销的项目令
// 牌名字算成 AI 助手名字。读取失败时返回错误，由调用方决定页面失败提示。
func (h *handler) standaloneAssistantRows() ([]serverAssistantRow, error) {
	profiles, err := h.cfg.Access.ListProfiles()
	if err != nil {
		return nil, err
	}
	rows := make([]serverAssistantRow, 0, len(profiles))
	for _, profile := range profiles {
		names := make([]string, 0, len(profile.Projects))
		for _, project := range profile.Projects {
			if project.Status == "revoked" || project.Name == "" {
				continue
			}
			names = append(names, project.Name)
		}
		sort.Strings(names)
		rows = append(rows, serverAssistantRow{
			ProfileID: profile.ID, ProfileName: profile.Name, AssistantNames: names,
		})
	}
	return rows, nil
}

// assistantRowsWithAssistants 只保留确实有 AI 助手的行，供新增服务器后的
// 「允许哪些 AI 助手使用这台服务器」选择使用。
func assistantRowsWithAssistants(rows []serverAssistantRow) []serverAssistantRow {
	out := make([]serverAssistantRow, 0, len(rows))
	for _, row := range rows {
		if row.HasAssistants() {
			out = append(out, row)
		}
	}
	return out
}

func (h *handler) handleServerProfileAuthorizationPreview(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != serverProfilePreviewPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "profile 授权预览只接受 POST 请求。")
		return
	}
	serverID := r.PostFormValue("server_id")
	if serverID == "" {
		h.renderError(w, r, http.StatusBadRequest, "生成 profile 授权预览失败", "缺少服务器标识符。")
		return
	}
	preview, err := h.cfg.Access.PreviewServerProfileAuthorization(serverID, r.PostForm["profile"])
	if err != nil {
		h.renderError(w, r, http.StatusBadRequest, "生成 profile 授权预览失败", "生成 profile 授权预览失败，请核对服务器与 profile 后重试。")
		return
	}
	h.renderServerProfilePreviewPage(w, r, http.StatusOK, preview, "")
}

func (h *handler) handleServerProfileAuthorizationConfirm(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != serverProfileConfirmPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "确认 profile 授权只接受 POST 请求。")
		return
	}
	serverID := r.PostFormValue("server_id")
	if serverID == "" {
		h.renderError(w, r, http.StatusBadRequest, "确认 profile 授权失败", "缺少服务器标识符。")
		return
	}
	if h.cfg.Role == RoleServer && !h.recentlyVerified(h.currentSession(r)) {
		http.Redirect(w, r, reverifyPath("/ui/servers/"+url.PathEscape(serverID)), http.StatusSeeOther)
		return
	}
	result, conflict, err := h.cfg.Access.ApplyServerProfileAuthorization(
		serverID, r.PostForm["profile"], r.PostFormValue("summary"),
		AccessWriteSource{RemoteAddress: remoteIP(r)},
	)
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "确认 profile 授权失败", "确认 profile 授权失败，请稍后重试。")
		return
	}
	if conflict != nil {
		notice := "profile 授权已被其他入口修改，请核对最新集合后再确认。"
		if h.cfg.Role == RoleStandalone {
			notice = "AI 助手权限已被其他入口修改，请核对最新集合后再确认。"
		}
		h.renderServerProfilePreviewPage(w, r, http.StatusConflict, conflict.Latest, notice)
		return
	}
	notice := "没有变化，未写入数据或审计。"
	if result.Applied {
		notice = "已保存 profile 授权。"
		if h.cfg.Role == RoleStandalone {
			notice = "已保存 AI 助手权限。"
		}
	}
	h.renderServerProfilePreviewPage(w, r, http.StatusOK, result.Preview, notice)
}

func (h *handler) renderServerProfilePreviewPage(
	w http.ResponseWriter, r *http.Request, status int,
	preview ServerProfileAuthorizationPreview, notice string,
) {
	h.renderPage(w, r, status, "server-profile-authorization-preview.tmpl", pageData{
		Title: "profile 授权预览", ServerProfileAuthorizationPreview: preview,
		ServerProfileAuthorizationNotice: notice,
	})
}

func serverProfileNames(profiles []AccessProfileRef) string {
	names := make([]string, 0, len(profiles))
	for _, profile := range profiles {
		names = append(names, profile.Name)
	}
	return strings.Join(names, "、")
}
