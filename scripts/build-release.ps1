[CmdletBinding()]
param(
    [string]$Assets = (Join-Path $PSScriptRoot '..\.build\assets'),
    [string]$OutputDir = (Join-Path $PSScriptRoot '..\bin\release')
)

$ErrorActionPreference = 'Stop'
$originalOS, $originalArch, $originalCGO = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
$assetsPath = (Resolve-Path -LiteralPath $Assets).Path
$dest = (New-Item -ItemType Directory -Force -Path $OutputDir).FullName
Push-Location (Join-Path $PSScriptRoot '..')
try {
    $env:CGO_ENABLED = '0'
    $checksums = foreach ($target in 'linux-amd64','linux-arm64','darwin-amd64','darwin-arm64','windows-amd64') {
        $env:GOOS, $env:GOARCH = $target.Split('-')
        $name = "slim-agy-$target"
        if ($env:GOOS -eq 'windows') {
            $name += '.exe'
            .\scripts\build-standalone.ps1 -Assets $assetsPath | Out-Host
            Copy-Item -LiteralPath bin\slim-agy.exe -Destination (Join-Path $dest $name) -Force
        } else {
            go build -buildvcs=false -trimpath -ldflags="-s -w" -o (Join-Path $dest $name) ./cmd/agy-clone
            if ($LASTEXITCODE -ne 0) { throw "Build failed for $target" }
        }
        $hash = (Get-FileHash -LiteralPath (Join-Path $dest $name) -Algorithm SHA256).Hash
        "$($hash.ToLowerInvariant())  $name"
    }
    [IO.File]::WriteAllText((Join-Path $dest SHA256SUMS.txt), ($checksums -join [char]10) + [char]10, [Text.Encoding]::ASCII)
    $checksums
} finally {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $originalOS, $originalArch, $originalCGO
    Pop-Location
}
