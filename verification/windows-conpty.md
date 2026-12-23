# Windows interactive audit for slim-agy 1.6.0-slim.2

Tested on Windows 10 build 19045 with `cmd.exe` and PowerShell 7.4.17. The test uses Win32 `CreatePseudoConsole` with a 160 × 50 screen, keyboard input over the ConPTY pipe and continuous VT output capture. The shell launches `slim-agy.exe` without `-p`. Both code pages start at 936. This exercises the Windows Terminal pseudoconsole interface. The graphical Windows Terminal application, font fallback and a physical IME were outside the test.

## Reproduce

From the repository root in PowerShell, use the packaged binary and an offline HTTP server supplied by the test.

```powershell
$env:AGY_CLONE_BIN = (Resolve-Path .\bin\slim-agy.exe).Path
go test -count=1 -v ./tests -run '^TestConsole936$'
```

The test passes a synthetic API key, mock model and loopback Anthropic base URL. No real API credentials or external model service are needed. It runs a separate bare launch without credentials, checks that setup guidance appears, then exercises local help and exit. If PowerShell 7 is unavailable the second shell falls back to Windows PowerShell.

## Findings and regression coverage

- **Encoding.** On `1.6.0-slim.1`, both hosts stayed at `936/936`. Go's wide-character console path already handled Chinese text. The mock server received corrupted command results, including `�����ɹ�` for `命令成功`. The CLI now switches attached console input and output separately and restores them on return. Windows jobs run with `CREATE_NO_WINDOW`, so the PowerShell command also selects UTF-8 for its own pipes.
- **Editing.** The server received `Hello 你好世界` after correcting `错` with Backspace. A bracketed CRLF paste arrived as one message containing `第一行\n第二行`. The test recalls `/help` with ↑, completes `/he` and `@中` with Tab, and checks the streamed reply `Hello 你好世界 ── ✔`. Redraw uses Windows screen-buffer cells to clear wide characters and wrapped rows.
- **Tool calls and approvals.** The next model request contained `文档内容` from `中文.txt`. Command results contained `命令成功` after allow, `approval declined: 拒绝` after deny, and `编辑成功` after editing and re-approving a command. Direct `!echo 本地输出` also displayed readable Chinese.
- **Commands.** Tested `/help`, `/model`, `/status`, `/mode`, `/diff`, `/compact 进度`, `/usage` and `/exit`. Help wraps at command boundaries. Interactive status and usage show labeled counts. Piped and headless reports retain their existing formats.
- **Interruption.** On the prior binary, typing ahead during streaming prevented Ctrl+C from cancelling the HTTP request. The revised test requires both Esc and Ctrl+C to close an open SSE stream and accepts another prompt afterward. It covers Esc in shell entry, Ctrl+C during editing and approval, and a long-running PowerShell command. The test waits on its Windows process handle to verify termination.
- **Cleanup.** The test checks console modes, code pages, bracketed paste teardown, the host process count, and the absence of visible leaked escape sequences or replacement characters. Git status is checked after removing test fixtures when Git is available. The test also directly checks that no workspace `.agy-clone` was created.

## Packaged executable evidence

The following samples came from the same `bin/slim-agy.exe`, version `1.6.0-slim.2`, 25,599,549 bytes. Its SHA-256 is `8cfe3782fca7f2c9e771b9b3a8893f51bc60537d2853592a21f8c351ce115e63`. Code-page pairs are input/output. Modes are the Windows console input/output flags in hexadecimal. Each active sample was taken between two reads of the same raw input mode.

| Launch | Before | Active | Samples | After | Restored modes | Exit code | Attached after exit |
|---|---|---|---:|---|---|---:|---:|
| No key, direct | 936/936 | 65001/65001 | 27 | 936/936 | 1f7/7 | 0 | 1 |
| cmd.exe | 936/936 | 65001/65001 | 2,081 | 936/936 | 1e7/7 | 0 | 1 |
| pwsh.exe | 936/936 | 65001/65001 | 965 | 936/936 | 1f7/7 | 0 | 1 |

Only the observing test host remained attached. All three ConPTY cases passed in 42.84 seconds. The interrupted shell PID in this run was 31120. Both shell cases confirmed that the local SSE server observed cancellation twice and accepted a subsequent prompt. A separate `TestGitWorkspaceRemainsClean` probe also passed.

## Full suite

`go vet ./...` passed. The final source run and the packaged `AGY_CLONE_BIN` run each passed 151 top-level tests plus 28 subtests, with only the opt-in `TestLive` skipped. Both used serial package scheduling (`-p=1`). Earlier runs on the loaded host encountered intermittent timeouts in shell startup, job cleanup and command budgets. Those tests passed on rerun without changing their time limits. The final package run passed `TestStatusLineAndSafeField` in 1.16 seconds, `TestCommandBudgets` in 2.80 seconds, `TestWindowsJobTree` in 3.77 seconds and `TestGitWorkspaceRemainsClean` in 2.61 seconds.
