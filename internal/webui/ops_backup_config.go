package webui

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const opsBackupConfigPath = "/ui/ops/backup/config"

// OpsBackupConfigForm 保存一次配置表单提交后的回填值与逐字段错误。密码本
// 体从不回填，避免在出错页面上重复展示。
type OpsBackupConfigForm struct {
	Dir                 string
	Keep                string
	Passphrase          string
	PassphraseConfirm   string
	PassphraseFile      string
	DefaultDir          string
	DirError            string
	KeepError           string
	PassphraseError     string
	PassphraseFileError string
	GeneralError        string
	TechnicalDetail     string
}

// handleOpsBackupConfig 处理备份设置保存。中心机要求最近 5 分钟内验证过管
// 理密码；单机回环不要求。第一次设置保存成功后立即做第一份备份。
func (h *handler) handleOpsBackupConfig(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != opsBackupConfigPath {
		h.renderError(w, r, http.StatusNotFound, "页面不存在", "请求的页面不存在。")
		return
	}
	if r.Method != http.MethodPost {
		h.renderError(w, r, http.StatusMethodNotAllowed, "方法不允许", "保存备份设置只接受 POST 请求。")
		return
	}
	if !h.requireRecentReverify(w, r, opsBackupPath) {
		return
	}
	status, err := h.cfg.Ops.BackupStatus()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取备份状态失败", "读取备份状态失败，请稍后重试。")
		return
	}
	config, form := parseOpsBackupConfigForm(r, status)
	if form.hasFieldError() {
		h.renderOpsBackupPage(w, r, http.StatusBadRequest, &form)
		return
	}
	source := OpsWriteSource{RemoteAddress: remoteIP(r)}
	runBackup := status.ConfigMissing
	if len(form.Passphrase) > 0 || form.PassphraseFile != "" {
		config, err = h.cfg.Ops.SetupBackupConfig(config, []byte(form.Passphrase), source)
	} else {
		err = h.cfg.Ops.SaveBackupConfig(config, source)
	}
	if err != nil {
		applyOpsBackupConfigError(&form, err)
		h.renderOpsBackupPage(w, r, http.StatusBadRequest, &form)
		return
	}
	if runBackup {
		result, createErr := h.cfg.Ops.CreateBackup(source)
		flash := &OpsBackupFlash{Action: "create", File: result.File, Saved: true}
		if createErr != nil {
			flash.Message, flash.TechnicalDetail = opsBackupCreateUserError(createErr)
		} else if result.Skipped {
			flash.Skipped = true
		} else {
			flash.OK = true
		}
		h.setOpsBackupFlash(r, flash)
		http.Redirect(w, r, opsBackupPath, http.StatusSeeOther)
		return
	}
	h.setOpsBackupFlash(r, &OpsBackupFlash{Action: "config", OK: true})
	http.Redirect(w, r, opsBackupPath, http.StatusSeeOther)
}

// parseOpsBackupConfigForm 解析表单字段，并尽量同时给出所有字段错误，方便
// 一次修正。
func parseOpsBackupConfigForm(r *http.Request, status OpsBackupStatus) (OpsBackupConfig, OpsBackupConfigForm) {
	var config OpsBackupConfig
	var form OpsBackupConfigForm
	form.Dir = strings.TrimSpace(r.PostFormValue("dir"))
	form.PassphraseFile = strings.TrimSpace(r.PostFormValue("passphrase_file"))
	form.Passphrase = r.PostFormValue("passphrase")
	form.PassphraseConfirm = r.PostFormValue("passphrase_confirm")
	form.Keep = strings.TrimSpace(r.PostFormValue("keep"))
	// 表单会预填当前密码文件路径。没有改动时按空值处理，用户才能只输入新
	// 密码；真正改路径时仍按「使用我自己准备的密码文件」处理。
	if form.PassphraseFile == status.ConfigPassphraseFile {
		form.PassphraseFile = ""
	}

	if form.Dir == "" || !filepath.IsAbs(form.Dir) {
		form.DirError = "备份文件夹必须是绝对路径。"
	}
	keep, err := strconv.Atoi(form.Keep)
	if err != nil || keep < 0 {
		form.KeepError = "最多保留几份必须是 0 或正整数。"
	} else {
		config.Keep = keep
	}
	if form.Passphrase != "" || form.PassphraseConfirm != "" {
		switch {
		case form.Passphrase != form.PassphraseConfirm:
			form.PassphraseError = "两次输入的密码不一样。请重新输入两遍。"
		case utf8.RuneCountInString(form.Passphrase) < 8:
			form.PassphraseError = "备份密码至少要 8 个字符。"
		}
	}
	if form.PassphraseFile != "" {
		if form.Passphrase != "" {
			form.PassphraseFileError = "不能同时填写新密码和密码文件路径。请二选一。"
		} else if !filepath.IsAbs(form.PassphraseFile) {
			form.PassphraseFileError = "密码文件必须是绝对路径。"
		} else if form.DirError == "" && passphraseInsideBackupDir(form.PassphraseFile, form.Dir) {
			form.PassphraseFileError = "密码文件不能放在备份文件夹里。"
		}
	} else if status.ConfigMissing && form.Passphrase == "" {
		form.PassphraseFileError = "请设置备份密码，或展开「使用我自己准备的密码文件」并填写路径。"
	}
	if form.DirError == "" {
		config.Dir = form.Dir
	}
	if form.PassphraseFileError == "" && form.PassphraseFile != "" {
		config.PassphraseFile = form.PassphraseFile
	}
	// 已有设置不改密码时，沿用当前密码文件；表单里预填了这个路径。
	if form.PassphraseFile == "" && form.PassphraseFileError == "" && status.ConfigPassphraseFile != "" {
		config.PassphraseFile = status.ConfigPassphraseFile
	}
	return config, form
}

// passphraseInsideBackupDir 只做表单层的词法检查；符号链接等复杂位置仍由运
// 维模块在保存前统一校验。
func passphraseInsideBackupDir(passphraseFile, backupDir string) bool {
	if passphraseFile == "" || backupDir == "" {
		return false
	}
	passphrase := filepath.Clean(passphraseFile)
	dir := filepath.Clean(backupDir)
	return passphrase == dir || strings.HasPrefix(passphrase, dir+string(filepath.Separator))
}

// applyOpsBackupConfigError 把运维模块的字段错误放回对应表单项；原始错误
// 保留在折叠的技术细节里。
func applyOpsBackupConfigError(form *OpsBackupConfigForm, err error) {
	var configErr *OpsBackupConfigError
	if !errors.As(err, &configErr) {
		form.GeneralError, form.TechnicalDetail = opsBackupConfigUserError(err)
		return
	}
	switch configErr.Field {
	case "dir":
		form.DirError, form.TechnicalDetail = opsBackupDirUserError(configErr.Err)
	case "keep":
		form.KeepError = "最多保留几份必须是 0 或正整数。"
		form.TechnicalDetail = configErr.Err.Error()
	case "passphrase":
		form.PassphraseError = "备份密码至少要 8 个字符。"
		form.TechnicalDetail = configErr.Err.Error()
	case "passphrase_file":
		form.PassphraseFileError, form.TechnicalDetail = opsBackupPassphraseUserError(configErr.Err)
	default:
		form.GeneralError, form.TechnicalDetail = opsBackupConfigUserError(configErr)
	}
}

func (f OpsBackupConfigForm) hasFieldError() bool {
	return f.DirError != "" || f.KeepError != "" || f.PassphraseError != "" ||
		f.PassphraseFileError != "" || f.GeneralError != ""
}

// HasError reports whether a field or the whole form failed validation.
func (f OpsBackupConfigForm) HasError() bool { return f.hasFieldError() }

// renderOpsBackupPage 统一读取状态并渲染备份页；表单出错时仍保留状态区，
// 方便对照当前备份情况。
func (h *handler) renderOpsBackupPage(w http.ResponseWriter, r *http.Request, status int, form *OpsBackupConfigForm) {
	backupStatus, err := h.cfg.Ops.BackupStatus()
	if err != nil {
		h.renderError(w, r, http.StatusInternalServerError, "读取备份状态失败", "读取备份状态失败，请稍后重试。")
		return
	}
	if form == nil {
		form = backupConfigFormFromStatus(backupStatus)
	}
	form.DefaultDir = h.opsBackupDefaultDir(backupStatus)
	if form.Dir == "" {
		form.Dir = form.DefaultDir
	}
	h.renderPage(w, r, status, "backup.tmpl", pageData{
		Title: "备份", OpsBackupStatus: &backupStatus,
		OpsBackupFlash: h.takeOpsBackupFlash(r), OpsBackupConfigForm: form,
	})
}

// backupConfigFormFromStatus 用当前设置回填表单；第一次使用时给默认份数。
func backupConfigFormFromStatus(status OpsBackupStatus) *OpsBackupConfigForm {
	keep := "7"
	if !status.ConfigMissing {
		keep = strconv.Itoa(status.ConfigKeep)
	}
	return &OpsBackupConfigForm{
		Dir: status.ConfigDir, Keep: keep,
		PassphraseFile: status.ConfigPassphraseFile,
	}
}

// opsBackupDefaultDir 给当前角色建议备份文件夹。中心机用数据目录同级的文
// 件夹；单机用当前用户主目录下的文件夹。
func (h *handler) opsBackupDefaultDir(status OpsBackupStatus) string {
	if h.cfg.Role == RoleServer && status.ConfigPath != "" {
		return filepath.Join(filepath.Dir(filepath.Dir(status.ConfigPath)), "ssh-manager-backup")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "sshmgr-backup")
}
