# slim-agy

[English](README.md) | [简体中文](README.zh-CN.md)

**`slim-agy`（`1.5.31-slim.2`）** 是一款零外部模块依赖、原生直连 API Key 的跨平台单文件洁净室 Go 编码 CLI，对齐上游 **`1.5.31`**，支持 **Windows x64**、**macOS（Apple Silicon / Intel）** 与 **Linux（x64 / ARM64）**。

> 纯 Go 标准库构建（`CGO_ENABLED=0`）。Linux 与 macOS 单文件仅 **8.3–9.2 MiB**；Windows x64 版（**23.6 MiB**，较原版缩小 **12.5×**）通过 SHA-256 校验的 `AGYOVL01` PE Overlay 内嵌 `rg.exe` 与官方 PSF `Python 3.13.3`。
>
> 隶属 `slim-*` 洁净室精简编码 Agent 家族：
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)**（`2.1.348-slim.2`，87–121 MiB —— Node 24 SEA · Skills · 自定义后台子代理 · Hooks · Worktree）
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)**（`1.5.31-slim.2`，8.3–23.6 MiB —— Go + Windows 内嵌 Python 3.13.3/`rg` · Cascade · Swarm · `update_steps` · ACP）
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)**（`0.177.4-slim.2`，6.5–11.2 MiB —— Go + Windows 内嵌 `rg` · 42× 精简 · Responses/Chat/Messages · `apply_patch`）

---

## 安装

前往 [GitHub Releases](https://github.com/takagisangmie/slim-agy/releases) 下载对应平台单文件及同一版本的 `SHA256SUMS.txt`：

| 平台 | 架构 | 下载文件 | 体积（`v1.5.31-slim.2`） |
|---|---|---|---:|
| Windows | x64 | `slim-agy-windows-amd64.exe` | 23.58 MiB |
| macOS | Apple Silicon | `slim-agy-darwin-arm64` | 8.54 MiB |
| macOS | Intel | `slim-agy-darwin-amd64` | 9.19 MiB |
| Linux | x86-64 | `slim-agy-linux-amd64` | 9.01 MiB |
| Linux | ARM64 | `slim-agy-linux-arm64` | 8.31 MiB |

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

### Windows PowerShell

```powershell
$file = 'slim-agy-windows-amd64.exe'
$hash = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant()
if ((Get-Content SHA256SUMS.txt) -notcontains "$hash  $file") { throw '校验和不匹配' }
Copy-Item -LiteralPath $file -Destination .\slim-agy.exe
.\slim-agy.exe --version
```

---

## 快速开始

```sh
slim-agy auth login --global --provider openai --base-url https://api.deepseek.com --model deepseek-chat
slim-agy auth status
slim-agy skills
slim-agy -p "检查当前工作区并总结测试计划"
slim-agy acp
slim-agy
```

- **双协议直连**：支持 `--provider anthropic`（Anthropic Messages `/v1/messages`）与 `--provider openai`（Chat Completions `/v1/chat/completions`，兼容 OpenAI、DeepSeek、OpenRouter、Ollama、vLLM）。优先级：CLI 参数 → 环境变量（`AGY_PROVIDER`、`ANTHROPIC_*`、`OPENAI_*`、`DEEPSEEK_API_KEY`）→ 工作区/用户目录认证文件。
- **凭据持久化**：`auth login` 在终端关闭回显读取密钥，以原子替换写入 `.agy-clone/auth.json`（加 `--global` 写入用户目录）。Windows 限制仅当前用户 DACL 访问，Unix 使用 `0700` 目录与 `0600` 文件权限。
- **完整 Agent 引擎**：支持 Cascade JSONL WAL、检查点与分叉；**Agent Skills（`SKILL.md`）**（自动扫描 `.agents/skills`、`.agent/skills` 与 `~/.agents/skills`）；**`update_steps`** 实时步骤清单、**`ask_question`**、**`run_workflow`**（Python 工作流）、**增强 `swarm`**（任务分片、历史 `fork`、按组/全部 `all` 热切模型与唤醒 `stopped` 成员）；支持 `--output-format stream-json`、`--json-schema`、Hooks、HTTP MCP、ACP stdio 与 REPL 命令（`/login`、`/config`、`/skills`、`/swarm`、`/agents`、`/usage`、`/changelog`）。

---

## 平台差异

| 能力 | macOS 与 Linux | Windows x64 发行版 |
|---|---|---|
| Shell | `bash -c`，回退 `sh -c` | `pwsh` → 系统 Windows PowerShell 5.1（UTF-8）→ `cmd.exe` |
| 进程树清理 | 每条命令独立进程组（`-pid` SIGKILL 回收） | Win32 Job Object（关闭即终止 `0x2000`） |
| 文件搜索 | 优先系统 `rg`，缺失时回退纯 Go 搜索 | SHA-256 校验内嵌 `rg.exe` → 系统 `rg` → 纯 Go 搜索 |
| Python 工作流 | 系统 `python3`，回退 `python` | SHA-256 校验内嵌 Python 3.13.3 → 系统 `python.exe`/`py.exe` |

`--settings` 中的 `Python` 路径优先于 `ANTIGRAVITY_PYTHON` 与自动发现。缓存目录使用 `os.UserCacheDir()`。文件工具强制校验工作区边界、拦截符号链接与受保护路径，并保持 `.git` 只读。

---

## 从源码构建与验证

需使用 Go 1.27+（见 [go.mod](go.mod)，零外部依赖）：

```sh
# macOS / Linux
CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o slim-agy ./cmd/agy-clone
go vet ./...
go test -count=1 ./...
```

```powershell
# Windows（含 SHA-256 校验的 ripgrep 与 Python 3.13.3 Overlay）
.\scripts\fetch-assets.ps1
.\scripts\build-standalone.ps1 -Assets .build\assets
go vet ./...
go test -count=1 ./...
.\scripts\build-release.ps1
```

[GitHub Actions](.github/workflows/ci-release.yml) 会在 Ubuntu、macOS 和 Windows 上原生运行 `go vet ./...` 与 `go test -count=1 ./...`，推送 `v*` 标签且三平台全绿后自动构建 5 平台单文件并发布 Release。

---

## 版本规范与免责声明

- **版本规范**：采用 `<官方版本号>-slim.<修订号>`（例如 `1.5.31-slim.2` 对应上游 `1.5.31`）。
- **免责声明**：本项目为面向研究与本地 API Key 使用的独立洁净室实现，**与 Google 无任何关联、背书或赞助关系**。源码采用 [MIT](LICENSE) 协议开源，Windows Overlay 第三方组件声明见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
