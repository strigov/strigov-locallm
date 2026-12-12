# Shared path normalization and validation helpers for install.ps1 and new-config.ps1.
function Test-AbsPath([string]$p) { $p -match '^[A-Za-z]:\\' }
function Clean-Path([string]$p) { $p.Trim().Trim('"').Trim("'").Trim().TrimEnd('\') -replace '^([A-Za-z]:)$', '$1\' }
function Resolve-LlamaExe([string]$p) { if ($p -match '\.exe$') { $p } else { Join-Path $p 'llama-server.exe' } }

function Resolve-RequiredPaths([string]$LlamaExe, [string]$ModelsDir) {
  $exe = if ($LlamaExe) { Clean-Path $LlamaExe } else { 'C:\llama\llama-server.exe' }
  $mdir = if ($ModelsDir) { Clean-Path $ModelsDir } else { 'C:\models' }
  if (-not (Test-AbsPath $exe)) { throw "The path to llama-server.exe must be absolute: $exe" }
  if (-not (Test-AbsPath $mdir)) { throw "The models folder path must be absolute: $mdir" }
  return @($exe, $mdir)
}
