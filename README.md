# slim-agy

**`1.5.31-slim.2`** is an independent Go coding CLI for Windows, macOS and Linux. The CLI uses only the Go standard library. Each release provides five native executables and a `SHA256SUMS.txt` manifest.

> Part of the `slim-*` clean-room coding agent family:
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)** (`2.1.348-slim.1`, 88.3 MiB — Node 24 SEA · Skills · Custom Subagents · Hooks · Worktree)
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)** (`1.5.31-slim.2`, Windows, macOS and Linux · Cascade · Swarm · `update_steps` · ACP)
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)** (`0.177.4-slim.1`, 11.2 MiB — Go PE Overlay + `rg` · 42× smaller · Responses/Chat/Messages · `apply_patch`)

## Install / 安装

Download the binary for your operating system and CPU together with `SHA256SUMS.txt` from the same [GitHub Release](https://github.com/takagisangmie/slim-agy/releases).

| Platform | Download |
| --- | --- |
| Windows x64 | `slim-agy-windows-amd64.exe` |
| macOS on Apple silicon | `slim-agy-darwin-arm64` |
| macOS on Intel | `slim-agy-darwin-amd64` |
| Linux x86-64 | `slim-agy-linux-amd64` |
| Linux ARM64 | `slim-agy-linux-arm64` |

### macOS and Linux

Run the following in the directory containing the two downloaded files. The commands select the native executable, check its digest, and install it for the current user.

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

Add the `export PATH` line to your shell profile to keep the command available in new terminals. The macOS build is not notarized.

### Windows

Run in PowerShell from the download directory.

```powershell
$file = 'slim-agy-windows-amd64.exe'
$hash = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant()
if ((Get-Content SHA256SUMS.txt) -notcontains "$hash  $file") { throw 'Checksum mismatch' }
Copy-Item -LiteralPath $file -Destination .\slim-agy.exe
.\slim-agy.exe --version
```

## Quick start / 快速开始

Run these commands from your project. On Windows use `.\slim-agy.exe` if you have not added its directory to PATH.

```sh
slim-agy auth login --global --provider openai --base-url https://api.deepseek.com --model deepseek-chat
slim-agy auth status
slim-agy skills
slim-agy -p "Inspect the workspace and summarize the test plan"
slim-agy acp
slim-agy
```

- Use `--provider anthropic` for Anthropic Messages or `--provider openai` for Chat Completions. Set a model supported by your endpoint. CLI flags override environment variables (`AGY_PROVIDER`, `ANTHROPIC_*`, `OPENAI_*`, `DEEPSEEK_API_KEY`), then workspace and user profiles.
- `auth login` can read a key from the terminal with echo disabled, or from one line of standard input. Avoid placing keys in shell history. Profiles store plaintext in `.agy-clone/auth.json` under the workspace, or under the user home directory with `--global`. Windows restricts the DACL to the current account. Unix uses mode `0700` for the directory and `0600` for the atomically replaced file. Use `auth logout` with the corresponding scope to remove a profile.
- The REPL includes `/login`, `/config`, `/skills`, `/swarm`, `/agents`, `/usage` and `/changelog`. Skills are discovered in `.agents/skills`, `.agent/skills` and `~/.agents/skills`. The agent loads skill bodies on demand.
- Cascade supports JSONL history, checkpoints and forks. Tools include `update_steps`, `ask_question`, `run_workflow`, and Swarm with task splitting, history forks and model switching. JSON schemas, `--output-format stream-json`, hooks, HTTP MCP and ACP stdio are supported.

## Platform behavior / 平台差异

| Feature | macOS and Linux | Windows x64 release |
| --- | --- | --- |
| Shell | `bash -c`, then `sh -c` | `pwsh`, Windows PowerShell 5.1 with UTF-8, then `cmd.exe` |
| Command cleanup | A dedicated process group per command, terminated on cancellation, timeout or shell exit | Windows Job Object with kill-on-close (`0x2000`) |
| File search | System `rg` when available, otherwise Go | Verified embedded `rg.exe`, then system `rg` when the overlay is unavailable, with a Go fallback |
| Python workflows | System `python3`, then `python`. Install Python 3 to use this tool | Bundled Python 3.13.3, then system `python.exe` or `py.exe` when unavailable |

`--settings` with a `Python` path takes priority over `ANTIGRAVITY_PYTHON` and automatic interpreter selection. Only the Windows standalone package includes a PE overlay. It checks the embedded payloads and extracts them on demand under `%LOCALAPPDATA%\agy-clone`. Unix releases do not install Windows payloads. The cache helper uses `os.UserCacheDir()`.

File tools enforce workspace boundaries, block links and protected paths including `.agy-clone`, and keep `.git` read-only. Process cleanup is not an OS sandbox. Approved commands execute with the current user's privileges. Processes that leave a Unix process group are outside that group's cleanup scope.

## Build and verify / 构建与验证

Use Go 1.27 or newer, as declared in `go.mod`. Unix source builds and tests use the native shell. Install Python 3 for the workflow integration test.

```sh
CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o slim-agy ./cmd/agy-clone
go vet ./...
go test -count=1 ./...
```

For Windows, use PowerShell 7. The optional fetch script downloads the [ripgrep 16.0.0 Windows archive](https://github.com/BurntSushi/ripgrep/releases/tag/16.0.0) and [Python 3.13.3 embeddable distribution](https://www.python.org/ftp/python/3.13.3/). The packer verifies both payloads using pinned SHA-256 values. To work offline, skip the fetch step and pass `-Assets` with a directory containing `rg.exe` and `python-3.13.3-embed-amd64.zip`.

```powershell
.\scripts\fetch-assets.ps1
.\scripts\build-standalone.ps1 -Assets .build\assets
go vet ./...
go test -count=1 ./...
.\scripts\build-release.ps1
```

The local standalone executable is `bin/slim-agy.exe`. The release script builds all five targets with `CGO_ENABLED=0` and writes the named binaries and `SHA256SUMS.txt` to `bin/release`. macOS binaries still use system libraries provided by macOS. [CI](.github/workflows/ci-release.yml) runs native vet and offline tests on Ubuntu, macOS and Windows. A pushed `v*` tag publishes the release only after all three jobs pass. Live model tests require separate opt-in.

## License / 许可

This independent clean-room implementation tracks upstream `1.5.31`. It is not affiliated with, endorsed by, or sponsored by Google. Licensed under [MIT](LICENSE). See [third-party notices](THIRD_PARTY_NOTICES.md) for the Windows overlay.
