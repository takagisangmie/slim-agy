# Local verification for slim-agy 1.6.4-slim.1

## Reference and scope

The installed Windows x64 `agy.exe` reported `1.6.4`. Its SHA-256 was `a96005a611213c9136a0d54c3b842076c2ee93ee7fd40455e24bd84da1203018`. The local changelog had sections for 1.6.3, 1.6.2 and 1.6.1 above the 1.6.0 baseline. There was no separate 1.6.4 entry. Inspection covered global help, subcommand help (including ACP, MCP, plugins, Agent View, server and conversations) and binary strings for protocol and hook identifiers. These checks establish which interfaces were visible locally. They cannot establish behavior of unpublished features.

The [English](../README.md) and [Chinese](../README.zh-CN.md) guides describe the local implementation and exclusions. The tests use local servers, private profiles and temporary repositories. No live credentials or desktop clipboard are required.

## Reproduction

Go 1.27.4 on Windows x64, `CGO_ENABLED=0` and VCS embedding disabled. Windows suites ran with `-count=1 -v -p=1` in `GOFLAGS`.

| Gate | Result |
|---|---|
| `go vet ./...` | Windows x64, Linux x64/arm64 and macOS x64/arm64 passed |
| `go build -trimpath -ldflags="-s -w" ./cmd/agy-clone` and `go test -c -o <target-dir>/ ./...` | Each of the four Unix targets compiled the CLI and 10 test binaries. Unix tests were not executed on Windows. |
| `go test ./...` | 170 top-level passes, 34 subtest passes, only `TestLive` skipped |
| `go test ./...` with `AGY_CLONE_BIN` set to the rebuilt executable | 170 top-level passes, 34 subtest passes, only `TestLive` skipped |
| `scripts/build-standalone.ps1` with verified local assets | `bin/slim-agy.exe`, 25,763,901 bytes, SHA-256 `049b68abdfdacf121b7af2f0463c70b0dc67388d8012d6e1a8810d0d5d3aa3c8` |
| `bin/slim-agy.exe --version` | `slim-agy 1.6.4-slim.1` |
| `git diff --check` | Passed |

## Regression evidence

- `Test164PluginHookReviewAndPolicy` verifies that a new hook stays inactive until reviewed, a modified hook requires a second review, a rewritten denied path remains unwritten and a damaged registry survives an attempted update.
- `Test164ConfinedDiscovery` exercises directory links within and outside the permitted root. It uses Windows junctions when privileged symlink creation is unavailable.
- `Test164ACPCwdAndMedia` drives one ACP session in two directories, checks each real file read, verifies the tool input notification and sends a PNG without a text prompt. `Test164ElicitationPerTurn` verifies two different decisions on a single reused MCP connection.
- `TestLazyToolWireBudget` measured 11 initial tools and 3,831 bytes including the Anthropic cache marker. The three direct protocol session-header tests, compaction tests, bounded continuation tests, teamwork, board and plan-mode tests passed.
- `TestConsole936` exercised isolated ConPTY sessions in `cmd.exe` and `pwsh.exe`. Input/output pages changed from 936 to 65001 during execution, then returned to 936 with console mode restoration. Clipboard tests used a private capture executable.
- `TestGitWorkspaceRemainsClean` exercised the mock provider in a fresh Git repository. A separate packaged probe ran `--no-server --project clean -p /status` followed by an interactive session with `/help`, `/mode plan` and `/exit`. The working tree contained no `.agy-clone` directory and `git status --porcelain --untracked-files=all` printed nothing.
