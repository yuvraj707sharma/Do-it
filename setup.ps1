$ErrorActionPreference = "Stop"

Write-Host ""
Write-Host "  ==========================================" -ForegroundColor DarkYellow
Write-Host "   Do-it (DUIT) - One-Command Local Setup" -ForegroundColor Yellow
Write-Host "  ==========================================" -ForegroundColor DarkYellow
Write-Host ""

$RootDir = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $RootDir

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    Write-Host "[!] Go is not installed or not in PATH." -ForegroundColor Red
    Write-Host "    Install Go 1.24+ from https://go.dev/dl/ and re-run .\setup.ps1"
    exit 1
}

$EnvFile = Join-Path $RootDir ".env"
$ExampleFile = Join-Path $RootDir ".env.example"

if (-not (Test-Path $EnvFile)) {
    Copy-Item $ExampleFile $EnvFile
    Write-Host "[+] Created .env from .env.example" -ForegroundColor Green
}

$envLines = Get-Content $EnvFile
$hasMetaKey = $false
foreach ($line in $envLines) {
    if ($line -match '^META_MODEL_API_KEY=(.+)$' -and $Matches[1].Trim() -ne "") {
        $hasMetaKey = $true
        break
    }
}

if (-not $hasMetaKey) {
    Write-Host ""
    $apiKey = Read-Host "Paste your META_MODEL_API_KEY (or press Enter to skip for now and test /setup UI)"
    if (-not [string]::IsNullOrWhiteSpace($apiKey)) {
        $updated = $envLines | ForEach-Object {
            if ($_ -match '^META_MODEL_API_KEY=') { "META_MODEL_API_KEY=$($apiKey.Trim())" } else { $_ }
        }
        Set-Content -Path $EnvFile -Value $updated -Encoding UTF8
        Write-Host "[+] Saved META_MODEL_API_KEY to .env" -ForegroundColor Green
    }
}

Write-Host ""
Write-Host "[+] Building Do-it Relay (relay\duit-core.exe)..." -ForegroundColor Cyan
Push-Location (Join-Path $RootDir "relay")
try {
    go build -o .\duit-core.exe .\cmd\relay
    if ($LASTEXITCODE -ne 0) {
        throw "go build failed with exit code $LASTEXITCODE"
    }
} finally {
    Pop-Location
}

Write-Host "[+] Build done!" -ForegroundColor Green
Write-Host ""
Write-Host "Starting Do-it..." -ForegroundColor Yellow
Write-Host "Opening setup & pairing wizard at http://127.0.0.1:5122/setup" -ForegroundColor Cyan
Write-Host "(Press Ctrl+C to stop the server)" -ForegroundColor DarkGray
Write-Host ""

Start-Job -ScriptBlock {
    Start-Sleep -Seconds 2
    Start-Process "http://127.0.0.1:5122/setup"
} | Out-Null

& (Join-Path $RootDir "relay\duit-core.exe")
