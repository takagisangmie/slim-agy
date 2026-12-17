# slim-agy

[English](README.md) | [Simplified Chinese](README.zh-CN.md)

**`slim-agy` (`1.5.32-slim.4`)** is a zero-telemetry, single-file coding assistant for Windows, macOS, and Linux. This independent implementation uses the Go standard library (`CGO_ENABLED=0`), removes all telemetry/OTLP outbound reporting, and connects directly to your configured model provider using an API key. This release incorporates selected agent changes from upstream `1.5.31` and `1.5.32`.

The Windows binary bundles SHA-256-verified copies of `rg.exe` and Python 3.13.3. See [platform behavior](#platform-behavior) for shell, search, and workflow support.

Related projects include [slim-cc](https://github.com/takagisangmie/slim-cc) (`2.1.351-slim.4`), [slim-agy](https://github.com/takagisangmie/slim-agy) (`1.5.32-slim.4`), and [slim-cdx](https://github.com/takagisangmie/slim-cdx) (`0.178.0-slim.3`).

---

## Install

Download the binary for your OS and CPU together with `SHA256SUMS.txt` from [GitHub Releases](https://github.com/takagisangmie/slim-agy/releases).

| Platform | CPU | Release Asset | Size (`v1.5.32-slim.4`) |
|---|---|---|---:|
| Windows | x64 | `slim-agy-windows-amd64.exe` | 23.76 MiB |
| macOS | Apple Silicon | `slim-agy-darwin-arm64` | 8.70 MiB |
| macOS | Intel | `slim-agy-darwin-amd64` | 9.37 MiB |
| Linux | x86-64 | `slim-agy-linux-amd64` | 9.18 MiB |
| Linux | ARM64 | `slim-agy-linux-arm64` | 8.50 MiB |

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

Interactive commands include `/login`, `/logout`, `/config`, `/skills`, `/swarm`, `/agents`, `/usage`, and `/changelog`. The agent discovers skills in `.agents/skills`, `.agent/skills`, `.agy/skills`, and `~/.agents/skills`. It can report progress with `update_steps`, collect choices through `ask_question`, and use `swarm` to divide tasks, fork conversations, or switch models.

Cascade stores session events in a local JSONL write-ahead log and supports checkpoints and forks. Use `--output-format stream-json` for event streams or `--json-schema` for structured responses. The CLI also supports hooks, HTTP MCP servers, and ACP over standard input and output.

## Request size and output limits

Regular one-shot and interactive sessions start with **11 tool definitions**. The Windows offline wire test measured **3,737 bytes** for the Anthropic `tools` array, including its cache marker. That reduces the original 8,148-byte payload by 54.1%. Actual token counts depend on the model.

The agent can call `load_tools` with `{"groups":["swarm","ask_question"]}`. Available groups are `search`, `artifacts`, `plan`, `subagent`, `swarm`, `mcp`, `ask_question`, `memory`, `remote`, and `extras`. The last group includes scheduling, transcript search, and review tools. Use `all` to load every available group. Branch workspaces use the existing subagent tools. Loaded groups append in a fixed order and persist when you resume the conversation. `--all-tools` advertises all available tools for the current run. Plan mode advertises only read-only planning tools. Existing permission, administrator, and adapter checks still apply.

Anthropic Messages requests mark up to three locations with `cache_control: {"type":"ephemeral"}`. The markers go on the system text, the last tool, and the last eligible block of the newest user message. The latter two markers move as the request grows. Signed thinking blocks and stored history stay unchanged. The OpenAI adapter keeps its Chat Completions format.

Set the output limit with `--max-tokens`, `AGY_MAX_TOKENS`, or `max_output_tokens` in `--settings`, in that order of precedence. Both Anthropic and OpenAI-compatible requests default to 32,768 output tokens per generation. Context compaction reserves space for the configured output limit. If the model reaches it without a complete tool batch, the client makes at most two continuation requests. A partial tool call invalidates the whole batch. Continued text and token counts are combined on success. Further truncation produces an error.

```sh
slim-agy --max-tokens 8192 -p "Review the tests"
slim-agy --all-tools
```

## Sessions and interactive work

```sh
slim-agy sessions list
slim-agy resume --last
slim-agy fork --last
slim-agy resume SESSION_ID
```

`fork` prints the new session ID and copies the conversation and artifacts. It shares the working directory. Use a subagent with `workspace: "branch"` for an isolated working copy. `research` delegates read-only investigation, `self` inherits conversation context, and `define_subagent` registers a custom role. The `swarm` group provides task sharding, a shared board, worker status, model switching, and cancellation.

The first session snapshot records the working directory, OS, shell, Git branch when available, rule text, and skill metadata. At startup the agent reads `~/.agy/rules/*.md` first, followed by the existing global and workspace rules. Within each scope it checks `rules/`, `.agy/rules/` and `.antigravity/rules/` in that order, then `GEMINI.md` and `AGENTS.md`. Markdown entries are sorted and older, lower-priority entries are dropped first at the 16 KiB budget. Start a new session with `/clear` to pick up changed guidance.

| Input | Effect |
|---|---|
| `@src/main.go` or `@"path with spaces"` | Expand a permitted file reference in a user prompt. |
| `!command` | Run a local command directly, honoring explicit approval rules, sandbox restrictions, and plan mode. |
| `/rules`, `/skills`, `/mcp` | Inspect rule sources, skill metadata, and allowed server names. |
| `/steps`, `/artifacts`, `/artifacts task.md`, `/diff` | View the checklist, list or read session documents, and inspect file changes. |
| `/usage`, `/cost`, `/context` | Inspect token totals, uncached input, cache reads, output, cache hit rate, and context size locally. |
| `/mode [auto\|accept-edits\|plan]`, `/plan`, `/model`, `/swarm` | Inspect or change execution settings and manage workers. |
| `/compact`, `/rewind [N]`, `/clear` | Summarize context, undo recent turns (one by default), or start a fresh conversation. |

The `artifacts` group adds `write_artifact` and `read_artifact`. Documents live under `.agy-clone/brain/<session-id>/`. Use `implementation_plan.md` for a plan, `walkthrough.md` for evidence, and `scratch/` for notes. `update_steps` maintains `task.md`. Conversation records and file preimages in `.agy-clone/checkpoints/` are local private data. Protect this directory as carefully as the workspace.

`edit_file` accepts a single target and replacement or `{"path":"a.txt","edits":[{"target":"old","replacement":"new"}]}`. All targets refer to the same original. Missing, ambiguous or overlapping edits report their block numbers and prevent the entire write. Successful edits return a line-count summary. Rewind checks hashes before restoring tracked writes, edits and artifacts in this session. It stops on external changes or at a fork boundary. Shell commands, independent worker sessions and external side effects are outside its scope.

`search_files` performs a literal search. Load `search` for regular expressions with `grep_search`. Both honor nested `.gitignore` rules, exclude `.git` and `node_modules`, and support `includes` and `excludes` glob arrays, `output_mode` (`content`, `files_only`, `count`) and `context` lines. Command previews use 8,192 bytes. Read pages use 46,080 bytes, with a continuation path and byte offset for larger output. Use `manage_task` with `Action: "log"` and `ByteOffset` to read incremental output, or `send_input` to write to the process.

Context management shortens large, older tool results in the request while keeping the most recent two turns intact. When needed, a model-generated handoff retains decisions and open questions alongside recorded steps, artifacts and changed paths. A final conservative byte budget trims older turns and paired tool exchanges before sending, including during continuations. Oversized fixed instructions or schemas can still cause a clear error. The stored transcript is unchanged by request trimming.

Sensitive file attempts are audited. Default-denied paths such as `.env` remain blocked. Recognized private keys and credential files return a redacted marker and trigger review for subsequent consequential actions. Explicit denies take precedence over approval requests and grants.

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

- Versions follow `<upstream-version>-slim.<patch>` (e.g., `1.5.32-slim.4` tracks upstream `1.5.32`).
- This is an independent clean-room implementation for research and local API-key usage. **Not affiliated with, endorsed by, or sponsored by Google.** Licensed under [MIT](LICENSE). See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
