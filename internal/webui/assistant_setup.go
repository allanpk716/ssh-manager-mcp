package webui

// AssistantTool 是新建 AI 助手页面上的一个可选工具。Detected 表示本机找
// 到了该工具的命令；SupportsAutoConfigure 表示 sshmgr 可以调用这个工具
// 自己的配置命令完成写入。
type AssistantTool struct {
	ID                    string
	Name                  string
	Detected              bool
	SupportsAutoConfigure bool
}

// AssistantSetupRequest 描述一次为 AI 工具准备 MCP 配置的请求。Token 只在
// 处理本次提交时传入，绝不写入网址、会话或日志。
type AssistantSetupRequest struct {
	ToolID         string
	ToolName       string
	ExecutablePath string
	Token          string
	// CommandArguments 是 sshmgr 的启动参数。空值保持单机版既有输出，
	// 只使用 mcp；客户端传入 mcp --cache --instance <名称>。
	CommandArguments []string
	// ReplaceExisting 为真表示这是轮换后的重新生成；用户已经确认替换
	// 自己的旧配置，允许先调用工具自己的移除命令。
	ReplaceExisting bool
}

// AssistantSetupResult 是自动配置结果。Reason 只包含失败摘要，不包含令牌。
type AssistantSetupResult struct {
	Configured    bool
	AlreadyExists bool
	ForeignEntry  bool
	Reason        string
	// RemoveCommand 与 AddCommand 只在同名配置已存在且未自动覆盖时给
	// owner 一套可复制的处理命令；添加命令属于本次一次性响应，会带令牌。
	RemoveCommand string
	AddCommand    string
}

// AssistantManualGuide 是按工具生成的手动配置说明。
type AssistantManualGuide struct {
	Command     string
	CommandName string
	CommandNote string
	ConfigPath  string
	JSON        string
	JSONNote    string
}

// AssistantSetupStore 是 Web UI 对本机 AI 工具检测与自动配置的窄接口。
// 实现负责调用工具命令并生成手动说明；页面层不直接执行外部程序。
type AssistantSetupStore interface {
	DetectTools() ([]AssistantTool, error)
	Configure(request AssistantSetupRequest) (AssistantSetupResult, error)
	ManualGuide(request AssistantSetupRequest) (AssistantManualGuide, error)
}

// ClientAssistantState records whether the joined computer has configured an
// AI tool. The implementation stores a marker without any credential.
type ClientAssistantState interface {
	AssistantConfigured(instance string) (bool, error)
	MarkAssistantConfigured(instance string) error
}
