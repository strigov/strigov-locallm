# scripts/install.ps1 — установка и обновление locallm-host для текущего пользователя.
# Собирает хост (scripts\build.ps1), кладёт exe в %LOCALAPPDATA%\Programs\locallm, при первой установке
# создаёт конфиг (пустой список моделей), ярлык в «Пуске» и запускает хост с панелью.
# При первой установке спрашивает абсолютные пути к папке llama.cpp и к папке с моделями (если они
# не переданы параметрами). Существующий конфиг не трогает: повторный запуск — это обновление.
param(
  [string]$LlamaDir,  # папка llama.cpp с llama-server.exe (CUDA); можно сразу путь к exe
  [string]$LlamaExe,  # путь к llama-server.exe — прежний параметр, работает как раньше
  [string]$ModelsDir, # папка с файлами .gguf
  [switch]$NoStart    # не запускать хост после установки
)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$appDir = Join-Path $env:LOCALAPPDATA 'Programs\locallm'
$exe = Join-Path $appDir 'locallm-host.exe'
$cfgDir = Join-Path $env:LOCALAPPDATA 'locallm'
$cfg = Join-Path $cfgDir 'locallm.yaml'
$models = Join-Path $cfgDir 'models.yaml'
$lnk = Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\locallm.lnk'

. (Join-Path $PSScriptRoot 'paths.ps1')

# Спросить абсолютный путь. Пустой ответ — значение по умолчанию. $check возвращает текст проблемы или $null.
function Ask-Path([string]$question, [string]$default, [scriptblock]$check) {
  while ($true) {
    $a = Read-Host "$question`n  [Enter = $default]"
    $p = if ([string]::IsNullOrWhiteSpace($a)) { $default } else { Clean-Path $a }
    if (-not (Test-AbsPath $p)) { Write-Warning "An absolute path is required, e.g. D:\AI\llama"; continue }
    $problem = & $check $p
    if (-not $problem) { return $p }
    Write-Warning $problem
    if ((Read-Host '  Keep this path anyway? (y = yes, Enter = type again)') -match '^[yY]') { return $p }
  }
}

$newConfigScript = Join-Path $PSScriptRoot 'new-config.ps1'

# 0. Пути к llama.cpp и моделям спрашиваются только при новой установке (нет обоих файлов).
$freshInstall = (-not (Test-Path -LiteralPath $cfg)) -and (-not (Test-Path -LiteralPath $models))
if ($LlamaDir) { $LlamaExe = Resolve-LlamaExe (Clean-Path $LlamaDir) }
if ($freshInstall) {
  $ask = [Environment]::UserInteractive -and -not [Console]::IsInputRedirected
  if ($ask -and -not $LlamaExe) {
    $dir = Ask-Path 'Absolute path to the llama.cpp folder (the one with llama-server.exe):' 'C:\llama' {
      param($p) $e = Resolve-LlamaExe $p; if (-not (Test-Path -LiteralPath $e -PathType Leaf)) { "Not found: $e" } }
    $LlamaExe = Resolve-LlamaExe $dir
  }
  if ($ask -and -not $ModelsDir) {
    $ModelsDir = Ask-Path 'Absolute path to the models folder (.gguf files):' 'C:\models' {
      param($p) if (-not (Test-Path -LiteralPath $p -PathType Container)) { "Folder not found: $p" } }
  }
  if ($LlamaExe -or $ModelsDir) {
    $null = Resolve-RequiredPaths $LlamaExe $ModelsDir
  }
}

# 1. Сборка. Ошибка — до того, как что-то изменилось на ПК.
& (Join-Path $PSScriptRoot 'build.ps1') | Out-Null
$built = Join-Path $root 'bin\locallm-host.exe'

# 2. Остановить работающий хост: exe занят, пока он запущен. llama-server завершит Job Object.
$running = Get-Process locallm-host -ErrorAction SilentlyContinue
if ($running) {
  'Stopping the running host…'
  $running | Stop-Process -Force
  $running | Wait-Process -Timeout 15 -ErrorAction SilentlyContinue
}

# 3. Программа.
New-Item -ItemType Directory -Force $appDir | Out-Null
Copy-Item $built $exe -Force
"Program: $exe"

# 4. Конфиг и models.yaml — только отсутствующие файлы (scripts\new-config.ps1).
$ncArgs = @{ ConfigDir = $cfgDir }
if ($LlamaExe) { $ncArgs.LlamaExe = $LlamaExe }
if ($ModelsDir) { $ncArgs.ModelsDir = $ModelsDir }
& $newConfigScript @ncArgs

# 5. Ярлык в «Пуске».
$sh = New-Object -ComObject WScript.Shell
$l = $sh.CreateShortcut($lnk)
$l.TargetPath = $exe
$l.WorkingDirectory = $appDir
$l.Description = 'locallm-host: local llama.cpp models'
$l.Save()
"Shortcut: Start → locallm"

# 6. Запуск. Второй запуск того же хоста открывает панель (так устроен exe).
if (-not $NoStart) {
  Start-Process $exe
  $up = $false
  for ($i = 0; $i -lt 30 -and -not $up; $i++) {
    Start-Sleep -Milliseconds 500
    try { $up = (Invoke-RestMethod http://127.0.0.1:8080/health -TimeoutSec 2).status -eq 'ok' } catch { }
  }
  if ($up) {
    Start-Process $exe
    'Host is running: icon next to the clock, the panel opens in the browser.'
  } else {
    Write-Warning "Host did not respond within 15 s. Log: $cfgDir\logs\host.log"
  }
}
