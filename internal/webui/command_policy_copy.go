package webui

// commandPolicyBuiltInCopy 是一条内置规则的页面文案。
type commandPolicyBuiltInCopy struct {
	Name    string
	Why     string
	Example string
	Systems string
}

// commandPolicyBuiltInRuleCopy 给每条内置规则配中文名、危险说明、命令例
// 子与适用系统。给 AI 看的英文原因仍在判定内核里，这里只负责页面展示。
var commandPolicyBuiltInRuleCopy = map[string]commandPolicyBuiltInCopy{
	"POSIX-FORMAT": {
		Name: "格式化磁盘", Why: "格式化会清空整个磁盘或分区，数据之后找不回来。",
		Example: "mkfs.ext4 /dev/sdb", Systems: "Linux / macOS",
	},
	"POSIX-RAW-DISK-WRITE": {
		Name: "直接写磁盘设备", Why: "绕过文件系统直接写磁盘，整块盘可能马上损坏。",
		Example: "dd if=/dev/zero of=/dev/sdb", Systems: "Linux / macOS",
	},
	"POSIX-PARTITION": {
		Name: "重写磁盘分区", Why: "改分区表会让原有分区和数据都读不到。",
		Example: "fdisk /dev/sdb", Systems: "Linux / macOS",
	},
	"POSIX-CRITICAL-DELETE": {
		Name: "删除系统关键目录", Why: "删掉根目录或系统关键路径后，服务器很可能无法再启动。",
		Example: "rm -rf /etc", Systems: "Linux / macOS",
	},
	"POSIX-RECURSIVE-ROOT-PERM": {
		Name: "全系统改权限", Why: "对根目录递归改权限或改所有者，会破坏整个系统，很难手工恢复。",
		Example: "chmod -R 000 /", Systems: "Linux / macOS",
	},
	"POSIX-FORK-BOMB": {
		Name: "无限复制进程", Why: "进程不断复制自己，直到服务器资源耗尽并停止响应。",
		Example: ":(){ :|:& };:", Systems: "Linux / macOS",
	},
	"POSIX-LOCKOUT": {
		Name: "可能断开远程管理", Why: "改防火墙、停远程登录服务或断网卡，可能让你也连不上服务器。",
		Example: "systemctl stop sshd", Systems: "Linux / macOS",
	},
	"POSIX-VOLUME-DESTROY": {
		Name: "删除整个存储卷", Why: "一次删掉整个卷或存储池，写错名字就会毁掉另一份数据。",
		Example: "zpool destroy tank", Systems: "Linux / macOS",
	},
	"POSIX-DELETE-TARGET-UNKNOWN": {
		Name: "删除位置运行时才知道", Why: "递归删除变量指向的目录时，变量为空可能删错地方。",
		Example: "rm -rf \"$DIR\"", Systems: "Linux / macOS",
	},
	"WIN-FORMAT": {
		Name: "格式化磁盘", Why: "格式化会清空整个磁盘或分区，数据之后找不回来。",
		Example: "Format-Volume -DriveLetter D", Systems: "Windows PowerShell / Windows cmd",
	},
	"WIN-PARTITION": {
		Name: "修改磁盘分区", Why: "清空磁盘或重写分区表后，原有分区和数据都读不到。",
		Example: "Clear-Disk -Number 1", Systems: "Windows PowerShell / Windows cmd",
	},
	"WIN-CRITICAL-DELETE": {
		Name: "删除系统关键目录", Why: "删掉盘符根目录或系统目录后，电脑很可能无法再启动。",
		Example: "Remove-Item -Recurse C:\\Windows", Systems: "Windows PowerShell / Windows cmd",
	},
	"WIN-DELETE-TARGET-UNKNOWN": {
		Name: "删除位置不确定", Why: "递归删除变量或当前目录时，实际会删掉哪里事先不知道。",
		Example: "Remove-Item -Recurse $env:TEMP", Systems: "Windows PowerShell / Windows cmd",
	},
	"WIN-LOCKOUT": {
		Name: "可能断开远程管理", Why: "改防火墙、停远程登录服务或关网卡，可能让你也连不上服务器。",
		Example: "Stop-Service sshd", Systems: "Windows PowerShell / Windows cmd",
	},
	"WIN-DATA-WIPE": {
		Name: "覆盖空闲空间并删恢复点", Why: "覆盖空闲空间或删除系统还原点后，被删数据很难恢复。",
		Example: "cipher /w:C:", Systems: "Windows PowerShell / Windows cmd",
	},
	"WIN-DYNAMIC-EXEC": {
		Name: "运行时才拼出命令", Why: "命令在运行时生成，又提到危险命令，事先无法判断会执行什么。",
		Example: "powershell -Command \"Invoke-Expression 'Remove-Item C:\\tmp'\"", Systems: "Windows PowerShell / Windows cmd",
	},
	"SHELL-MISMATCH": {
		Name: "系统类型和命令写法不一致", Why: "同一句话在另一种系统语法里是危险命令，通常说明系统类型标错了。",
		Example: "把 Windows 命令标成 Linux / macOS 后再试算", Systems: "全部系统",
	},
}
