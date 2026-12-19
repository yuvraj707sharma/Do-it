<#
.SYNOPSIS
Build the single DUIT Core binary for Linux amd64 (VPS / cloud servers).

.DESCRIPTION
Produces dist/duit-core-amd64 from the Go relay with CGO disabled for static Linux deployment.
#>

param(
    [string]$DistDir = "$PSScriptRoot\..\dist"
)

$ErrorActionPreference = "Stop"
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$OutputDir = [System.IO.Path]::GetFullPath($DistDir)
New-Item -ItemType Directory -Path $OutputDir -Force | Out-Null
$OutputFile = Join-Path $OutputDir "duit-core-amd64"

$Previous = @{
    GOOS = $env:GOOS
    GOARCH = $env:GOARCH
    GOARM = $env:GOARM
    CGO_ENABLED = $env:CGO_ENABLED
}

try {
    $env:GOOS = "linux"
    $env:GOARCH = "amd64"
    $env:GOARM = ""
    $env:CGO_ENABLED = "0"

    Push-Location (Join-Path $RepoRoot "relay")
    try {
        Write-Host "Building DUIT Core for linux/amd64..."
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
Write-Host "Deploy dist/duit-core-amd64 as duit-core on your amd64 VPS."
