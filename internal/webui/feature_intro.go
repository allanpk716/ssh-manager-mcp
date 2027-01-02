package webui

// featureIntroView 是页面顶部用途说明的展示数据。
type featureIntroView struct {
	Use     string
	When    string
	Example string
}

// featureIntroTexts 是各高级页面的用途说明文字表。每种页面按单机、中心
// 机、电脑三种角色区分。
var featureIntroTexts = map[string]map[Role]featureIntroView{
	"permission_groups": {
		RoleStandalone: {
			Use:  "把服务器分成几组，让不同 AI 助手只能用自己需要的部分。",
			When: "添加第二个 AI 助手，或想让某个助手只访问测试服务器时。",
		},
		RoleServer: {
			Use:  "把服务器分成几组，让不同电脑和 AI 助手只能用自己需要的部分。",
			When: "新电脑加入前，或要限制某台电脑能用的服务器时。",
		},
		RoleClient: {
			Use:  "查看这台电脑能用的服务器范围。修改请到中心机。",
			When: "想确认 AI 助手能访问哪些服务器时。",
		},
	},
	"secrets": {
		RoleStandalone: {
			Use:     "保管程序要用的密码和密钥。AI 能用，但看不到内容。",
			When:    "程序要用接口密钥、数据库密码，又不想让 AI 看到时。",
			Example: "用 PAY_API_KEY 检查一下 web-1 上的支付接口",
		},
		RoleServer: {
			Use:     "保管程序要用的密码和密钥。AI 能用，但看不到内容。",
			When:    "程序要用接口密钥、数据库密码，又不想让 AI 看到时。",
			Example: "用 PAY_API_KEY 检查一下 web-1 上的支付接口",
		},
		RoleClient: {
			Use:  "查看这台电脑能拿到哪些密码和密钥。内容不会显示，修改请到中心机。",
			When: "想确认 AI 助手能不能用到某个密钥时。",
		},
	},
	"shares": {
		RoleStandalone: {
			Use:     "登记网络硬盘，让服务器能用里面的文件。",
			When:    "AI 需要读取或处理放在网络硬盘里的数据时。",
			Example: "把 datasets 挂到 web-1 上，列出里面的文件",
		},
		RoleServer: {
			Use:     "登记网络硬盘，让服务器能用里面的文件。",
			When:    "AI 需要读取或处理放在网络硬盘里的数据时。",
			Example: "把 datasets 挂到 web-1 上，列出里面的文件",
		},
		RoleClient: {
			Use:  "查看哪些网络硬盘可以给服务器使用。修改请到中心机。",
			When: "想确认 AI 能不能读取网络硬盘里的数据时。",
		},
	},
	"software_inventory": {
		RoleStandalone: {
			Use:     "查看每台服务器装了什么软件、是什么版本。",
			When:    "排查版本问题，或想知道哪些服务器需要升级时。",
			Example: "哪些服务器装了 nginx？分别是什么版本",
		},
		RoleServer: {
			Use:     "查看每台服务器装了什么软件、是什么版本。",
			When:    "排查版本问题，或想知道哪些服务器需要升级时。",
			Example: "哪些服务器装了 nginx？分别是什么版本",
		},
	},
	"locations_networks": {
		RoleStandalone: {
			Use:  "手动登记与修改地点、网络和互通关系。",
			When: "自动整理给不出你要的结果，或要手工调整时。",
		},
		RoleServer: {
			Use:  "手动登记与修改地点、网络和互通关系。",
			When: "自动整理给不出你要的结果，或要手工调整时。",
		},
		RoleClient: {
			Use:  "查看中心机登记的地点和网络。修改请到中心机。",
			When: "想核对自动整理写入的登记时。",
		},
	},
	"command_policy": {
		RoleStandalone: {
			Use:  "在 AI 执行危险命令前拦下它，或先征求你的同意。",
			When: "默认已经开着。想看看会拦什么，或加上自己的规则时。",
		},
		RoleServer: {
			Use:  "在 AI 执行危险命令前拦下它，或先征求你的同意。",
			When: "默认已经开着。想看看会拦什么，或加上自己的规则时。",
		},
		RoleClient: {
			Use:  "查看这台电脑正在使用的危险命令保护规则。修改请到中心机。",
			When: "想确认某类命令会被拦下还是先询问时。",
		},
	},
	"access_tokens": {
		RoleStandalone: {
			Use:  "给少数程序手动签发访问令牌。一般不需要，AI 助手页面会自动处理。",
			When: "某个程序不能走 AI 助手配置，却要调用 sshmgr 时。",
		},
		RoleServer: {
			Use:  "给少数程序手动签发访问令牌。一般不需要，AI 助手页面会自动处理。",
			When: "某个程序不能走 AI 助手配置，却要调用 sshmgr 时。",
		},
	},
}

// FeatureIntro 返回当前角色在指定页面应看到的用途说明。
func (d pageData) FeatureIntro(feature string) featureIntroView {
	role := d.Caps.Role()
	return featureIntroTexts[feature][role]
}
