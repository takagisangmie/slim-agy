# Third-Party Notices

The Go source code uses only the Go standard library (zero third-party Go modules).

When packaged into a standalone Windows x64 executable (`slim-agy.exe`) via the SHA-256-verified PE Overlay (`AGYOVL01`), the release binary bundles:

1. **ripgrep (`rg.exe`)**
   - License: Dual-licensed under MIT License and The Unlicense
   - Upstream: https://github.com/BurntSushi/ripgrep
   - Pinned SHA-256: `a140ac0ec5346e6aa59e13bdb09f001237632bafcede54c13b885e08efcecf64`

2. **Python 3.13.3 Windows Embeddable Package (`python-3.13.3-embed-amd64.zip`)**
   - License: Python Software Foundation License Version 2 (PSF-2.0)
   - Upstream: https://www.python.org/downloads/release/python-3133/
   - Pinned SHA-256: `59ff76e16e6597de47474fb22be69e7191a89116910d728ab735079b078e52db`
