$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$brainDir = Join-Path $root "brain"
Set-Location $brainDir
$exe = Join-Path $brainDir "joker-brain.exe"
if (-not (Test-Path $exe)) {
  Write-Host "Building joker-brain.exe..."
  go build -o joker-brain.exe .
}
Write-Host "Starting Joker Brain at http://127.0.0.1:8080"
& $exe -addr 127.0.0.1:8080 -project $root
