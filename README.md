# slim-agy

**A zero-dependency, API-key-native, single-file clean-room Go coding CLI** tracking upstream **`1.5.31`** (`1.5.31-slim.1`).

> **12.46× smaller** than the upstream 293.9 MiB binary (**23.6 MiB** single Windows x64 `.exe`, pure Go standard library + SHA-256-verified PE Overlay bundling `rg.exe` & official PSF `Python 3.13.3` — zero host Go/Python/Git/rg/pwsh required).
>
> Part of the `slim-*` clean-room coding agent family:
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)** (`2.1.348-slim.1`, 88.3 MiB — Node 24 SEA · Skills · Custom Subagents · Hooks · Worktree)
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)** (`1.5.31-slim.1`, 23.6 MiB — Go PE Overlay + Python 3.13.3 + `rg` · Cascade · Swarm · `update_steps` · ACP)
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)** (`0.177.4-slim.1`, 11.2 MiB — Go PE Overlay + `rg` · 42× smaller · Responses/Chat/Messages · `apply_patch`)

---

## Highlights / 核心特性

- **Direct API Key Access (Dual Protocol / 双协议直连)**
  - **Anthropic Messages API** (`/v1/messages`, `x-api-key`) & **OpenAI Chat Completions API** (`/v1/chat/completions`, `Authorization: Bearer`, works with OpenAI, DeepSeek, OpenRouter, Ollama, vLLM).
  - Precedence: CLI flags (`--provider`, `--api-key`, `--base-url`, `--model`) → Env (`ANTHROPIC_*`, `OPENAI_*`, `DEEPSEEK_API_KEY`, `AGY_PROVIDER`) → Persisted auth with **Windows per-user DACL** (`auth login [--global]` / `/login` / `/config`).
- **Zero-Host-Dependency PE Overlay (`AGYOVL01`)**
  - Stripped Go PE (~9.3 MiB) + verified embedded `rg.exe` (3.89 MiB) + embedded official PSF `Python 3.13.3` (10.38 MiB) unpacked on demand with SHA-256 tamper checks into `%LOCALAPPDATA%\agy-clone\`.
  - Shell fallback: `pwsh` → Windows PowerShell 5.1 (UTF-8) → `cmd.exe` with **Win32 Job Object (`0x2000`)** process-tree cleanup; isolation fallback: `git worktree` → `dircopy`.
- **Full Agent Harness (`1.5.31+` feature alignment)**
  - **Cascade & OneHarness**: 9-state step machine, concurrent sibling read groups, JSONL WAL + snapshots + fork/rewind/compact, `--output-format stream-json`, `--json-schema`, and **`acp`** (Agent Client Protocol stdio JSON-RPC).
  - **Agent Skills (`SKILL.md`)**: progressive discovery across `.agents/skills/`, `.agent/skills/`, and `~/.agents/skills/` + `skills` / `/skills`.
  - **Interactive & Multi-Agent Tools**: **`update_steps`** live checklist, **`ask_question`**, **`run_workflow`** (runs real Python 3.13.3 out of the box), **Enhanced `swarm`** (`add` with `fork`/`tasks`/`n`, `status`, `model` group/`all` hot-switch & stopped-worker revival, `kill`), `/swarm`, `/agents`, `/usage` (deduplicated local billing), `/changelog`, Hooks & HTTP MCP.

---

## Quick Start / 快速开始

Download `slim-agy.exe` from [GitHub Releases](https://github.com/takagisangmie/slim-agy/releases) and run anywhere on Windows 10/11 x64:

```powershell
# 1) Configure your API key
.\slim-agy.exe auth login --provider openai --base-url https://api.deepseek.com --model deepseek-chat
# Or Anthropic Messages API:
.\slim-agy.exe auth login --provider anthropic --model claude-sonnet-4-6

# 2) Inspect status & skills
.\slim-agy.exe auth status
.\slim-agy.exe skills

# 3) Run single-shot, ACP server, or interactive REPL
.\slim-agy.exe -p "Inspect the workspace and run tests"
.\slim-agy.exe acp
.\slim-agy.exe
```

---

## Build & Verify from Source / 从源码构建与验证

Requires Windows amd64 Go 1.24+ (zero external `go.mod` deps). To pack the full single-file overlay, place `rg.exe` and `python-3.13.3-embed-amd64.zip` (hashes in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)) in an assets directory and pass `-Assets`:

```powershell
$env:GOFLAGS = '-buildvcs=false'
.\scripts\build-standalone.ps1 -Assets path\to\assets
go vet ./...
go test -count=1 -v ./...
```

---

## Versioning & Disclaimer / 版本规范与免责声明

- **Versioning**: `<upstream-version>-slim.<patch>` (e.g., `1.5.31-slim.1` tracks upstream `1.5.31`).
- **Disclaimer**: This is an independent clean-room implementation created for research and local API-key usage. It is **not affiliated with, endorsed by, or sponsored by Google**. No proprietary binaries, source code, or prompts from any commercial product are included. Licensed under [MIT](LICENSE); see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
