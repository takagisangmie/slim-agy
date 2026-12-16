[CmdletBinding()]
param([string]$Assets = (Join-Path $PSScriptRoot '..\.build\assets'))
$ErrorActionPreference = 'Stop'
$dir = (New-Item -ItemType Directory -Force -Path $Assets).FullName
$rg = 'ripgrep-16.0.0-x86_64-pc-windows-msvc'
$archive = Join-Path $dir "$rg.zip"
$python = 'python-3.13.3-embed-amd64.zip'
Invoke-WebRequest -Uri "https://github.com/BurntSushi/ripgrep/releases/download/16.0.0/$rg.zip" -OutFile $archive
if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ne 'f418ae83e63046a94a7b5f3a44bf3a169f66e689164856ecee02547131c73931') {
    throw 'ripgrep archive checksum mismatch'
}
Expand-Archive -LiteralPath $archive -DestinationPath $dir -Force
Copy-Item -LiteralPath (Join-Path $dir "$rg\rg.exe") -Destination $dir -Force
Invoke-WebRequest -Uri "https://www.python.org/ftp/python/3.13.3/$python" -OutFile (Join-Path $dir $python)
# pack-overlay checks both payloads against the pinned sizes and digests.
