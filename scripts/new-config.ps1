# scripts/new-config.ps1 — запись недостающих locallm.yaml и models.yaml для установщика (ПР9).
# Существующие файлы не изменяются никогда; публикация новых файлов выполняется без перезаписи существующих.
param(
  [Parameter(Mandatory)][string]$ConfigDir,
  [string]$LlamaExe,
  [string]$ModelsDir
)
$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'paths.ps1')

$root = Split-Path -Parent $PSScriptRoot
$cfg = Join-Path $ConfigDir 'locallm.yaml'
$models = Join-Path $ConfigDir 'models.yaml'

function Quote([string]$s) { "'" + $s.Replace("'", "''") + "'" }
function QuotePath([string]$s) { Quote ($s.Replace('%', '%%')) }

function Get-ModelsVersion([string]$path) {
  if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    $env:Path = "$env:LOCALAPPDATA\Programs\go\bin;C:\Program Files\Go\bin;$env:Path"
  }
  $prevEAP = $ErrorActionPreference
  $ErrorActionPreference = 'Continue'
  try {
    $out = & go -C $root run ./scripts/modelsversion $path 2>&1
    $code = $LASTEXITCODE
  } finally {
    $ErrorActionPreference = $prevEAP
  }
  $text = ($out | ForEach-Object { $_.ToString() }) -join "`n"
  if ($code -ne 0) {
    throw "Cannot determine version of ${path}: $text"
  }
  $v = 0
  if (-not [int]::TryParse($text.Trim(), [ref]$v) -or ($v -ne 1 -and $v -ne 2)) {
    throw "Unexpected version output for ${path}: $text"
  }
  return $v
}

function Render-LocallmBase {
  $text = Get-Content -Raw -Encoding UTF8 (Join-Path $root 'locallm.example.yaml')
  $text = $text -replace "(?m)^(  default_model: )qwen-coder", "`$1''"
  $text = $text -replace "(?m)^# locallm\.example\.yaml.*\r?\n# Скопируйте.*\r?\n", "# locallm.yaml — общие настройки хоста; создан scripts\install.ps1.`n"
  return $text
}

function Write-NewFileUtf8NoBom([string]$path, [string]$content) {
  $dir = Split-Path -Parent $path
  $tmp = Join-Path $dir ('.tmp.' + [Guid]::NewGuid().ToString('N') + '.tmp')
  try {
    [IO.File]::WriteAllText($tmp, $content, [Text.UTF8Encoding]::new($false))
    [IO.File]::Move($tmp, $path)
  } finally {
    if (Test-Path -LiteralPath $tmp) {
      Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
    }
  }
}

$hasCfg = Test-Path -LiteralPath $cfg
$hasModels = Test-Path -LiteralPath $models
$hasPathParams = [bool]($LlamaExe -or $ModelsDir)

New-Item -ItemType Directory -Force $ConfigDir | Out-Null

if ($hasCfg -and $hasModels) {
  "Config already exists, leaving it as is: $cfg"
  if ($hasPathParams) {
    Write-Warning "Config already exists, path parameters are ignored. Edit $models"
  }
  return
}

if ($hasCfg -and -not $hasModels) {
  # (б) Обновление прежней установки: locallm.yaml не трогаем, пишем models.yaml версии 1 с models: {},
  # чтобы сохранился неявный рантайм из llama.server_exe и models_dirs существующего locallm.yaml.
  "Config already exists, leaving it as is: $cfg"
  if ($hasPathParams) {
    Write-Warning "Config already exists, path parameters are ignored. Edit server_exe and models_dirs in $cfg"
  }
  $v1 = "# models.yaml — модели locallm-host. Добавляйте их в панели: «Добавить модель».`nversion: 1`nmodels: {}`n"
  Write-NewFileUtf8NoBom $models $v1
  "Model list (empty for now): $models"
  return
}

# Далее: locallm.yaml отсутствует.
if ($hasModels) {
  $ver = Get-ModelsVersion $models
  $text = Render-LocallmBase
  if ($ver -eq 2) {
    if ($hasPathParams) {
      Write-Warning "models.yaml is version 2, path parameters are ignored. Edit runtimes in $models"
    }
  } else {
    $LlamaExe, $ModelsDir = Resolve-RequiredPaths $LlamaExe $ModelsDir
    if (-not (Test-Path -LiteralPath $LlamaExe)) { Write-Warning "$LlamaExe not found — fix server_exe in $cfg" }
    if (-not (Test-Path -LiteralPath $ModelsDir)) { Write-Warning "Folder $ModelsDir not found — fix models_dirs in $cfg" }
    $qExe = (QuotePath $LlamaExe).Replace('$', '$$')
    $qDir = (QuotePath $ModelsDir).Replace('$', '$$')
    $text = $text -replace "(?m)^llama:\r?\n", "llama:`n  server_exe: $qExe`n"
    if (-not $text.EndsWith("`n")) { $text += "`n" }
    $text += "models_dirs: [$qDir]`n"
  }
  Write-NewFileUtf8NoBom $cfg $text
  "Config: $cfg"
  return
}

# (а) Новая установка: нет ни locallm.yaml, ни models.yaml.
# Сначала публикуем models.yaml версии 2, затем locallm.yaml: при прерывании между записями повторный запуск
# попадёт в ветку (в) с готовым models.yaml версии 2 и не потеряет выбранные пути.
$LlamaExe, $ModelsDir = Resolve-RequiredPaths $LlamaExe $ModelsDir
if (-not (Test-Path -LiteralPath $LlamaExe)) { Write-Warning "$LlamaExe not found — fix the runtime in the panel or in $models" }
if (-not (Test-Path -LiteralPath $ModelsDir)) { Write-Warning "Folder $ModelsDir not found — fix the runtime in the panel or in $models" }

$rtDir = Split-Path -Parent $LlamaExe
$rtExe = Split-Path -Leaf $LlamaExe
$v2 = "# models.yaml — рантаймы и модели locallm-host. Файл перезаписывает веб-панель, комментарии при этом не сохраняются.`n" +
  "# После ручной правки: панель → «Применить файл» или перезапуск хоста.`n" +
  "version: 2`n" +
  "runtimes:`n" +
  "  llama:`n" +
  "    kind: llama`n" +
  "    dir: $(QuotePath $rtDir)`n"
if ($rtExe -cne 'llama-server.exe') {
  $v2 += "    exe: $(Quote $rtExe)`n"
}
$v2 += "    models_dirs: [$(QuotePath $ModelsDir)]`n" +
  "models: {}`n"
Write-NewFileUtf8NoBom $models $v2
"Model list (version 2, empty for now): $models"

Write-NewFileUtf8NoBom $cfg (Render-LocallmBase)
"Config: $cfg"
