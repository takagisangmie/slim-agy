# slim-agy

[English](README.md) | [Simplified Chinese](README.zh-CN.md)

**`slim-agy` (`1.6.5-slim.1`)** is a zero-telemetry, single-file coding assistant for Windows, macOS, and Linux. This independent implementation uses the Go standard library (`CGO_ENABLED=0`), removes all telemetry/OTLP outbound reporting, and connects directly to your configured model provider using an API key (default `500000` context window via `--context-window` / `AGY_CONTEXT_WINDOW` and `131072` max output tokens via `--max-tokens`). This release incorporates local CLI changes through upstream `1.6.5` (including the `1.6.4` changelog).

The Windows binary bundles SHA-256-verified copies of `rg.exe` and Python 3.13.3. See [platform behavior](#platform-behavior) for shell, search, and workflow support.

Related projects include [slim-cc](https://github.com/takagisangmie/slim-cc) (`2.1.351-slim.6`), [slim-agy](https://github.com/takagisangmie/slim-agy) (`1.6.5-slim.1`), and [slim-cdx](https://github.com/takagisangmie/slim-cdx) (`0.178.0-slim.5`).

---

## Install

Download the binary for your OS and CPU together with `SHA256SUMS.txt` from [GitHub Releases](https://github.com/takagisangmie/slim-agy/releases).

| Platform | CPU | Release Asset | Size (`v1.6.5-slim.1`) |
|---|---|---|---:|
| Windows | x64 | `slim-agy-windows-amd64.exe` | 24.66 MiB |
| macOS | Apple Silicon | `slim-agy-darwin-arm64` | 9.50 MiB |
| macOS | Intel | `slim-agy-darwin-amd64` | 10.26 MiB |
| Linux | x86-64 | `slim-agy-linux-amd64` | 10.05 MiB |
| Linux | ARM64 | `slim-agy-linux-arm64` | 9.31 MiB |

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

### Windows Terminal, PowerShell and cmd.exe

```powershell
$file = 'slim-agy-windows-amd64.exe'
$hash = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant()
if ((Get-Content SHA256SUMS.txt) -notcontains "$hash  $file") { throw 'Checksum mismatch' }
Copy-Item -LiteralPath $file -Destination .\slim-agy.exe
.\slim-agy.exe --version
```

---

Run `.\slim-agy.exe` to open the interactive prompt. On Chinese Windows the CLI switches the attached console to UTF-8 and restores both code pages on exit. You can leave your shell on CP936. PowerShell tool processes also use UTF-8 for redirected output. On Windows, `/copy`, `/copy N` and `/copy btw` send UTF-16LE with a byte order mark directly to `clip.exe` to preserve Chinese text, punctuation and emoji on CP936. If you have no key, enter `/login` and follow the hidden key prompt. Local commands such as `/help` remain available before login.

Use Backspace to correct Chinese text, Tab to complete a command or `@` file, and ↑ or ↓ for history. Enter `y`, `n reason` or `e` at a command approval. Edited commands go through review again. Ctrl+C cancels a pending approval, a running command or a streaming turn. Esc dismisses a completion or shell entry and can interrupt generation. Use `/exit` to return to the shell.

## Quick Start

```sh
slim-agy auth login --global --provider openai --base-url https://api.deepseek.com --model deepseek-chat
slim-agy auth status
slim-agy skills
slim-agy -p "Inspect the workspace and summarize the test plan"
slim-agy acp
slim-agy
```

Use `--provider anthropic` for Anthropic Messages, `--provider openai` for Chat Completions services (OpenAI, DeepSeek, OpenRouter, Ollama, vLLM), or `--provider responses` for the OpenAI Responses API (`/v1/responses`). Command-line flags (`-m`/`--model`, `-i`/`--prompt-interactive`, `--fork`, `--agent`, `--disable-slash-commands`) take precedence over environment variables (`AGY_PROVIDER`, `ANTHROPIC_*`, `OPENAI_*`, `DEEPSEEK_API_KEY`), followed by workspace and user profiles.

All three protocols send `x-session-id` to the configured provider. The conversation ID stays the same across turns, tool calls, retries, compaction and `resume`. Each subagent conversation, fork, `/clear` or `/new` gets a fresh ID. Calls without a usable ID share a fallback UUID for the lifetime of the process.

`auth login` disables terminal echo and atomically writes `auth.json` in the private project directory. Pass `--global` to use `~/.agy-clone/auth.json` across projects. Windows restricts access to the current user. Unix uses `0700` directories and `0600` files.

Interactive commands include `/login`, `/logout`, `/config`, `/skills`, `/swarm`, `/agents`, `/usage`, and `/changelog`. The agent discovers skills in `.agents/skills`, `.agent/skills`, `.agy/skills`, and `~/.agents/skills`. It can report progress with `update_steps`, collect choices through `ask_question`, and use `swarm` to divide tasks, fork conversations, or switch models.

Cascade stores session events in a local JSONL write-ahead log and supports checkpoints and forks. Use `--output-format stream-json` for event streams or `--json-schema` for structured responses. The CLI also supports hooks, stdio and HTTP MCP servers, and ACP over standard input and output.

## MCP servers, images and web pages

```sh
slim-agy mcp add docs -- node ./server.js --stdio
slim-agy mcp add index https://example.org/mcp
slim-agy mcp list
slim-agy mcp remove docs
```

You can omit `--` before a local executable, or pass `-e KEY=VAL`, `-H "Header: Value"`, and `-t stdio|http` before `<name>`. Use `mcp enable NAME` / `mcp disable NAME` to toggle saved entries. The CLI saves entries in the private project directory as `mcp.json`. Use a workspace `.mcp.json` or `--settings` to configure environment variables. For duplicate server names, `--settings` takes priority, followed by CLI entries and then the project file.

```json
{
  "mcpServers": {
    "docs": { "command": "node", "args": ["./server.js"], "env": { "LANG": "en_US.UTF-8" } },
    "index": { "url": "https://example.org/mcp" }
  }
}
```

Review project commands and their arguments before granting access. Local servers run as your user, with standard credential variables filtered and explicit `env` values added. The client starts a process on first approved use and reuses it within the session. It tries newline-delimited JSON-RPC first and can retry initialization with `Content-Length` framing. Select `"framing":"ndjson"` for a slow-starting line server or `"framing":"content-length"` for a header-only server. Calls time out after 60 seconds. Timeout and session shutdown close the process tree. The `mcp` group provides `list_plugin_accounts`, `list_mcp_tools`, `call_mcp_tool`, `list_resources`, `read_resource`, `list_mcp_prompts` and `get_mcp_prompt`.

HTTP servers must accept `initialize` and `notifications/initialized` before discovery or execution. The client carries any returned `Mcp-Session-Id` on subsequent requests. After a stdio disconnect, check the server for side effects before retrying. The next call reconnects and refreshes tool discovery as needed. The transport never replays an interrupted call. Use `/mcp tools SERVER`, `/mcp resources SERVER`, `/mcp read SERVER URI`, `/mcp prompts SERVER` or `/mcp get SERVER NAME [JSON]` to inspect a server locally.

Use `@screenshot.png` or `read_file` with a vision model. PNG, JPEG, GIF and WebP files must match their extensions and fit within 5 MiB each. Anthropic receives native images. Chat Completions receives image data URLs in user messages after any paired tool replies. The client reserves 4,096 context tokens per image as an estimate. Only a text label enters the session log. Attach the file again to include the original pixels in a later turn.

Load `web` for `read_url`. It reads public HTTP(S) text, strips scripts and styles from HTML and returns up to 46,080 bytes. Each redirect is checked against permission and network rules. All resolved addresses must be public, and the client connects directly to a validated address. Private hosts and metadata services remain blocked even with `read_url(*)` permission.

## Reasoning and terminal controls

Use `--effort low`, `medium`, `high` or `max` to set Anthropic `output_config.effort` or OpenAI `reasoning_effort`. The default omits the field. ACP reports tool call IDs, progress and token usage including cache reads. `session/cancel` interrupts the current turn, and the session can accept another prompt.

In the REPL, press Ctrl+C during generation or a running command to return to the prompt. A color terminal highlights tool titles, step status and unified changes in `/diff`. Set `NO_COLOR` for plain text. Redirected output and JSON modes disable styling. File changes retain a summary when the current file no longer matches its checkpoint or a detailed diff is unavailable.

## Local changes in 1.6.1–1.6.5

The reference executable reports `1.6.5` and its bundled changelog runs through `1.6.4` (no separate `1.6.5` changelog section was published in that build). The list below covers the local CLI, security, plugin, MCP, ACP, and runtime behavior implemented and verified here.

- **Headless sessions, titles, and config.** `/config` adds `showHeadlessSessions` (`on` by default) to control whether unresumed headless CLI runs (`-p` / `--input-format stream-json`) appear in `/resume` and `agentview`, while exact `/resume <id>` and `--continue` remain unfiltered. Unresumed headless runs are always excluded from `@conversation:` completions, ACP `session/list`, and `agentview` search until promoted by an interactive or ACP turn. `/config` also adds opt-in `terminalTitle` (`off` by default; `agentStatus`, `sessionName`, `project`), with custom title scripts still taking precedence (including when paused via `/title off`). Status line and title script JSON now reports `model.id`, `model.display_name`, and `model.effort` (including from saved `model` objects in `settings.json`), and `orchestrator.planner` / `orchestrator.executor` match model IDs case-insensitively.
- **Subagents, customizations, and worktrees.** Default local subagent nesting depth is now `5` (`DefaultDepth = 5`). Customization discovery enforces a 20,000-token budget that evicts skill, workflow, and subagent summaries before MCP tools within the same scope (preserving workspace before global precedence and skipping oversized items without dropping smaller items that still fit). `/fork` drops parent swarm/board/roster/headless state. `run_command` accepts `NotificationTimeoutSeconds` for background-command notices. `/add-dir` completion puts the typed directory first before subdirectories. Git worktree creation overrides repo-local diff/whitespace settings (`core.longpaths`, `diff.noprefix`, `diff.mnemonicPrefix`, `diff.submodule`, `apply.whitespace`), stops lingering child processes cleanly on cancellation, and cleans up partial worktree directories and branches on failure.
- **Plugins and permissions.** Local Agent Plugins 1.1 supply `hooks.json` handlers (`SessionStart`, `UserPromptSubmit`, `PreToolUse`, `PostToolUse`, `Stop`); interactive hook approval requires explicit `y`/`Y` (or `--yes`), modified hook files require re-review, and `/hooks` marks plugin handlers read-only. `plugin validate` now validates `auth.json` (strict JSON without comments/trailing commas, unknown fields, provider/OAuth2 rules) and `themes/*.json` (component counts, IDs, size limits, duplicate IDs, colors, wallpapers, and misplaced `theme/` dirs). Symlinked manifests and plugin/rule directories escaping the workspace or plugin root are rejected before reading. Rewritten tool inputs go through normal permissions and appear in ACP notifications. Explicit `ask` overrides saved `allow`, and launcher-variable commands (`HGMERGE`, `P4EDITOR`, `PYTHONUSERBASE`, etc.) require exact grants.
- **MCP, ACP, and editing.** MCP HTTP validation rejects non-canonical URLs (embedded credentials, trailing empty port, non-ASCII host, fragments) without echoing URLs in errors and filters reserved/framing/oversized headers with a warning. MCP tool discovery disables uncomposed object tools whose `required` names missing/`null` properties without failing the server, strips undeclared `toolSummary` from `tools/call`, and preserves previous server status when a load is canceled. Settings, plugin manifests, and MCP configs accept JSONC (BOM, comments, trailing commas). ACP supports `session/list` (excluding unresumed headless runs), image-only prompts, and `cwd` on load/resume. `edit_file` rejects omitted/null replacements and preserves uniform line endings; `read_file` extracts local Office/OpenDocument text cleanly.
- **Scope.** The three direct API routes retain stable per-conversation `x-session-id` headers. Google sign-in, cloud billing, hosted marketplaces, OAuth, shared servers, remote control, proprietary panels, voice, and Gemini media slicing are excluded. Local Python workflows run ordinary scripts without the hosted agent budget API. No telemetry or OTLP exporter is included.

## Local projects and settings

Start a named project with `slim-agy --project review`. Resume it in the same workspace with `slim-agy --project review --continue`. Use `--new-project` to generate an ID printed on stderr. Each name has its own conversations, artifacts and settings under `~/.agy-clone/projects/<workspace-hash>/scopes/<name-hash>/`. Credentials, installed plugins and saved MCP servers remain workspace-wide. Omitting both flags keeps the existing workspace history.

- `--log-file PATH` and `-cli_log_file PATH` append redacted diagnostics. `--sandbox` requires manual approval for unsandboxed commands even with `--dangerously-skip-permissions`. It does not supply OS isolation.
- `--add-dir` and `/add-dir` keep the launch directory first. `/open PATH` reads a permitted file locally. These paths and `@` references expand only `~`, `~/` and `~\`. A name such as `~backup` stays literal.
- Project `settings.json` is read without rewriting it. `--settings` takes a JSON object or file for this invocation only. `/hooks set {"UserPromptSubmit":[{"type":"command","command":"echo ready"}]}` replaces the project's hooks. Save errors appear immediately. File links resolve to regular targets and updates are atomic. To show a short command result above the interactive prompt, configure `"statusLine":{"type":"command","command":"echo ready"}`.
- Where offered, `a` saves only the exact action and target. For a write prompt, `a read_file(notes.md)` saves read access to the requested file and declines the write. Exact approvals reject wildcard or `regex:` commands and filesystem roots. Launcher suffixes are omitted from Windows suggestions while the original command remains the approval key.
- Esc dismisses completions or leaves `!` input first. During generation, Esc cancels the turn. `/new`, `/clear` and `/logout` also stop background tasks and `/btw` requests. `-i` and `--prompt-interactive` wait for settings validation and session restoration. Closing an ACP session or transport cancels outstanding permission and question requests.
- `plugin validate` treats directory names literally. `plugin import` preserves custom HTTP headers and writes `mcp_config.json` atomically with mode `0600` on Unix. Keep plugin bundles and their credentials private.

## Resuming work and reviewing actions

`--continue`, `resume` and `fork` recover the saved mode and model. Explicit `--mode` and `--model` flags take precedence. The startup summary on stderr identifies restored values and overrides. A resumed plan stays read-only until you explicitly change mode. Session approvals expire on restart.

- Press ↑ or ↓ to navigate input history and Tab to complete a `/` command or an `@` path. Bracketed paste collects multiple lines into one prompt. Some Windows consoles strip paste markers. In that case a 220 ms pause separates unmarked text entries, so slow pastes may split and rapid entries may merge. Set `AGY_NO_STATUS=1` to hide the prompt status and input hint.
- Enter `y` to approve once, `s` to approve the displayed scope for this session, `e` to supply edited JSON arguments or a replacement shell command, or `n reason` to return a denial reason to the model. Edited arguments go through policy checks again. Session grants match the exact arguments and directory by default. MCP grants cover reads on one server or calls to one named tool on that server.
- The second consecutive identical tool batch receives a warning. The third stops before execution. MCP disconnects have a separate limit of six consecutive failures.
- Invalid requests and authentication failures (400, 401, 403) stop after one attempt. Explicit lack of streaming support permits a non-streaming fallback. Transient responses such as 429 and 5xx have bounded retries. A failed turn in `--output-format stream-json` ends with a redacted `error` event.

## Request size and output limits

Regular one-shot and interactive sessions start with **11 tool definitions**. The Windows offline wire test measured **3,879 bytes** for the Anthropic `tools` array, including its cache marker. That reduces the original 8,148-byte payload by 52.4%. Actual token counts depend on the model.

The agent can call `load_tools` with `{"groups":["swarm","ask_question"]}`. Available groups are `search`, `artifacts`, `plan`, `subagent`, `swarm`, `mcp`, `web`, `ask_question`, `memory`, `remote`, and `extras`. The last group includes scheduling, transcript search, and review tools. Use `all` to load every available group. Branch workspaces use the existing subagent tools. Loaded groups append in a fixed order and persist when you resume the conversation. `--all-tools` advertises all available tools for the current run. Plan mode advertises only read-only planning tools. Existing permission, administrator, and adapter checks still apply.

Anthropic Messages requests mark up to three locations with `cache_control: {"type":"ephemeral"}`. The markers go on the system text, the last tool, and the last eligible block of the newest user message. The latter two markers move as the request grows. Signed thinking blocks and stored history stay unchanged. The OpenAI adapter keeps its Chat Completions format.

Set the output limit with `--max-tokens`, `AGY_MAX_TOKENS`, or `max_output_tokens` in `--settings`, in that order of precedence. Anthropic, Chat Completions, and Responses requests all default to 131,072 output tokens per generation. Context compaction reserves space for the configured output limit. If the model reaches it without a complete tool batch, the client makes at most two continuation requests. A partial tool call invalidates the whole batch. Continued text and token counts are combined on success. Further truncation produces an error.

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

The private project directory is `~/.agy-clone/projects/<id>/`. The ID uses the first 32 hexadecimal digits of the SHA-256 hash of the canonical working directory path, lowercased on Windows before hashing. If the home directory is unavailable or inside the workspace, the CLI tries the user cache and then a per-user temporary location outside the workspace. Temporary storage can expire. Sessions, checkpoints, artifacts and task output use this directory. Paths like `.agy-output/<id>.txt` in tool results are session-local references for `read_file`.

Existing workspace `.agy-clone/auth.json`, `mcp.json`, `global/` rules and plugins remain read-only inputs. Saved project credentials take precedence over a legacy profile. Logging out removes the saved profile only. Old repository-local histories stay in place and are not automatically imported. Explicit output paths such as `--log-file` still work as specified.

The first session snapshot records the working directory, OS, shell, Git branch when available, rule text, and skill metadata. At startup the agent reads `~/.gemini/GEMINI.md` and `~/.agy/rules/*.md` first, followed by global and workspace rules. Within each scope it checks `rules/`, `.agents/rules/`, `.agent/rules/`, `.agy/rules/` and `.antigravity/rules/` in that order, then `GEMINI.md` and `AGENTS.md`. Markdown entries are sorted and older, lower-priority entries are dropped first at the 16 KiB budget. Start a new session with `/clear` to pick up changed guidance.

| Input | Effect |
|---|---|
| `@src/main.go` or `@"path with spaces"` | Expand a permitted file reference in a user prompt. |
| `!command` | Run a local command directly, honoring explicit approval rules, sandbox restrictions, and plan mode. |
| `/rules`, `/skills`, `/mcp`, `/hooks`, `/permissions` | Inspect rule sources, skill metadata, allowed MCP servers, configured hooks, and active permission rules. |
| `/plugin [list\|install\|uninstall\|enable\|disable\|import\|validate]` | Manage local plugins (`plugin.json`, `.claude-plugin`, `.gemini-plugin`, `gemini-extension.json`) loading skills, rules, workflows, agents, hooks, and MCP configs. |
| `/teamwork`, `/boost`, `/review-agent`, `/grill-me`, `/learn`, `/goal` | Invoke built-in Teamwork multi-agent orchestration (supports `[skip-interview]` and `/teamwork-*`), Owl deepagent (`deepcoder`/`deepinvestigator`), read-only code review, grouped requirements interview, skill/rule distillation, or persistent `/goal` loop (`<!-- GOAL_COMPLETE -->`). |
| `/btw <question>`, `/copy [N\|btw]`, `/add-dir [dir]`, `/tasks`, `/memory`, `/rename`, `/thinking` | Ask side questions without mutating transcript, copy responses, manage workspace dirs, inspect background tasks or memory, rename session, or toggle thinking effort. |
| `/steps`, `/artifacts`, `/artifacts task.md`, `/diff` | View the checklist, list or read session documents, and inspect file changes. |
| `/usage`, `/cost`, `/context`, `/quota` | Inspect token totals, uncached input, cache reads, output, cache hit rate, and context size locally. |
| `/mode [auto\|accept-edits\|plan]`, `/plan`, `/model`, `/swarm [status\|board]` | Inspect or change execution settings, inspect sequential `#seq` board messages, and manage workers. |
| `/help`, `/status`, `/history`, `/last`, `/branches` | Show commands, session state, user messages, the latest tool results or session forks locally. Unknown commands get a local suggestion. Use `//` for a literal leading slash. |
| `/export [path]` | Save redacted user and assistant text without overwriting existing files. Disabled in plan mode. |
| `/compact [focus]`, `/rewind [N]`, `/clear` | Summarize with optional guidance and show before/after message counts, undo recent turns (one by default), or start a fresh conversation. |

The `artifacts` group adds `write_artifact` and `read_artifact`. Documents live under `brain/<session-id>/` in the private project directory. Use `implementation_plan.md` for a plan, `walkthrough.md` for evidence, and `scratch/` for notes. `update_steps` maintains `task.md`. Keep the logs under `conversations/` and file snapshots under `checkpoints/` private.

`edit_file` accepts a single target and replacement or `{"path":"a.txt","edits":[{"target":"old","replacement":"new"}]}`. All targets refer to the same original. Missing, ambiguous or overlapping edits report their block numbers and prevent the entire write. Successful edits return a line-count summary. Rewind checks hashes before restoring tracked writes, edits and artifacts in this session. It stops on external changes or at a fork boundary. Shell commands, independent worker sessions and external side effects are outside its scope.

`search_files` performs a literal search. Load `search` for regular expressions with `grep_search`. Both honor nested `.gitignore` rules, exclude `.git` and `node_modules`, and support `includes` and `excludes` glob arrays, `output_mode` (`content`, `files_only`, `count`) and `context` lines. Command previews use 8,192 bytes. Read pages use 46,080 bytes, with a continuation path and byte offset for larger output. Use `manage_task` with `Action: "log"` and `ByteOffset` to read incremental output, or `send_input` to write to the process.

To preserve cache prefixes, micro-compaction starts only when serialized history exceeds 65% of the conservative context byte budget or after more than 12 tool exchanges. It shortens large, older tool results while preserving the latest six turns. When needed, a model-generated handoff retains decisions and open questions alongside recorded steps, artifacts and changed paths. A final conservative byte budget trims older turns and paired tool exchanges before sending, including during continuations. Oversized fixed instructions or schemas can still cause a clear error. The stored transcript is unchanged by request trimming.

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
| Shell | `bash -c`, then `sh -c` | `pwsh`, Windows PowerShell 5.1, then `cmd.exe` (UTF-8) |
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

- Versions follow `<upstream-version>-slim.<patch>` (e.g., `1.6.5-slim.1` tracks upstream `1.6.5`).
- This is an independent clean-room implementation for research and local API-key usage. **Not affiliated with, endorsed by, or sponsored by Google.** Licensed under [MIT](LICENSE). See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
