# Watchdog: keep joker-brain.exe running on http://127.0.0.1:8080
$ErrorActionPreference = "Continue"
$root = Split-Path -Parent $PSScriptRoot
$brainDir = Join-Path $root "brain"
$exe = Join-Path $brainDir "joker-brain.exe"
$logDir = Join-Path $root "data"
$logFile = Join-Path $logDir "watch-brain.log"
$addr = "127.0.0.1:8080"
$health = "http://$addr/api/health"
$intervalSec = 15

if (-not (Test-Path $logDir)) {
  New-Item -ItemType Directory -Path $logDir -Force | Out-Null
}

function Write-Log([string]$msg) {
  $line = "$(Get-Date -Format 'yyyy-MM-dd HH:mm:ss')  $msg"
  Add-Content -Path $logFile -Value $line -Encoding UTF8
  Write-Host $line
}

function Test-BrainUp {
  try {
    $r = Invoke-WebRequest -Uri $health -UseBasicParsing -TimeoutSec 3
    return ($r.StatusCode -eq 200)
  } catch {
    return $false
  }
}

function Start-Brain {
  if (-not (Test-Path $exe)) {
    Write-Log "Building joker-brain.exe..."
    Push-Location $brainDir
    try {
      & go build -o joker-brain.exe .
      if ($LASTEXITCODE -ne 0) {
        Write-Log "go build failed exit=$LASTEXITCODE"
        return
      }
    } finally {
      Pop-Location
    }
  }
  Write-Log "Starting joker-brain.exe -addr $addr"
  Start-Process -FilePath $exe -ArgumentList @("-addr", $addr, "-project", $root) -WorkingDirectory $brainDir -WindowStyle Minimized
}

Write-Log "watch-brain started (interval=${intervalSec}s)"
while ($true) {
  if (-not (Test-BrainUp)) {
    $running = Get-Process -Name "joker-brain" -ErrorAction SilentlyContinue
    if ($running) {
      Write-Log "process alive but health failed — restarting"
      $running | Stop-Process -Force -ErrorAction SilentlyContinue
      Start-Sleep -Seconds 2
    } else {
      Write-Log "brain down — starting"
    }
    Start-Brain
    Start-Sleep -Seconds 5
  }
  Start-Sleep -Seconds $intervalSec
}
