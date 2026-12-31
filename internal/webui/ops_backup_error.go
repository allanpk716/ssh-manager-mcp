package webui

import (
	"strings"
)

// opsBackupConfigUserError 把保存失败换成能行动的中文提示；原始错误返回给
// 折叠的技术细节。
func opsBackupConfigUserError(err error) (string, string) {
	detail := err.Error()
	switch {
	case isPermissionError(err):
		return "保存备份设置失败：程序没有权限写入需要的位置。请换一个程序能写入的文件夹，或让这台电脑的管理员调整权限。", detail
	case strings.Contains(detail, "backup config path is empty"):
		return "保存备份设置失败：程序没有找到可用的备份设置。请重新填写并保存。", detail
	default:
		return "保存备份设置失败。请检查文件夹和密码文件的位置，然后重试。", detail
	}
}

func opsBackupDirUserError(err error) (string, string) {
	detail := err.Error()
	switch {
	case isPermissionError(err):
		return "备份文件夹无法使用：程序没有权限创建或写入。请换一个程序能写入的文件夹，或让这台电脑的管理员调整权限。", detail
	case strings.Contains(detail, "marker"):
		return "备份文件夹无法使用：文件夹里缺少程序需要的确认文件。请换一个新的空文件夹。", detail
	case strings.Contains(detail, ".git"):
		return "备份文件夹无法使用：这个文件夹属于一个代码仓库。请换一个专门放备份的文件夹。", detail
	default:
		return "备份文件夹无法使用。请换一个本人能写入、且不在代码仓库里的文件夹。", detail
	}
}

func opsBackupPassphraseUserError(err error) (string, string) {
	detail := err.Error()
	switch {
	case strings.Contains(detail, "无法解开现有最新备份"):
		return "不能改密码：现有备份仍要用旧密码才能打开。想用新密码，请换一个新的备份文件夹；旧备份和旧密码请一起保存。", detail
	case isPermissionError(err):
		return "备份密码文件无法使用：程序读不到它。请确认文件存在，且只有本人可读。", detail
	default:
		return "备份密码文件无法使用。请检查路径和文件权限，然后重试。", detail
	}
}

// opsBackupCreateUserError 把立即备份失败换成中文提示。
func opsBackupCreateUserError(err error) (string, string) {
	detail := err.Error()
	switch {
	case isPermissionError(err):
		return "备份失败：程序没有权限写入备份文件夹。请换一个程序能写入的文件夹，再重新备份。", detail
	case strings.Contains(detail, "read --passphrase-file"):
		return "备份失败：程序读不到备份密码文件。请在「修改备份设置」里重新保存一次密码。", detail
	case strings.Contains(detail, "marker"):
		return "备份失败：备份文件夹里缺少程序需要的确认文件。请换一个新的空文件夹，再重新保存设置。", detail
	case strings.Contains(detail, "backup config"):
		return "备份失败：还没有可用的备份设置。请先完成第一次备份表单。", detail
	case strings.Contains(detail, "decrypt failed"):
		return "备份失败：现有最新备份解不开，程序停止写入新备份。请先核对旧密码；需要换密码时请换一个新的备份文件夹。", detail
	default:
		return "备份失败。请确认备份文件夹可写、密码文件可读，然后重试。", detail
	}
}

// opsBackupVerifyUserError 把检查失败换成中文提示。
func opsBackupVerifyUserError(kind string, err error) (string, string) {
	detail := err.Error()
	switch kind {
	case "passphrase":
		return "检查失败：密码不对，或备份文件已经损坏。请核对密码；仍失败时请重新备份。", detail
	case "corrupt":
		return "检查失败：备份文件已经损坏。请重新备份，并检查存放备份的硬盘。", detail
	case "incomplete":
		return "检查失败：备份文件不完整。请重新备份，并检查存放备份的硬盘。", detail
	case "config":
		return "检查失败：备份设置有误。请打开「修改备份设置」核对。", detail
	case "no_backup":
		return "检查失败：备份文件夹里还没有备份文件。请先立即备份。", detail
	default:
		if isPermissionError(err) {
			return "检查失败：程序没有权限读取备份文件或密码文件。请检查权限后重试。", detail
		}
		return "检查失败。请确认备份文件和密码文件都能读取，然后重试。", detail
	}
}

func isPermissionError(err error) bool {
	detail := strings.ToLower(err.Error())
	return strings.Contains(detail, "permission denied") ||
		strings.Contains(detail, "access is denied")
}
