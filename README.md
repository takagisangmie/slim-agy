# slim-agy

[English](README.md) | [Simplified Chinese](README.zh-CN.md)

**`slim-agy` (`1.5.32-slim.3`)** is a zero-telemetry, single-file coding assistant for Windows, macOS, and Linux. This independent implementation uses the Go standard library (`CGO_ENABLED=0`), removes all telemetry/OTLP outbound reporting, and connects directly to your configured model provider using an API key. This release incorporates selected agent changes from upstream `1.5.31` and `1.5.32`.

The Windows binary bundles SHA-256-verified copies of `rg.exe` and Python 3.13.3. See [platform behavior](#platform-behavior) for shell, search, and workflow support.

Related projects include [slim-cc](https://github.com/takagisangmie/slim-cc) (`2.1.351-slim.3`), [slim-agy](https://github.com/takagisangmie/slim-agy) (`1.5.32-slim.3`), and [slim-cdx](https://github.com/takagisangmie/slim-cdx) (`0.178.0-slim.2`).

---

## Install

Download the binary for your OS and CPU together with `SHA256SUMS.txt` from [GitHub Releases](https://github.com/takagisangmie/slim-agy/releases).

| Platform | CPU | Release Asset | Size (`v1.5.32-slim.3`) |
|---|---|---|---:|
| Windows | x64 | `slim-agy-windows-amd64.exe` | 23.66 MiB |
| macOS | Apple Silicon | `slim-agy-darwin-arm64` | 8.60 MiB |
| macOS | Intel | `slim-agy-darwin-amd64` | 9.27 MiB |
| Linux | x86-64 | `slim-agy-linux-amd64` | 9.08 MiB |
| Linux | ARM64 | `slim-agy-linux-arm64` | 8.38 MiB |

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

Use `--provider anthropic` for Anthropic Messages or `--provider openai` for Chat Completions services such as OpenAI, DeepSeek, OpenRouter, Ollama, and vLLM. Command-line flags take precedence over environment variables (`AGY_PROVIDER`, `ANTHROPIC_*`, `OPENAI_*`, `DEEPSEEK_API_KEY`), followed by workspace and user profiles.

`auth login` disables terminal echo and atomically writes `.agy-clone/auth.json`. Pass `--global` to store the file in your home directory. Windows restricts access to the current user. Unix uses `0700` directories and `0600` files.

Interactive commands include `/login`, `/logout`, `/config`, `/skills`, `/swarm`, `/agents`, `/usage`, and `/changelog`. The agent discovers skills in `.agents/skills`, `.agent/skills`, and `~/.agents/skills`. It can report progress with `update_steps`, collect choices through `ask_question`, and use `swarm` to divide tasks, fork conversations, or switch models.

Cascade stores session events in a local JSONL write-ahead log and supports checkpoints and forks. Use `--output-format stream-json` for event streams or `--json-schema` for structured responses. The CLI also supports hooks, HTTP MCP servers, and ACP over standard input and output.

## Request size and output limits

Regular one-shot and interactive sessions start with **11 tool definitions**. The Windows offline wire test measured **3,492 bytes** for the Anthropic `tools` array, including its cache marker. That reduces the original 8,148-byte payload by 57.1%. Actual token counts depend on the model.

The agent can call `load_tools` with `{"groups":["swarm","ask_question"]}`. Available groups are `plan`, `subagent`, `swarm`, `mcp`, `ask_question`, `memory`, `remote`, and `extras`. The last group includes scheduling, transcript search, and review tools. Use `all` to load every available group. Branch workspaces use the existing subagent tools. Loaded groups append in a fixed order and persist when you resume the conversation. `--all-tools` advertises all available tools for the current run. Plan mode advertises only read-only planning tools. Existing permission, administrator, and adapter checks still apply.

Anthropic Messages requests mark up to three locations with `cache_control: {"type":"ephemeral"}`. The markers go on the system text, the last tool, and the last eligible block of the newest user message. The latter two markers move as the request grows. Signed thinking blocks and stored history stay unchanged. The OpenAI adapter keeps its Chat Completions format.

Set the output limit with `--max-tokens`, `AGY_MAX_TOKENS`, or `max_output_tokens` in `--settings`, in that order of precedence. Both Anthropic and OpenAI-compatible requests default to 32,768 output tokens per generation. Context compaction reserves space for the configured output limit. If the model reaches it without a complete tool batch, the client makes at most two continuation requests. A partial tool call invalidates the whole batch. Continued text and token counts are combined on success. Further truncation produces an error.

```sh
slim-agy --max-tokens 8192 -p "Review the tests"
slim-agy --all-tools
```

## Session and workspace behavior

- Background commands append new UTF-8 output to `.agy-output/<task-id>.txt`. Status checks reuse the file and return a byte offset for long output. Write failures trigger exponential backoff from 100 ms to 30 seconds, with one final write attempt at exit.
- ACP includes the command catalog in `_meta.commands` during initialization and sends `available_commands_update` when a client creates or restores a session. `/usage` estimates context at four serialized message bytes per token and reports input, output, and total tokens locally. It counts repeated session links and inherited usage records once. `/skills` lists skills locally. `/compact` calls the model to summarize the session.
- Repeated `--add-dir` flags pointing to the same directory count once. Missing directories produce a warning on standard error and are skipped. Empty arguments, files, and inaccessible paths still fail.
- HTTP 401 and 403 responses include sign-in guidance. `/logout` clears the active key and removes the workspace profile. Use `/logout --global` to remove the user profile. Update any environment variables that supply credentials separately.

## Local administrator policy

Set `AGY_ADMIN_SETTINGS` to a file path. Otherwise the CLI checks `os.UserConfigDir()/slim-agy/admin_settings.json` and then `~/.agy-clone/admin_settings.json`, using the first file found. Absent default files leave behavior unchanged. An unreadable explicit path, malformed policy, or negative depth stops startup.

```json
{
  "agentControls": { "allowSubagents": true, "allowSwarm": false, "maxDepth": 2 },
  "mcpControls": { "enabled": true, "allowedServers": ["docs"] },
  "featureControls": { "skills": true, "hooks": false, "run_workflow": false }
}
```

This example allows two levels of subagents, disables swarm, hooks, and workflows, and permits only the MCP server named `docs`. Workers inherit the policy. User settings can impose tighter limits. Set `allowSubagents` to `false` or `maxDepth` to `0` to disable delegation. Set `mcpControls.enabled` to `false` or `allowedServers` to `[]` to block all MCP servers. Omitting the list leaves names unrestricted.

`featureControls` accepts `skills`, `hooks`, `acp`, `shell`, `workflows`, `memory`, and individual tool names. A value of `false` disables the feature. A value of `true` preserves ordinary permission checks. Restrict write access to managed files. The server list filters names and does not verify endpoint addresses.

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

Requires Go 1.27+ (declared in [go.mod](go.mod), zero external modules).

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

- Versions follow `<upstream-version>-slim.<patch>` (e.g., `1.5.32-slim.3` tracks upstream `1.5.32`).
- This is an independent clean-room implementation for research and local API-key usage. **Not affiliated with, endorsed by, or sponsored by Google.** Licensed under [MIT](LICENSE). See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
