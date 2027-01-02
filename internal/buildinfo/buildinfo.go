// Package buildinfo is the single source of the release version, injectable
// via -ldflags -X. Both the CLI version command and the MCP serverInfo read
// it (cli→mcpserver import direction forbids mcpserver reading cli).
package buildinfo

// Version is the build version. Defaults to "dev" for local `go build` /
// `go install`; overridden at release time via ldflags:
//
//	go build -ldflags "-X ssh-manager-mcp/internal/buildinfo.Version=<version>"
//
// GoReleaser sets this to the tag-derived semver (tag v1.0.0 -> "1.0.0").
var Version = "dev"

// ClientVersionHeader 是新客户端每次访问权威端时声明自身二进制版本的
// HTTP 请求头。
const ClientVersionHeader = "X-Sshmgr-Client-Version"

// UpdateStatusHeader 是客户端向权威端报告自动升级结果状态的请求头。新客户端
// 在带设备码的权威端请求里始终携带它；值只允许 internal/autoupdate 里的
// 固定枚举，没有失败时值为 UpdateStatusNone。旧客户端不发送这个请求头。
const UpdateStatusHeader = "X-Sshmgr-Update-Status"

// UpdateStatusNone 表示客户端自动升级没有失败。权威端把它存为空串。
const UpdateStatusNone = "none"

// Owner is the GitHub owner of the release repository — used by the
// self-update flow to build the releases API URL (spec §4.1:
// repos/allanpk716/ssh-manager-mcp/releases/...).
const Owner = "allanpk716"

// Repo is the GitHub repository name, mirroring the repo (which is also the
// Go module path — the module path itself is NOT renamed by Plan 44).
const Repo = "ssh-manager-mcp"

// ServeServiceName is the registered name of the serve service on every
// platform (Windows service / systemd unit / launchd plist). Plan 44 hoisted
// it here from internal/cli so the self-update probe (updater.ProbeService)
// checks the same name the cli installs under — buildinfo is a leaf package,
// so updater → buildinfo introduces no import cycle. The pre-rename name
// ("ssh-manager-serve") is deliberately NOT a constant here: it exists only
// as the updater's legacy probe target (internal/updater LegacyServiceName).
const ServeServiceName = "sshmgr-serve"
