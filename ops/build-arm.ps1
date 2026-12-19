<#
.SYNOPSIS
Build the single DUIT Core binary for Debian armhf / Termux PRoot.

.DESCRIPTION
Produces dist/duit-core from the Go relay. DUIT is currently a single-process
application; the old Rust brain + Go relay deployment is no longer supported.
#>

param(
    [string]$DistDir = "$PSScriptRoot\..\dist"
)

$ErrorActionPreference = "Stop"
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$OutputDir = [System.IO.Path]::GetFullPath($DistDir)
New-Item -ItemType Directory -Path $OutputDir -Force | Out-Null
$OutputFile = Join-Path $OutputDir "duit-core"

$Previous = @{
    GOOS = $env:GOOS
    GOARCH = $env:GOARCH
    GOARM = $env:GOARM
    CGO_ENABLED = $env:CGO_ENABLED
}

try {
    $env:GOOS = "linux"
    $env:GOARCH = "arm"
    $env:GOARM = "7"
    $env:CGO_ENABLED = "0"

    Push-Location (Join-Path $RepoRoot "relay")
    try {
        Write-Host "Building DUIT Core for linux/armv7..."
        go build -trimpath -ldflags="-s -w" -o $OutputFile ./cmd/relay
        if ($LASTEXITCODE -ne 0) { throw "Go cross-compilation failed with exit code $LASTEXITCODE" }
    }
    finally {
        Pop-Location
    }
}
finally {
    foreach ($Name in $Previous.Keys) {
        [Environment]::SetEnvironmentVariable($Name, $Previous[$Name], "Process")
    }
}

Get-Item -LiteralPath $OutputFile | Select-Object FullName, Length, LastWriteTime | Format-List
Write-Host "Deploy dist/duit-core as duit-core on the device."
