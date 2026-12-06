# Kill stuck/elevated joker-brain and start the rebuilt binary.
$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$brainDir = Join-Path $root "brain"
$exe = Join-Path $brainDir "joker-brain.exe"

Get-Process -Name "joker-brain" -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Seconds 1
# leftover renamed image from in-place rebuild
Get-Process | Where-Object { $_.Path -like "*joker-brain*" } | Stop-Process -Force -ErrorAction SilentlyContinue
Start-Sleep -Seconds 1

if (-not (Test-Path $exe)) {
  Set-Location $brainDir
  go build -o joker-brain.exe .
}

Write-Host "Starting $exe"
Start-Process -FilePath $exe -ArgumentList "-addr","127.0.0.1:8080","-project",$root -WorkingDirectory $brainDir
Start-Sleep -Seconds 2
try {
  $h = Invoke-RestMethod -Uri "http://127.0.0.1:8080/api/health" -TimeoutSec 5
  Write-Host ("ea_online={0} market_age={1:N1}s busy={2}" -f $h.ea_online, $h.market_age_sec, $h.activity.busy)
} catch {
  Write-Host "health check failed: $_"
}
