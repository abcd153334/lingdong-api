# 工作区审计与清理（默认 dry-run）
#
# 只处理 _workspace/ 下的临时/报告目录；不碰系统代码、docs、.dev。
# 用法：
#   powershell -NoProfile -File scripts/workspace-clean.ps1
#   powershell -NoProfile -File scripts/workspace-clean.ps1 -Apply
#   powershell -NoProfile -File scripts/workspace-clean.ps1 -TmpDays 3 -ReportDays 14
#
# 退出码：0 = 正常；1 = 不是仓库根或参数非法

[CmdletBinding()]
param(
  [switch]$Apply,
  [switch]$DryRun,
  [int]$TmpDays = 7,
  [int]$ReportDays = 30
)

$ErrorActionPreference = 'Stop'

# -DryRun 是显式写法；默认行为本来就是 dry-run。
if ($DryRun) { $Apply = $false }

$Root = Split-Path -Parent $PSScriptRoot
if (-not (Test-Path -LiteralPath (Join-Path $Root 'backend/main.go')) -or
    -not (Test-Path -LiteralPath (Join-Path $Root 'scripts/gates/run.sh'))) {
  Write-Host "不是仓库根：$Root" -ForegroundColor Red
  exit 1
}

$Workspace = Join-Path $Root '_workspace'
$Targets = @(
  @{ Name = 'tmp';            Path = Join-Path $Workspace 'tmp';            Days = $TmpDays },
  @{ Name = 'reports/gates';  Path = Join-Path $Workspace 'reports/gates';  Days = $ReportDays },
  @{ Name = 'reports/audits'; Path = Join-Path $Workspace 'reports/audits'; Days = $ReportDays }
)

$Forbidden = @(
  'outputs',
  'API文档',
  'prototype',
  'web/prototype',
  'web/test-results',
  'web/dist',
  'lingdong-api.zip',
  '.dev-logs',
  '.screenshots',
  '.workbuddy'
)

function Format-Size([long]$Bytes) {
  if ($Bytes -ge 1GB) { return ('{0:N2} GB' -f ($Bytes / 1GB)) }
  if ($Bytes -ge 1MB) { return ('{0:N2} MB' -f ($Bytes / 1MB)) }
  if ($Bytes -ge 1KB) { return ('{0:N2} KB' -f ($Bytes / 1KB)) }
  return "$Bytes B"
}

Write-Host "== 工作区审计 ==" -ForegroundColor Cyan
Write-Host "仓库根：$Root"
Write-Host "模式：$(if ($Apply) { 'APPLY（会删除）' } else { 'DryRun（只报告）' })"
Write-Host "TTL：tmp=$TmpDays 天，reports=$ReportDays 天"
Write-Host ''

$cutoffTmp = (Get-Date).AddDays(-$TmpDays)
$cutoffReport = (Get-Date).AddDays(-$ReportDays)
$totalFiles = 0
$totalBytes = [long]0

foreach ($t in $Targets) {
  $path = $t.Path
  $days = $t.Days
  $cutoff = if ($t.Name -eq 'tmp') { $cutoffTmp } else { $cutoffReport }
  Write-Host ("-- {0} ({1})" -f $t.Name, $path)
  if (-not (Test-Path -LiteralPath $path)) {
    Write-Host '   (目录不存在，跳过)'
    continue
  }
  $files = @(Get-ChildItem -LiteralPath $path -Recurse -File -Force -ErrorAction SilentlyContinue |
    Where-Object { $_.LastWriteTime -lt $cutoff })
  if ($files.Count -eq 0) {
    Write-Host '   (没有超过 TTL 的文件)'
    continue
  }
  $bytes = [long]0
  foreach ($f in $files) { $bytes += $f.Length }
  Write-Host ("   超过 TTL：{0} 个文件，{1}" -f $files.Count, (Format-Size $bytes))
  $totalFiles += $files.Count
  $totalBytes += $bytes
  if ($Apply) {
    foreach ($f in $files) {
      try {
        Remove-Item -LiteralPath $f.FullName -Force
      } catch {
        Write-Host ("   删除失败：{0}（{1}）" -f $f.FullName, $_.Exception.Message) -ForegroundColor Yellow
      }
    }
    Write-Host '   已执行删除'
  } else {
    $files | Select-Object -First 10 | ForEach-Object { Write-Host ("   {0}" -f $_.FullName) }
    if ($files.Count -gt 10) { Write-Host ("   ... 另有 {0} 个" -f ($files.Count - 10)) }
  }
}

Write-Host ''
Write-Host '== 根目录异常项（只报告，不自动删除） ==' -ForegroundColor Cyan
$found = 0
foreach ($rel in $Forbidden) {
  $p = Join-Path $Root $rel
  if (Test-Path -LiteralPath $p) {
    Write-Host ("  [异常] {0}" -f $rel) -ForegroundColor Yellow
    $found++
  }
}
if ($found -eq 0) { Write-Host '  (无)' }

Write-Host ''
Write-Host '== 汇总 ==' -ForegroundColor Cyan
Write-Host ("待清理：{0} 个文件，{1}" -f $totalFiles, (Format-Size $totalBytes))
Write-Host ("根目录异常项：{0}" -f $found)
if (-not $Apply) {
  Write-Host 'DryRun 完成；确认后再加 -Apply。'
}
exit 0
