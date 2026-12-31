# 安装教程（给 AI agent 执行）

你是来安装 sshmgr 的 AI agent，这篇是唯一入口。按顺序执行，每一步的「检查」通过了再做下一步。

sshmgr 是运行在用户电脑上的一个程序：它加密保存服务器的密码和私钥，替你登录服务器并执行命令，只把结果交给你。

**装好的标准**：用户重新打开 AI 工具后，你能调用 `list_servers`，并看到用户勾选的服务器。

## 规则

- **能自己做的直接做**：下载、校验、解压、启动、检查。
- **这几件事必须由用户在浏览器页面里做**：填写服务器密码或私钥、勾选你能用哪些服务器、点「连接」。说清楚点哪里，等用户说「好了」再检查。
- **不接触密码和令牌**：
  - 不要让用户把密码、私钥、令牌发进对话。
  - 不要读取 `~/.ssh` 里的私钥、sshmgr 的数据目录（里面有主密钥文件），以及 AI 工具配置文件里的 sshmgr 那一段。
  - 不要替用户运行 `sshmgr projects add` 或 `sshmgr projects rotate`，它们会把令牌打印出来。
- **不覆盖已有安装**：第 0 步发现装过就照那里的说明处理。
- 每一步都可以重复执行。中断后从第 0 步重新检查。

## 第 0 步：检查环境

1. **装在哪里**：装在 AI 工具运行的那个系统里。例如 Claude Code 运行在 Windows 的 WSL 里，就在 WSL 里按 Linux 安装。
2. **有没有装过**：

   ```sh
   command -v sshmgr; ls ~/sshmgr/sshmgr          # macOS / Linux
   claude mcp list; codex mcp list                # 只运行用户装了的那个，输出里不含令牌
   ```

   Windows 在 PowerShell 里用 `Get-Command sshmgr` 和 `Test-Path C:\Tools\sshmgr\sshmgr.exe`。

3. 找到了程序，就运行 `<程序路径> role show`：

   | 结果 | 怎么做 |
   |---|---|
   | `角色=standalone` | 已经装好单机版。跳过第 1 步，从第 2 步继续 |
   | `角色=尚未初始化` | 程序在，还没开始用。跳过第 1 步，从第 2 步继续 |
   | 其他角色 | 这台电脑属于多机部署。**停下来**告诉用户，不要改动 |

4. **有没有图形桌面**：管理页面只在本机打开。没有浏览器的机器，做完第 1 步后看文末的「没有浏览器的机器」。

## 第 1 步：下载并校验

程序要放在固定的位置，以后不要移动，AI 工具会从那里启动它。

**macOS / Linux**

```sh
set -e
VER=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/allanpk716/ssh-manager-mcp/releases/latest | sed 's#.*/v##')
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in arm64|aarch64) ARCH=arm64 ;; *) ARCH=amd64 ;; esac
PKG="sshmgr_${VER}_${OS}_${ARCH}.tar.gz"
BASE="https://github.com/allanpk716/ssh-manager-mcp/releases/download/v${VER}"
TMP=$(mktemp -d)
curl -fL -o "$TMP/$PKG" "$BASE/$PKG"
curl -fL -o "$TMP/checksums.txt" "$BASE/checksums.txt"
WANT=$(awk -v f="$PKG" '$2 == f { print $1 }' "$TMP/checksums.txt")
GOT=$( (sha256sum "$TMP/$PKG" 2>/dev/null || shasum -a 256 "$TMP/$PKG") | awk '{ print $1 }')
[ -n "$WANT" ] && [ "$WANT" = "$GOT" ] && echo "校验通过" || { echo "校验失败，停止"; exit 1; }
mkdir -p ~/sshmgr
tar -xzf "$TMP/$PKG" -C ~/sshmgr sshmgr
~/sshmgr/sshmgr version
```

**Windows（PowerShell，不需要管理员权限）**

```powershell
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$ver  = (Invoke-RestMethod https://api.github.com/repos/allanpk716/ssh-manager-mcp/releases/latest).tag_name.TrimStart('v')
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$pkg  = "sshmgr_${ver}_windows_${arch}.zip"
$base = "https://github.com/allanpk716/ssh-manager-mcp/releases/download/v$ver"
$tmp  = Join-Path $env:TEMP "sshmgr-install-$ver"
New-Item -ItemType Directory -Force $tmp, C:\Tools\sshmgr | Out-Null
Invoke-WebRequest -UseBasicParsing "$base/$pkg" -OutFile "$tmp\$pkg"
Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile "$tmp\checksums.txt"
$want = (Select-String -Path "$tmp\checksums.txt" -SimpleMatch $pkg).Line.Split(' ')[0]
$got  = (Get-FileHash "$tmp\$pkg" -Algorithm SHA256).Hash
if ($want -ne $got) { throw '校验失败，停止' } else { '校验通过' }
Expand-Archive -Force "$tmp\$pkg" C:\Tools\sshmgr
C:\Tools\sshmgr\sshmgr.exe version
```

**检查**：输出「校验通过」和版本号。校验失败就停下来告诉用户，不要运行这个程序。下载失败多半是网络问题：先重试，仍不行就问用户有没有代理。

## 第 2 步：打开管理页面

启动后它会一直运行，所以要放到后台，不要在前台等它结束。

```sh
nohup ~/sshmgr/sshmgr ui > ~/sshmgr/ui.log 2>&1 &     # macOS / Linux
```

```powershell
Start-Process C:\Tools\sshmgr\sshmgr.exe -ArgumentList 'ui'   # Windows，会出现一个黑色窗口，要一直开着
```

**检查**：请用户确认浏览器打开了 sshmgr 的页面。没有自动打开时，把 `ui.log`（Windows 是黑色窗口）里的完整网址给用户。网址只能用一次，失效了就结束这个程序，再启动一次。

## 第 3 步：请用户在页面里操作

把下面这段告诉用户，然后等用户说「好了」：

> 请在刚打开的页面里做这几步：
>
> 1. 第一次打开时，选「只在这台电脑上用」，点「开始使用」。页面会显示**主密钥文件的位置**，请备份这个文件，丢了它，保存的密码就打不开了。
> 2. 添加服务器：填地址、用户名、密码或私钥文件，点「保存并测试连接」，看到绿色的「已连上」。
> 3. 点「下一步：连接 AI 助手」，选你正在用的 AI 工具，勾选允许我使用的服务器，点「连接」。
>
> 密码只填在页面里，不要发给我。做完告诉我一声。

- 页面显示「已检测到」的 Claude Code 和 Codex 可以自动写好配置。
- Cursor 和其他工具，页面会给出一段配置，请用户自己粘贴到页面说明的位置。里面有访问令牌，不要让用户发给你。

## 第 4 步：检查

下面的命令都不会显示密码，Windows 换成 `C:\Tools\sshmgr\sshmgr.exe`：

```sh
~/sshmgr/sshmgr doctor        # 不能有 FAIL
~/sshmgr/sshmgr servers ls    # 能看到用户添加的服务器
claude mcp list               # 或 codex mcp list，能看到 sshmgr
```

- `doctor` 里关于 `serve` 的 `WARN` 可以忽略，那是多机部署才用的。
- `doctor` 有 `FAIL`：照它给出的 `fix` 处理；涉及删除或覆盖数据的，先问用户。
- 列表里没有 sshmgr：请用户回到页面的「AI 助手」，重新连接一次。

## 第 5 步：告诉用户怎么开始

用几句话告诉用户：

1. 装在哪里、什么版本、添加了哪几台服务器。
2. **把 AI 工具完全退出，再重新打开**。当前这个会话看不到新工具。
3. 重新打开后说「列出我可以用的服务器」，能列出来就成功了。
4. 管理页面可以关掉，不影响使用。以后要改，再运行 `sshmgr ui`（Windows 双击 `sshmgr.exe`）。
5. 可以把[使用教程末尾的规则](agent-quickstart.md#贴进项目的规则)加进 `CLAUDE.md` 或 `AGENTS.md`。先问用户要不要，同意了再加。

重新打开后的你，先读[使用教程](agent-quickstart.md)。

## 没有浏览器的机器

用命令行安装。会接触密码和令牌的两步，请用户在**自己的终端窗口**里运行，不要由你执行：

1. 你运行：`~/sshmgr/sshmgr init --role standalone`，把输出里的主密钥文件位置告诉用户，请用户备份。
2. 用户运行：`~/sshmgr/sshmgr servers add --name <名字> --host <地址> --user <用户名> --key <私钥文件路径>`。用密码登录的，把 `--key` 换成 `--password`。
3. 你运行：`~/sshmgr/sshmgr profiles add my-servers`，再运行 `~/sshmgr/sshmgr profiles grant my-servers <名字>`。授权哪几台由用户决定。
4. 用户运行：`~/sshmgr/sshmgr projects add my-agent --profile my-servers`，再按输出的配置片段配到 AI 工具里，其中的 `command` 要写成程序的完整路径。写法见[授权 AI agent](agent-access.md)。

然后回到第 4 步检查。这样配置的名字是 `ssh`，检查列表时找 `ssh`，不是 `sshmgr`。

返回：[项目首页](../README.md)。
