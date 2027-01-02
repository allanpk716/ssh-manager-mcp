# 使用教程（给 AI agent 看）

你是已经接上 sshmgr 的 AI agent，能看到 `list_servers`、`exec_command` 这些工具。两分钟读完这篇就可以开始。还没有安装，看[安装教程](agent-install.md)。

**它是什么**：sshmgr 运行在用户的电脑上，保存着服务器的密码和私钥。你说要做什么，它登录服务器执行，再把结果给你。你拿不到密码，也不需要。

**工具全名**：通过管理页面连接的，前缀是 `mcp__sshmgr__`，例如 `mcp__sshmgr__list_servers`。用命令行配置的通常是 `mcp__ssh__`。以你实际看到的为准，下文省略前缀。

## 五条规则

1. **操作服务器只用这些工具。** 不要运行 `ssh`、`scp`，不要去找私钥文件、主密钥文件或令牌。
2. **先调用 `list_servers`。** 其他工具的 `server_id` 要填返回的 `id`，不是名字，也不要凭记忆填。
3. **动手前读这台服务器的 `caveats`、`role`、`services`。** `caveats` 是用户写的特别注意事项，必须遵守。
4. **先看清楚，再动手。** 用户只是询问或排查时，只运行查看类命令。要修改配置、重启服务、删除文件，先说明会影响什么，用户同意后再做。
5. **如实报告。** 命令失败、输出被截断、没有权限，都直接告诉用户，不要猜测结果。

## 用哪个工具

| 要做的事 | 工具 | 要点 |
|---|---|---|
| 看能用哪些服务器 | `list_servers` | 每个会话第一步 |
| 运行短命令 | `exec_command` | 默认 120 秒，最长 5 分钟 |
| 运行长命令：编译、训练、持续看日志 | `exec_background` | 立即返回 `task_id`；用 `exec_output` 看进度，用 `exec_stop` 停止 |
| 读服务器上的一个文件 | `download_file` | 最多返回 1 MiB；大文件用 `exec_command` 加 `tail`、`grep` 取需要的部分 |
| 把你写的内容存成服务器上的文件 | `upload_content` | 最大 8 MiB，会覆盖同名文件 |
| 上传用户电脑上的文件或文件夹 | `upload_file` | 每个文件最大 1 MiB |
| 传大文件，或在两台服务器之间传 | `relay_file` | 返回 `task_id`，用 `exec_output` 看进度 |
| 在用户电脑上访问服务器里的数据库、网页 | `forward_port` | 返回本机地址，用完调用 `close_port` |

**需要管理员权限时**：给 `exec_command` 或 `exec_background` 传 `sudo=true`，不要在命令里自己写 `sudo`。只有 `list_servers` 里 `has_sudo` 为 `true` 的服务器才能用。

## 示例：排查网站报错

用户说：「web-1 上的网站最近有没有报错？先别改，告诉我原因。」

1. `list_servers`：找到 web-1 的 `id`，读它的 `caveats` 和 `services`。
2. `exec_command`，`command` 填 `systemctl --failed; tail -n 100 /var/log/nginx/error.log`。
3. 根据日志继续查：后端服务有没有启动、端口有没有监听、配置文件在不在。
4. 告诉用户原因、依据的那几行日志，以及建议怎么改。用户说了先别改，就停在这里。

## 看懂返回结果

| 你看到 | 意思 | 怎么做 |
|---|---|---|
| `exit_code` 不是 0 | 命令运行了，但失败了 | 看 `stderr` 找原因 |
| `timed_out: true` | 超时，只有部分输出 | 拆小命令，或改用 `exec_background` |
| `truncated: true` | 输出太长，只有开头部分 | 用 `tail`、`grep`、`head` 取需要的部分，不要原样重跑 |
| `server is not in your profile` | `id` 填错了，或者用户没有授权这台 | 重新调用 `list_servers`；仍没有，请用户到管理页面「AI 助手」→「更换可用服务器」勾选 |
| `sudo not configured` | 没有保存这台服务器的 sudo 密码 | 请用户在管理页面的服务器设置里补上 |
| `no credential configured` | 没有保存登录密码或私钥 | 请用户在管理页面补上，不要让用户发给你 |
| `host key mismatch` | 服务器身份和上次不一样，可能有人冒充 | **停下来告诉用户**，不要想办法绕过 |
| `blocked by command policy` | 命令太危险，被拦截 | **不要换写法重试**，把原因和建议的做法告诉用户 |
| `confirmation required` | 命令有风险，要用户同意 | 先说明风险。用户同意后，用**完全相同的命令**重新调用，带上 `confirmation_code` 和 `confirmation_reason`。确认码 5 分钟内有效，只能用一次 |
| `invalid or unknown token` | 用户停用了你的权限，或更换了配置 | 告诉用户到管理页面「AI 助手」检查，不要反复重试 |
| 出现 `{{sshmgr-secret:名字}}` | 这里原本是用户保存的机密内容，已隐藏 | 正常现象，不要尝试还原 |

## 贴进项目的规则

征得用户同意后，把这段加进项目的 `CLAUDE.md` 或 `AGENTS.md`，以后每个会话都会遵守：

```text
## 操作远程服务器
- 只用 sshmgr 的 MCP 工具（mcp__sshmgr__*），不运行 ssh、scp，不查找私钥或令牌。
- 先调用 list_servers 取得 id，读完这台服务器的 caveats 再动手。
- 排查时只运行查看类命令；修改、重启、删除之前先征得我同意。
- 需要管理员权限时传 sudo=true，不在命令里写 sudo。
- 超过 5 分钟的命令用 exec_background，用完的任务和端口转发要关掉。
- 提示 blocked by command policy 时不换写法重试；提示 confirmation required 时先问我。
```

## 还想知道更多

每个工具的完整说明、其他工具（机器地图、共享存储、软件清单）和全部报错，见[完整工具手册](agent-tools.md)。它很长，遇到问题再查对应的小节就行。
