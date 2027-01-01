# slim-agy

[英文版](README.md) | [简体中文版](README.zh-CN.md)

**`slim-agy`（`1.6.5-slim.1`）** 是一款零遥测、支持直接使用接口密钥的单文件编程助手，面向 Windows、macOS 和 Linux。它使用 Go 标准库独立实现（`CGO_ENABLED=0`），彻底移除全部遥测/OTLP 上报逻辑，不会向任何官方服务器发送后台数据，默认配置 `500000` 上下文窗口（支持 `--context-window` / `AGY_CONTEXT_WINDOW`）与 `131072` 最大输出（支持 `--max-tokens`）。本版同步了上游至 `1.6.5`（含 `1.6.4` 更新说明）的本地命令行改进。

Windows 版内嵌经过 SHA-256 校验的 `rg.exe` 和 Python 3.13.3。各平台的命令解释器、搜索和工作流支持见[平台差异](#平台差异)。

同系列项目包括 [slim-cc](https://github.com/takagisangmie/slim-cc)（`2.1.351-slim.6`）、[slim-agy](https://github.com/takagisangmie/slim-agy)（`1.6.5-slim.1`）和 [slim-cdx](https://github.com/takagisangmie/slim-cdx)（`0.178.0-slim.5`）。

---

## 安装

前往 [发布页](https://github.com/takagisangmie/slim-agy/releases) 下载对应平台单文件及同一版本的 `SHA256SUMS.txt`。

| 平台 | 架构 | 下载文件 | 体积（`v1.6.5-slim.1`） |
|---|---|---|---:|
| Windows | x64 | `slim-agy-windows-amd64.exe` | 24.66 MiB |
| macOS | Apple Silicon | `slim-agy-darwin-arm64` | 9.50 MiB |
| macOS | Intel | `slim-agy-darwin-amd64` | 10.26 MiB |
| Linux | x86-64 | `slim-agy-linux-amd64` | 10.05 MiB |
| Linux | ARM64 | `slim-agy-linux-arm64` | 9.31 MiB |

### macOS 与 Linux

```sh
(
  set -eu
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case "$(uname -m)" in
    arm64|aarch64) arch=arm64 ;;
    x86_64) arch=amd64 ;;
    *) echo "不支持的 CPU 架构" >&2; exit 1 ;;
  esac
  file="slim-agy-$os-$arch"
  entry=$(grep "  $file$" SHA256SUMS.txt)
  if [ "$os" = darwin ]; then
    printf '%s\n' "$entry" | shasum -a 256 -c -
  else
    printf '%s\n' "$entry" | sha256sum -c -
  fi
  mkdir -p "$HOME/.local/bin"
  install -m 755 "$file" "$HOME/.local/bin/slim-agy"
)
export PATH="$HOME/.local/bin:$PATH"
slim-agy --version
```

macOS 产物未经公证。

### Windows 终端、PowerShell 与 cmd.exe

```powershell
$file = 'slim-agy-windows-amd64.exe'
$hash = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant()
if ((Get-Content SHA256SUMS.txt) -notcontains "$hash  $file") { throw '校验和不匹配' }
Copy-Item -LiteralPath $file -Destination .\slim-agy.exe
.\slim-agy.exe --version
```

---

运行 `.\slim-agy.exe` 进入交互界面。中文 Windows 可以保留 CP936，程序会将当前控制台切换到 UTF-8，退出时分别还原输入和输出代码页。工具启动的 PowerShell 子进程也使用 UTF-8 传输输出。Windows 上的 `/copy`、`/copy N` 和 `/copy btw` 会直接向 `clip.exe` 写入带字节顺序标记的 UTF-16LE 文本，避免在 CP936 下复制中文、标点和表情符号时出现乱码。未配置密钥时，输入 `/login` 并按提示输入密钥，密钥不会回显。登录前仍能使用 `/help` 等本地命令。

用退格键修改中文，用 Tab 补全命令或 `@` 文件路径，用 ↑ 和 ↓ 浏览历史。审批时输入 `y` 允许、`n 原因` 拒绝或 `e` 编辑，修改后的命令会再次接受审批。按 Ctrl+C 取消待处理的审批、正在执行的命令或流式回复。按 Esc 可收起补全列表、退出命令输入或中断生成。用 `/exit` 返回原终端。

## 快速开始

```sh
slim-agy auth login --global --provider openai --base-url https://api.deepseek.com --model deepseek-chat
slim-agy auth status
slim-agy skills
slim-agy -p "检查当前工作区并总结测试计划"
slim-agy acp
slim-agy
```

使用 `--provider anthropic` 连接 Anthropic Messages 接口，使用 `--provider openai` 连接兼容 Chat Completions 的服务，或使用 `--provider responses` 连接 OpenAI Responses API（`/v1/responses`）。命令行参数（`-m`/`--model`、`-i`/`--prompt-interactive`、`--fork`、`--agent`、`--disable-slash-commands`）优先，其后依次为环境变量（`AGY_PROVIDER`、`ANTHROPIC_*`、`OPENAI_*`、`DEEPSEEK_API_KEY`）、工作区配置和用户配置。

三种协议都通过 `x-session-id` 请求头向所配置的服务商发送会话标识。多轮对话、工具调用、重试、压缩和 `resume` 恢复均沿用原标识。子代理会话、分叉会话以及通过 `/clear` 或 `/new` 新建的会话各有独立标识。缺少有效标识时，同一进程内的请求共用一个备用 UUID。

`auth login` 在终端关闭回显并原子写入项目私有目录下的 `auth.json`。加上 `--global` 可写入跨项目使用的 `~/.agy-clone/auth.json`。Windows 限制为当前用户访问，Unix 目录权限为 `0700`，文件权限为 `0600`。

交互模式支持 `/login`、`/logout`、`/config`、`/skills`、`/swarm`、`/agents`、`/usage` 和 `/changelog`。代理可以从 `.agents/skills`、`.agent/skills`、`.agy/skills` 与 `~/.agents/skills` 发现技能，使用 `update_steps` 更新进度，使用 `ask_question` 请求选择，也可以通过 `swarm` 分派任务、分叉会话和切换模型。

Cascade 以 JSONL 格式在本地记录预写日志，支持检查点和会话分叉。可用 `--output-format stream-json` 输出事件流，或用 `--json-schema` 约束响应结构。程序还支持钩子、基于标准输入输出或 HTTP 的 MCP 服务和通过标准输入输出通信的 ACP。

## MCP 服务、图片与网页

```sh
slim-agy mcp add docs -- node ./server.js --stdio
slim-agy mcp add index https://example.org/mcp
slim-agy mcp list
slim-agy mcp remove docs
```

本地可执行程序前的 `--` 可以省略，也支持在 `<name>` 前传入 `-e KEY=VAL`、`-H "Header: Value"` 与 `-t stdio|http`，并可通过 `mcp enable NAME` / `mcp disable NAME` 启停服务。命令行添加的服务保存在项目私有目录下的 `mcp.json`。项目根目录的 `.mcp.json` 和 `--settings` 都支持设置环境变量。同名配置按 `--settings`、命令行保存的配置、项目配置的顺序取用。

```json
{
  "mcpServers": {
    "docs": { "command": "node", "args": ["./server.js"], "env": { "LANG": "en_US.UTF-8" } },
    "index": { "url": "https://example.org/mcp" }
  }
}
```

授权前请检查项目中的命令和参数。本地服务以当前用户身份运行，继承经过凭据过滤的环境变量，并加入显式配置的 `env`。客户端在首次获准调用后启动进程，在当前会话内复用。默认先尝试换行分隔的 JSON-RPC，初始化失败时可改用 `Content-Length` 帧头重试。启动较慢的换行服务可指定 `"framing":"ndjson"`，仅支持帧头的服务可指定 `"framing":"content-length"`。单次调用上限为 60 秒，超时或退出会话时回收进程树。`mcp` 工具组提供 `list_plugin_accounts`、`list_mcp_tools`、`call_mcp_tool`、`list_resources`、`read_resource`、`list_mcp_prompts` 和 `get_mcp_prompt`。

客户端先完成 HTTP 服务的 `initialize` 和 `notifications/initialized` 握手，再查询或调用工具。若服务返回 `Mcp-Session-Id`，后续请求会携带该标识。标准输入输出连接断开时，客户端不会自动重放中断的调用。请先核实操作是否已生效，下次调用时客户端会重新连接并按需刷新工具列表。可通过 `/mcp tools SERVER`、`/mcp resources SERVER`、`/mcp read SERVER URI`、`/mcp prompts SERVER` 或 `/mcp get SERVER NAME [JSON]` 在本地浏览服务内容。

使用支持视觉输入的模型时，可通过 `@screenshot.png` 或 `read_file` 附加图片。PNG、JPEG、GIF 和 WebP 的文件头须与扩展名一致，单张不超过 5 MiB。Anthropic 收到原生图片块，OpenAI 兼容接口通过用户消息接收图片数据地址，工具调用会先补齐对应的工具回复。每张图片估算预留 4,096 个上下文词元。会话日志只保留文字标签，后续轮次若需重新分析原图，请再次附加文件。

加载 `web` 组可使用 `read_url` 读取公网 HTTP(S) 网页。它会移除网页脚本和样式，最多返回 46,080 字节。每次重定向都会重新检查权限和网络策略。全部解析地址必须是公网地址，客户端直接连接已验证的地址。即使授予 `read_url(*)` 权限，私网和云元数据地址仍会被拦截。

## 推理强度与终端控制

通过 `--effort` 选择 `low`、`medium`、`high` 或 `max`，对应 Anthropic 的 `output_config.effort` 和 OpenAI 的 `reasoning_effort`。默认省略该字段。ACP 返回工具调用标识、执行进度和包含缓存读取的用量统计。`session/cancel` 会中断当前轮次，会话仍可继续接收新请求。

在交互模式下，模型生成或命令运行期间按 Ctrl+C 可返回提示符。彩色终端会突出显示工具标题、步骤状态和 `/diff` 的统一差异。设置 `NO_COLOR` 可关闭着色，重定向与 JSON 输出会自动关闭着色。当文件已被外部修改或无法安全显示详细差异时，仍保留行数摘要。

## 1.6.1–1.6.5 本地更新

本机参照程序报告的版本为 `1.6.5`，内置更新记录最新一节为 `1.6.4`（该版本未单列 `1.6.5` 说明）。下列内容汇总本仓实际实现并验证的本地命令行、安全、插件、MCP、ACP 与运行时改进。

- **无头会话过滤、终端标题与配置。** `/config` 新增 `showHeadlessSessions`（默认开启），用于控制未交互恢复的无头会话（`-p` 与 `--input-format stream-json`）是否出现在 `/resume` 和 `agentview` 中；精确 `/resume <id>` 与 `--continue` 保持不过滤。未恢复的无头会话始终不出现在 `@conversation:` 补全、ACP `session/list` 与 `agentview` 搜索中，直至在交互模式或 ACP 中继续对话。`/config` 新增可选 `terminalTitle`（默认关闭，支持 `agentStatus`、`sessionName`、`project`），自定义标题脚本仍优先（包括 `/title off` 暂停时）。状态栏与标题脚本 JSON 现输出 `model.id`、`model.display_name` 和 `model.effort`（支持 `settings.json` 中的对象式 `model` 配置），`orchestrator.planner` 与 `orchestrator.executor` 支持不区分大小写匹配模型 ID。
- **子代理、定制预算与工作树。** 本地子代理默认最大嵌套深度调整为 `5`（`DefaultDepth = 5`）。定制项发现执行 20,000 词元预算，同作用域超限时先淘汰技能、工作流与子代理摘要再淘汰 MCP 服务（保持工作区优先于全局，并跳过放不下的大项而不丢弃后续可容纳的小项）。`/fork` 不再继承父会话的群组/协作板/名册/无头状态。`run_command` 支持 `NotificationTimeoutSeconds` 后台超时提醒。`/add-dir` 补全优先将已输入目录排在子目录之前。Git 工作树创建显式覆盖仓库级 diff/空白配置（`core.longpaths`、`diff.noprefix`、`diff.mnemonicPrefix`、`diff.submodule`、`apply.whitespace`），取消时及时终止残留子进程，失败时清理半成品目录与分支。
- **插件与权限。** 支持 Agent Plugins 1.1 的 `hooks.json` 钩子；交互审核需显式输入 `y`/`Y`（或 `--yes`），钩子变更后须重新审核，`/hooks` 将插件钩子标为只读。`plugin validate` 新增 `auth.json` 严格校验（拒绝注释、尾逗号、未知字段及无效提供方/OAuth2 配置）与 `themes/*.json` 主题校验（计入组件统计，检查空 ID、超限体积、重复 ID、无效颜色、壁纸路径及错放的 `theme/` 目录）。越界符号链接清单与插件/规则目录在读取前即被拒绝。钩子改写工具参数后会重新经过权限检查并同步至 ACP 通知。显式询问规则优先于允许规则，启动变量命令需精确授权。
- **MCP、ACP 与编辑。** MCP HTTP 校验拒绝非规范网址（含凭据、空尾端口、非 ASCII 主机、片段等）且错误不回显网址，同时过滤保留/帧头/超长请求头并告警。MCP 工具发现仅禁用 `required` 引用缺失或 `null` 属性的未组合对象工具而不影响同服务其他工具，调用时剥离未声明的 `toolSummary`，并在加载取消时保留原有连接状态。设置、插件清单与 MCP 配置支持 JSONC。ACP 新增 `session/list`（排除未恢复无头会话），支持纯图片输入及 `cwd`。`edit_file` 拒绝空/缺失替换并保留统一换行；`read_file` 支持本地提取 Office/OpenDocument 文本。
- **同步范围。** 三种接口直连协议继续使用会话内稳定的 `x-session-id`。不包含谷歌账号登录、云端计费、托管插件市场、OAuth、共享服务、远程控制、专有界面、语音及 Gemini 媒体切片。本地工作流运行普通 Python 脚本，不提供托管代理的预算接口。保留零遥测，不包含 OTLP 导出器。

## 本地项目与配置

用 `slim-agy --project review` 启动具名项目，在同一工作区执行 `slim-agy --project review --continue` 恢复会话。`--new-project` 会生成编号并输出到标准错误流。各项目的会话、工件和设置分别存入 `~/.agy-clone/projects/<工作区哈希>/scopes/<项目名哈希>/`。凭据、已安装的插件和已保存的 MCP 服务在工作区内共享。不传这两个参数时沿用原有工作区历史。

- `--log-file 路径` 和 `-cli_log_file 路径` 追加写入脱敏诊断日志。即使开启 `--dangerously-skip-permissions`，`--sandbox` 仍要求人工审批未隔离的命令。该开关本身不提供操作系统级隔离。
- `--add-dir` 和 `/add-dir` 始终保留启动目录为主目录。`/open 路径` 在本地读取获准访问的文件。上述命令及 `@` 引用仅展开 `~`、`~/` 和 `~\`，保留 `~backup` 等字面名称。
- 启动时仅读取项目的 `settings.json`，保留原有格式。`--settings` 接受仅本次运行生效的文件或内联配置。`/hooks set {"UserPromptSubmit":[{"type":"command","command":"echo ready"}]}` 替换项目钩子，保存失败立即显示原因。保存时先解析文件链接，确认目标是普通文件后原子替换。可配置 `"statusLine":{"type":"command","command":"echo ready"}` 在交互提示符上方显示命令结果。
- 有 `a` 选项时，可持久保存当前操作和目标的精确授权。对 `notes.md` 的写入请求输入 `a read_file(notes.md)` 仅保留读取授权并拒绝本次写入。精确授权禁止通配命令、`regex:` 命令及文件系统根目录。Windows 审批建议省略启动程序扩展名，授权仍绑定原始命令。
- Esc 优先收起补全列表或退出 `!` 命令输入，生成时可取消当前轮次。`/new`、`/clear` 和 `/logout` 还会停止后台任务和 `/btw` 提问。`-i` 和 `--prompt-interactive` 在配置验证及会话恢复完成后发送首条提示。关闭 ACP 会话或断开连接时，等待中的审批和提问一并取消。
- `plugin validate` 按字面路径检查目录。`plugin import` 保留自定义 HTTP 请求头，并原子写入 `mcp_config.json`，在 Unix 上使用 `0600` 权限。请妥善保护插件及其中的凭据。

## 恢复会话与审批操作

`--continue`、`resume` 和 `fork` 会恢复会话保存的模式和模型。显式指定的 `--mode` 和 `--model` 优先。启动时，标准错误流会列出恢复和覆盖的设置。恢复后的计划模式保持只读，直到用户主动切换模式。仅当前会话有效的授权会在重启后失效。

- 用 ↑ 和 ↓ 浏览输入历史，用 Tab 补全 `/` 命令或 `@` 路径。带粘贴标记的多行文本会合并为一条消息。部分 Windows 控制台会去掉粘贴标记，此时程序以 220 毫秒的间隔区分普通文本输入，缓慢的粘贴可能被拆分，快速的独立输入可能被合并。设置 `AGY_NO_STATUS=1` 可隐藏提示符状态和输入提示。
- 输入 `y` 单次批准，`s` 在当前会话内按所示范围授权，`e` 修改参数或命令，`n 原因` 拒绝并将理由反馈给模型。修改后的参数会重新接受策略检查。默认按完整参数和目录匹配授权。MCP 按同一服务的只读访问或该服务的单个具名工具分别授权。
- 连续第二次发出相同的工具调用组合会收到提醒，第三次会在执行前停止。MCP 断线采用独立计数，连续失败六次后停止。
- 请求无效或认证失败（400、401、403）仅发一次请求。服务明确表示不支持流式时可切换为非流式请求，429、5xx 等临时故障允许有限次重试。`--output-format stream-json` 中失败的轮次以脱敏后的 `error` 事件结束。

## 请求体积与输出上限

普通单次请求和交互会话默认只声明 **11 个工具**。在 Windows 离线测试中，发往模拟服务的 Anthropic `tools` 数组含缓存标记共 **3,879 字节**，比原先的 8,148 字节减少 52.4%。实际词元数量取决于模型。

代理可调用 `load_tools`，例如传入 `{"groups":["swarm","ask_question"]}`。可选组包括 `search`、`artifacts`、`plan`、`subagent`、`swarm`、`mcp`、`web`、`ask_question`、`memory`、`remote` 和 `extras`。最后一组包含调度、会话检索和审阅工具。`all` 可加载全部可用组，分支工作区使用已有子代理工具。新组按固定顺序追加，恢复会话时保留加载顺序。`--all-tools` 仅在本次运行中声明所有可用工具。计划模式只声明允许在只读阶段使用的工具。权限、管理策略与适配器配置仍然生效。

Anthropic Messages 请求最多标记三个 `cache_control: {"type":"ephemeral"}` 断点，分别位于系统文本、最后一个工具和最新用户消息中最后一个符合条件的内容块。后两个断点随请求增长而移动。带签名的思考块和已保存的历史保持不变。OpenAI 适配器继续使用原有的 Chat Completions 格式。

Anthropic、Chat Completions 与 Responses 协议每次生成的输出上限均默认为 131,072 个词元。压缩上下文时会按配置的输出上限预留空间。可按优先级依次通过 `--max-tokens`、`AGY_MAX_TOKENS` 或 `--settings` 中的 `max_output_tokens` 设置。触及上限且没有完整的工具调用批次时，客户端最多自动续写两次。任意一个工具的参数被截断时，整批工具都不会执行。续写成功后合并文本和用量，超过次数仍被截断则明确报错。

```sh
slim-agy --max-tokens 8192 -p "检查测试"
slim-agy --all-tools
```

## 会话与交互操作

项目私有目录为 `~/.agy-clone/projects/<编号>/`。程序解析工作目录的真实路径，在 Windows 上先转为小写，再取路径 SHA-256 的前 32 个十六进制字符作为编号。若用户主目录不可用或位于工作区内，程序依次尝试工作区外的用户缓存目录、按用户隔离的临时目录。临时文件可能被系统清理。会话、检查点、工件和任务输出都存放在项目私有目录中。工具结果中的 `.agy-output/<编号>.txt` 是供 `read_file` 分页读取的会话内引用。

程序仍可只读加载工作区 `.agy-clone/` 下已有的 `auth.json`、`mcp.json`、`global/` 规则和插件。项目私有目录中的认证配置优先于旧配置，退出登录仅删除已保存的私有配置。仓库中的旧会话历史保留原位，不会自动导入。显式指定的 `--log-file` 等输出路径依然生效。

```sh
slim-agy sessions list
slim-agy resume --last
slim-agy fork --last
slim-agy resume SESSION_ID
```

`fork` 复制会话及工件，输出新会话编号，沿用原工作目录。如需隔离工作副本，使用 `workspace: "branch"` 派发子代理。`research` 用于只读调查，`self` 继承会话上下文，`define_subagent` 可定义自有角色。`swarm` 工具组提供任务分片、共享协作板、成员状态查询、切换模型和终止任务。

会话首次启动时记录工作目录、操作系统、命令解释器、可读取的 Git 分支、规则正文与技能元数据。先读取 `~/.gemini/GEMINI.md` 与 `~/.agy/rules/*.md`，再读取全局规则和工作区规则。每个范围内依次检查 `rules/`、`.agents/rules/`、`.agent/rules/`、`.agy/rules/`、`.antigravity/rules/`，最后加载 `GEMINI.md` 和 `AGENTS.md`。目录中的规则按文件名排序，超过 16 KiB 时优先移除较早加载的低优先级内容。修改规则后可用 `/clear` 开启新会话。

| 输入 | 用途 |
|---|---|
| `@src/main.go` 或 `@"含空格的路径"` | 在用户提示中展开获准读取的文件内容。 |
| `!命令` | 直接运行本地命令，仍受显式审批规则、沙箱和计划模式限制。 |
| `/rules`、`/skills`、`/mcp`、`/hooks`、`/permissions` | 查看已加载的规则路径、技能元数据、允许使用的服务名称、钩子与权限规则。 |
| `/plugin [list\|install\|uninstall\|enable\|disable\|import\|validate]` | 管理本地插件（`plugin.json`、`.claude-plugin`、`.gemini-plugin`、`gemini-extension.json`），自动加载技能、规则、工作流、子代理、钩子与 MCP 配置。 |
| `/teamwork`、`/boost`、`/review-agent`、`/grill-me`、`/learn`、`/goal` | 调用内置 Teamwork 多代理编排（支持 `[skip-interview]` 与 `/teamwork-*`）、Owl 深度代理（`deepcoder`/`deepinvestigator`）、只读代码审阅、分组需求访谈、规则/技能沉淀或持久 `/goal` 循环（`<!-- GOAL_COMPLETE -->`）。 |
| `/btw <问题>`、`/copy [N\|btw]`、`/add-dir [目录]`、`/tasks`、`/memory`、`/rename`、`/thinking` | 在不污染主会话的前提下发起旁路提问、复制回复、附加工作目录、查看后台任务或记忆、重命名会话或切换推理强度。 |
| `/steps`、`/artifacts`、`/artifacts task.md`、`/diff` | 查看步骤、列出或读取会话工件、查看文件改动。 |
| `/usage`、`/cost`、`/context`、`/quota` | 在本地查看累计词元、未缓存输入、缓存读取、输出、缓存命中率和上下文大小。 |
| `/mode [auto\|accept-edits\|plan]`、`/plan`、`/model`、`/swarm [status\|board]` | 查看或切换执行模式、按序号查看共享协作板和管理协作组。 |
| `/help`、`/status`、`/history`、`/last`、`/branches` | 在本地查看命令、会话状态、用户消息、最近一批工具结果或会话分叉。未知命令会在本地提示建议，用 `//` 可发送以斜杠开头的正文。 |
| `/export [path]` | 保存脱敏后的用户和助手正文，不覆盖已有文件。计划模式下禁用。 |
| `/compact [focus]`、`/rewind [N]`、`/clear` | 指定可选的摘要重点并显示压缩前后消息数、撤销最近若干轮（默认一轮）或开始新会话。 |

`artifacts` 工具组提供 `write_artifact` 和 `read_artifact`。工件保存在项目私有目录下的 `brain/<会话编号>/`。可将计划写入 `implementation_plan.md`，将验证记录写入 `walkthrough.md`，在 `scratch/` 中保存草稿。`update_steps` 维护 `task.md`。会话记录和 `checkpoints/` 下的文件原始快照属于本地私有数据，请妥善保护。

`edit_file` 既可接收单个目标和替换文本，也可传入 `{"path":"a.txt","edits":[{"target":"旧值","replacement":"新值"}]}`。所有目标均按修改前的原文定位。目标缺失、匹配不唯一或区间重叠时，会列出失败块编号并取消整次写入。成功后显示增删行数摘要。回滚会先核对文件摘要，再恢复当前会话中由文件工具记录的写入、编辑和工件。检测到外部修改或跨越分叉点时停止。命令、独立子代理会话及外部操作的副作用不在回滚范围内。

`search_files` 使用字面匹配，加载 `search` 后可用 `grep_search` 进行正则搜索。两者都遵循各级 `.gitignore`，排除 `.git` 和 `node_modules`，支持 `includes`、`excludes` 通配模式数组、`output_mode`（`content`、`files_only`、`count`）及 `context` 上下文行数。命令预览上限为 8,192 字节，每页读取上限为 46,080 字节。较长输出提供续读路径和字节偏移。通过 `manage_task` 的 `Action: "log"` 和 `ByteOffset` 增量读取后台输出，使用 `send_input` 发送交互输入。

为保留缓存前缀，仅在序列化历史超过保守上下文字节预算的 65% 或工具交互超过 12 轮时启用微压缩，缩短较早的大型工具结果并保留最近六轮完整内容。需要时由模型总结决策和未决问题，并附上步骤、工件和变更路径。最后按保守的字节预算裁剪较早的完整回合和成对的工具调用与结果，续写也执行同一检查。固定指令或工具定义过大时仍会明确报错。请求裁剪不会修改原始会话记录。

敏感文件访问尝试会留下审计记录。`.env` 等默认拒绝路径仍不可读取。已识别的私钥和凭据文件只返回脱敏标记，后续高影响操作需复核。权限优先级依次为拒绝、询问和允许。

## 会话与工作区行为

- 后台命令将新增的 UTF-8 内容追加到 `.agy-output/<任务编号>.txt`。查询状态时复用同一文件，大段输出可按字节偏移继续读取。写入失败后，重试间隔从 100 毫秒逐次翻倍，最长 30 秒。任务退出时再尝试写入一次。
- ACP 在初始化结果的 `_meta.commands` 中提供命令目录，并在新建或恢复会话时发送 `available_commands_update`。`/usage` 无需调用模型，按当前会话消息序列化后的每四个字节估算一个词元，并分别汇总输入、输出和总用量，重复引用与分叉复制的记录只计一次。`/skills` 在本地列出技能，`/compact` 调用模型生成摘要。
- `--add-dir` 会合并指向同一目录的参数。目录不存在时向标准错误输出警告并跳过，空参数、普通文件或无法访问的路径仍会报错。
- 模型服务返回 HTTP 401 或 403 时，程序提示重新登录。`/logout` 清除当前密钥并删除工作区凭据，`/logout --global` 删除用户凭据。若密钥来自环境变量，请同时更新对应变量。

## 本地管理策略

可用 `AGY_ADMIN_SETTINGS` 指定策略文件路径。未指定时，程序依次查找 `os.UserConfigDir()/slim-agy/admin_settings.json` 和 `~/.agy-clone/admin_settings.json`，采用首个找到的文件。默认位置没有文件时，程序维持原有行为。显式路径无法读取、配置格式错误或深度为负数时，程序会报错退出。

```json
{
  "agentControls": { "allowSubagents": true, "allowSwarm": false, "maxDepth": 2 },
  "mcpControls": { "enabled": true, "allowedServers": ["docs"] },
  "featureControls": { "skills": true, "hooks": false, "run_workflow": false }
}
```

上例允许子代理嵌套两层，禁用群组、钩子和工作流，并将 MCP 服务限定为 `docs`。子代理继承策略，用户设置只能进一步缩小权限。`allowSubagents: false` 或 `maxDepth: 0` 会关闭委派。`mcpControls.enabled: false` 或空的 `allowedServers` 会禁用所有 MCP 服务。省略名单时不增加服务限制。

`featureControls` 支持 `skills`、`hooks`、`acp`、`shell`、`workflows`、`memory` 和具体工具名。设置为 `false` 会禁用相应功能，`true` 不会覆盖权限检查。由组织管理时，请限制策略文件的写权限。按名称筛选服务不会验证服务地址。

---

## 平台差异

| 能力 | macOS 与 Linux | Windows x64 发行版 |
|---|---|---|
| 命令解释器 | `bash -c`，回退 `sh -c` | `pwsh` → 系统 Windows PowerShell 5.1 → `cmd.exe`（均使用 UTF-8） |
| 进程树清理 | 每条命令独立进程组（`-pid` SIGKILL 回收） | Windows 作业对象（关闭即终止 `0x2000`） |
| 文件搜索 | 优先系统 `rg`，缺失时回退纯 Go 搜索 | SHA-256 校验内嵌 `rg.exe` → 系统 `rg` → 纯 Go 搜索 |
| Python 工作流 | 系统 `python3`，回退 `python` | SHA-256 校验内嵌 Python 3.13.3 → 系统 `python.exe`/`py.exe` |

`--settings` 中的 `Python` 路径优先于 `ANTIGRAVITY_PYTHON` 与自动发现。缓存目录使用 `os.UserCacheDir()`。文件工具强制校验工作区边界、拦截符号链接与受保护路径，并保持 `.git` 只读。

---

## 从源码构建与验证

需使用 Go 1.27+（见 [go.mod](go.mod)，零外部依赖）。

```sh
# macOS / Linux
CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o slim-agy ./cmd/agy-clone
go vet ./...
go test -count=1 ./...
```

```powershell
# Windows（含 SHA-256 校验的 ripgrep 与 Python 3.13.3 内嵌组件）
.\scripts\fetch-assets.ps1
.\scripts\build-standalone.ps1 -Assets .build\assets
go vet ./...
go test -count=1 ./...
.\scripts\build-release.ps1
```

[GitHub Actions](.github/workflows/ci-release.yml) 会在 Ubuntu、macOS 和 Windows 上原生运行 `go vet ./...` 与 `go test -count=1 ./...`，推送 `v*` 标签且三平台测试通过后，自动构建五个单文件并发布新版本。

---

## 版本规范与免责声明

- 版本号采用 `<官方版本号>-slim.<修订号>`（例如 `1.6.5-slim.1` 对应上游 `1.6.5`）。
- 本项目为面向研究与本地接口密钥使用的独立洁净室实现，**与 Google 无任何关联、背书或赞助关系**。源码采用 [MIT](LICENSE) 协议开源，Windows 内嵌第三方组件声明见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
