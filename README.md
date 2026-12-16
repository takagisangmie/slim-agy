# slim-agy

[English](README.md) | [简体中文](README.zh-CN.md)

**`slim-agy` (`1.5.31-slim.2`)** is a zero-dependency, API-key-native, single-file clean-room Go coding CLI for **Windows x64**, **macOS (Apple Silicon & Intel)**, and **Linux (x64 & ARM64)** tracking upstream `1.5.31`.

> Built purely with the Go standard library (`CGO_ENABLED=0`). Linux and macOS binaries are **8.3–9.2 MiB**; Windows x64 (**23.6 MiB**, **12.5× smaller** than upstream) bundles SHA-256-verified `rg.exe` and official PSF `Python 3.13.3` via an `AGYOVL01` PE Overlay.
>
> Part of the `slim-*` clean-room coding agent family:
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)** (`2.1.348-slim.2`, 87–121 MiB — Node 24 SEA · Skills · Custom Subagents · Hooks · Worktree)
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)** (`1.5.31-slim.2`, 8.3–23.6 MiB — Go + Windows Python 3.13.3/`rg` · Cascade · Swarm · `update_steps` · ACP)
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)** (`0.177.4-slim.2`, 6.5–11.2 MiB — Go + Windows `rg` · 42× smaller · Responses/Chat/Messages · `apply_patch`)

---

## Install

Download the binary for your OS and CPU together with `SHA256SUMS.txt` from [GitHub Releases](https://github.com/takagisangmie/slim-agy/releases).

| Platform | CPU | Release Asset | Size (`v1.5.31-slim.2`) |
|---|---|---|---:|
| Windows | x64 | `slim-agy-windows-amd64.exe` | 23.58 MiB |
| macOS | Apple Silicon | `slim-agy-darwin-arm64` | 8.54 MiB |
| macOS | Intel | `slim-agy-darwin-amd64` | 9.19 MiB |
| Linux | x86-64 | `slim-agy-linux-amd64` | 9.01 MiB |
| Linux | ARM64 | `slim-agy-linux-arm64` | 8.31 MiB |

### macOS and Linux

```sh
(
  set -eu
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case "$(uname -m)" in
    arm64|aarch64) arch=arm64 ;;
    x86_64) arch=amd64 ;;
    *) echo "Unsupported CPU" >&2; exit 1 ;;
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

macOS binaries are not notarized.

### Windows PowerShell

```powershell
$file = 'slim-agy-windows-amd64.exe'
$hash = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant()
if ((Get-Content SHA256SUMS.txt) -notcontains "$hash  $file") { throw 'Checksum mismatch' }
Copy-Item -LiteralPath $file -Destination .\slim-agy.exe
.\slim-agy.exe --version
```

---

## Quick Start

```sh
slim-agy auth login --global --provider openai --base-url https://api.deepseek.com --model deepseek-chat
slim-agy auth status
slim-agy skills
slim-agy -p "Inspect the workspace and summarize the test plan"
slim-agy acp
slim-agy
```

- **Dual Protocol**: `--provider anthropic` (Anthropic Messages `/v1/messages`) or `--provider openai` (Chat Completions `/v1/chat/completions`, compatible with OpenAI, DeepSeek, OpenRouter, Ollama, and vLLM). Precedence: CLI flags → env (`AGY_PROVIDER`, `ANTHROPIC_*`, `OPENAI_*`, `DEEPSEEK_API_KEY`) → workspace/global auth profiles.
- **Credential Storage**: `auth login` reads keys without terminal echo and stores `.agy-clone/auth.json` (or `~/.agy-clone/auth.json` with `--global`) atomically using a per-user Windows DACL or Unix `0700`/`0600` permissions.
- **Agent Harness**: Cascade JSONL WAL + checkpoints + forks, **Agent Skills (`SKILL.md`)** across `.agents/skills`, `.agent/skills`, and `~/.agents/skills`, **`update_steps`**, **`ask_question`**, **`run_workflow`** (Python), **Enhanced `swarm`** (task sharding, history `fork`, `model` group/`all` hot-switch & stopped-worker revival), `--output-format stream-json`, `--json-schema`, Hooks, HTTP MCP, ACP stdio, and REPL commands (`/login`, `/config`, `/skills`, `/swarm`, `/agents`, `/usage`, `/changelog`).

---

## Platform Behavior

| Feature | macOS and Linux | Windows x64 Release |
|---|---|---|
| Shell | `bash -c`, then `sh -c` | `pwsh`, Windows PowerShell 5.1 (UTF-8), then `cmd.exe` |
| Process Cleanup | Dedicated process group per command (`-pid` SIGKILL) | Win32 Job Object (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, `0x2000`) |
| File Search | System `rg` when on PATH, otherwise Go | SHA-256-verified embedded `rg.exe`, then system `rg`, then Go |
| Python Workflows | System `python3`, then `python` | SHA-256-verified embedded Python 3.13.3, then system `python.exe`/`py.exe` |

`--settings` `Python` path overrides `ANTIGRAVITY_PYTHON` and automatic detection. Cache directories use `os.UserCacheDir()`. File tools enforce workspace boundaries, block symlinks and protected paths, and keep `.git` read-only.

---

## Build & Verify from Source

Requires Go 1.27+ (declared in [go.mod](go.mod), zero external modules):

```sh
# macOS / Linux
CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o slim-agy ./cmd/agy-clone
go vet ./...
go test -count=1 ./...
```

```powershell
# Windows (with verified ripgrep + Python 3.13.3 overlay)
.\scripts\fetch-assets.ps1
.\scripts\build-standalone.ps1 -Assets .build\assets
go vet ./...
go test -count=1 ./...
.\scripts\build-release.ps1
```

[GitHub Actions](.github/workflows/ci-release.yml) runs `go vet ./...` and `go test -count=1 ./...` natively on Ubuntu, macOS, and Windows and publishes all five binaries with `SHA256SUMS.txt` on `v*` tags.

---

## Versioning & Disclaimer

- **Versioning**: `<upstream-version>-slim.<patch>` (e.g., `1.5.31-slim.2` tracks upstream `1.5.31`).
- **Disclaimer**: Independent clean-room implementation for research and local API-key usage. **Not affiliated with, endorsed by, or sponsored by Google.** Licensed under [MIT](LICENSE); see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
