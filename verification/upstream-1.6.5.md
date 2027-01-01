# Local verification for slim-agy 1.6.5-slim.1

## Reference and scope

The installed Windows x64 `agy.exe` reported `1.6.5`. Its size was `334,714,944` bytes and its SHA-256 was `65be95b087d25a79a05454a0ecf20c55f17268f162f95f908ce926acc3379954`. The local changelog included a new `1.6.4` section above `1.6.3`; no separate `1.6.5` changelog entry was published in that build. Inspection covered `--version`, `changelog`, global help, subcommand help (`acp`, `agent`, `agentview`, `conversations`, `mcp`, `plugin`, `plugin validate`, `server`, `models`, `usage`, `remote-control`), and binary strings for new settings, validation rules, and Git worktree flags.

The [English](../README.md) and [Chinese](../README.zh-CN.md) guides describe the local implementation and exclusions. All tests use local mock servers, private profiles, and temporary directories; no live credentials, desktop windows, or system clipboard were touched.

## Reproduction

Go `1.27.4` on Windows x64, `CGO_ENABLED=0`, and VCS embedding disabled (`-buildvcs=false`). Windows test suites ran with `-count=1 -v -p=1`.

| Gate | Result |
|---|---|
| `go vet ./...` | Windows x64, Linux x64/arm64, and macOS x64/arm64 passed |
| `scripts/build-release.ps1` (`linux/darwin` `amd64/arm64` + `windows-amd64`) | Built all 5 binaries and `bin/release/SHA256SUMS.txt` |
| `go test -c -buildvcs=false -o .build/<target>/ ./...` | Each of the four Unix targets compiled all 11 test binaries (Unix tests not executed on Windows) |
| `go test -buildvcs=false -count=1 -v -p=1 ./...` | 183 top-level passes, 40 subtest passes, only `TestLive` skipped |
| `go test -buildvcs=false -count=1 -v -p=1 ./...` with `AGY_CLONE_BIN=bin/slim-agy.exe` | 183 top-level passes, 40 subtest passes, only `TestLive` skipped |
| `scripts/build-standalone.ps1` with verified local assets | `bin/slim-agy.exe`, 25,854,013 bytes (24.66 MiB), SHA-256 `cd68cc74e68051c45692f268f7800303de71508ec71281ee15168a131507e036` |
| `bin/slim-agy.exe --version` | `slim-agy 1.6.5-slim.1` |
| `git diff --check` | Passed |

## Regression evidence

- `Test165HeadlessSessionFilteringAndACPList` verifies `showHeadlessSessions` defaults to `on`, `/config showHeadlessSessions off` hides unresumed headless runs from `agentview` and `/resume`, `agentview <search>`, `@conversation:`, and ACP `session/list` always exclude unresumed headless runs even when the setting is `on`, and sending a turn via ACP promotes the headless session into interactive listings.
- `Test165TerminalTitleAndScriptInfo` and `Test165ModelObjectConfigAndOrchestrator` verify opt-in `terminalTitle` JSON parsing and persistence, built-in `status · session · project` formatting, paused custom title script precedence (`/title off`), `model.id` / `model.display_name` / `model.effort` resolution in status/title JSON, and case-insensitive `orchestrator.planner` / `orchestrator.executor` model matching.
- `Test165CustomizationBudgetPriority` verifies the 20,000-token customization budget evicts skills/workflows/subagents before MCP tools within the same scope, preserves workspace-before-global precedence, and skips oversized entries without dropping smaller entries that still fit.
- `Test165Depth5AndNotificationTimeout` verifies local subagent nesting fails at depth 5 (`DefaultDepth = 5`) while allowing depth 4, and verifies `run_command` `NotificationTimeoutSeconds` bounds validation.
- `Test165PluginValidateAuthAndThemes` and `Test165PluginEscapingManifestSymlinkRejected` verify strict `auth.json` validation (rejecting comments, unknown fields, empty providers, non-HTTPS OAuth2 URLs, and non-`api_key` `optional`), `themes/*.json` validation and component counting, `.antigravity-plugin/plugin.json` root resolution, and pre-read rejection of symlinked/junctioned manifests escaping the plugin root.
- `Test165ValidateURLAndFilterHeaders`, `Test165MCPToolSchemaAndToolSummary`, and `Test165CanceledLoadPreservesStatus` verify non-echoing canonical MCP URL checks, reserved/framing header filtering, invalid uncomposed object tool schema filtering, undeclared `toolSummary` stripping (while preserving declared `toolSummary`), and status preservation on canceled MCP loads.
- `Test165WorktreeWithCustomGitConfig` and `Test165ForkDropsSwarmAndHeadless` verify Git worktree creation succeeds with hostile repo-local Git config (`diff.external`, `diff.noprefix`, `diff.mnemonicPrefix`, `apply.whitespace`) while preserving uncommitted changes, and `/fork` drops parent swarm/board/roster/headless state.
- `Test165EditorAddDirAndConversationCompletion` verifies `/add-dir` completion places the typed directory ahead of subdirectories and `@conversation:` completion uses only non-headless sessions.
- `TestLazyToolWireBudget` measured 11 initial tools and 3,879 bytes including the Anthropic cache marker (all 36 tools: 10,322 bytes). `TestConsole936`, clipboard UTF-16LE BOM tests, stable `x-session-id` tests across all 3 protocols, `security.PhysicalPath` tests, and `TestGitWorkspaceRemainsClean` all passed.
