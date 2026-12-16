[CmdletBinding()]
param([string]$Assets = $env:AGY_ASSETS_DIR)
$ErrorActionPreference = 'Stop'
$previousCGO = $env:CGO_ENABLED
Push-Location (Join-Path $PSScriptRoot '..')
try {
    if (!$Assets) { $Assets = Join-Path $PSScriptRoot '..\..\.assets' }
    $env:CGO_ENABLED = '0'
    New-Item -ItemType Directory -Force -Path bin | Out-Null
    $base = Join-Path (Resolve-Path bin) ("agy-base-" + [guid]::NewGuid().ToString('N') + '.exe')
    go build -buildvcs=false -trimpath -ldflags="-s -w" -o $base ./cmd/agy-clone
    if ($LASTEXITCODE -ne 0) { throw 'Go build failed' }
    go run -buildvcs=false ./cmd/pack-overlay -in $base -assets $Assets -out bin/slim-agy.exe
    if ($LASTEXITCODE -ne 0) { throw 'Overlay packaging failed' }
    Write-Output ("bin/slim-agy.exe SHA-256 " + (Get-FileHash -LiteralPath bin/slim-agy.exe -Algorithm SHA256).Hash)
} finally {
    if ($base -and (Test-Path -LiteralPath $base)) { Remove-Item -LiteralPath $base }
    $env:CGO_ENABLED = $previousCGO
    Pop-Location
}
