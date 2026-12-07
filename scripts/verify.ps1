# 全量质量门禁（Windows 本地入口）
#
# 唯一命令清单在 scripts/gates/run.sh；本脚本只负责：
#   1) 定位 Git Bash
#   2) 设置测试 DSN
#   3) 调用 run.sh 全量
#   4) 条件执行跨仓生成物校验
#   5) 串行执行 Playwright 全量
#
# 用法：
#   powershell -File scripts/verify.ps1
#   powershell -File scripts/verify.ps1 -SkipPlaywright
#
# 报告落在 _workspace/reports/gates/（已被 .gitignore 忽略）。
# 退出码：0 = 全部通过；1 = 存在失败（报告已归档）

[CmdletBinding()]
param(
  [switch]$SkipPlaywright,
  # 兼容旧命令行保留：产物比对门禁已下线，此项不再生效。
  [switch]$SkipArtifacts
)

$ErrorActionPreference = 'Continue'
$Root = Split-Path -Parent $PSScriptRoot
$Workspace = Split-Path -Parent $Root
$ReportDir = Join-Path $Root '_workspace/reports/gates'

if (-not (Test-Path $ReportDir)) { New-Item -ItemType Directory -Path $ReportDir -Force | Out-Null }

$Stamp = Get-Date -Format 'yyyyMMdd-HHmmss'
$ReportPath = Join-Path $ReportDir "verify-$Stamp.md"
$Commit = (& git -C $Root rev-parse --short HEAD 2>$null)
if (-not $Commit) { $Commit = 'unknown' }

$Results = New-Object System.Collections.ArrayList

function Invoke-Gate {
  param(
    [string]$Name,
    [string]$WorkDir,
    [string[]]$Command
  )
  Write-Host ""
  Write-Host "==> $Name" -ForegroundColor Cyan
  $sw = [System.Diagnostics.Stopwatch]::StartNew()
  Push-Location $WorkDir
  try {
    $rest = @()
    if ($Command.Count -gt 1) { $rest = @($Command[1..($Command.Count - 1)]) }
    $output = & $Command[0] @rest 2>&1 | Out-String
    $code = $LASTEXITCODE
    if ($null -eq $code) { $code = 0 }
  } catch {
    $output = ($_ | Out-String)
    $code = 1
  } finally {
    Pop-Location
  }
  $sw.Stop()
  $status = if ($code -eq 0) { 'PASS' } else { 'FAIL' }
  if ($code -eq 0) { Write-Host "    PASS ($([int]$sw.Elapsed.TotalSeconds)s)" -ForegroundColor Green }
  else { Write-Host "    FAIL ($([int]$sw.Elapsed.TotalSeconds)s)" -ForegroundColor Red }
  [void]$Results.Add([pscustomobject]@{
    Name    = $Name
    Status  = $status
    Seconds = [int]$sw.Elapsed.TotalSeconds
    Output  = $output
  })
  return ($code -eq 0)
}

function Add-Skipped {
  param([string]$Name, [string]$Reason)
  Write-Host ""
  Write-Host "==> $Name (SKIPPED: $Reason)" -ForegroundColor Yellow
  [void]$Results.Add([pscustomobject]@{
    Name = $Name; Status = 'SKIPPED'; Seconds = 0; Output = $Reason
  })
}

# ---- Git Bash ----
# 不用 Get-Command bash：Windows 上它可能命中 WSL relay，而不是 Git Bash。
$candidates = @(
  $env:GIT_BASH,
  'C:\Program Files\Git\bin\bash.exe',
  'C:\Program Files\Git\usr\bin\bash.exe'
) | Where-Object { $_ -and (Test-Path -LiteralPath $_) }
$bash = $candidates | Select-Object -First 1

$allPass = $true

if (-not $bash) {
  Write-Host "未找到 Git Bash：不能跳过正式门禁" -ForegroundColor Red
  [void]$Results.Add([pscustomobject]@{
    Name = 'scripts/gates/run.sh'; Status = 'FAIL'; Seconds = 0
    Output = '未找到 Git Bash（设置 GIT_BASH 或安装 Git for Windows）'
  })
  $allPass = $false
} else {
  # 把 G:\... 转成 /g/... 供 Git Bash 使用。
  $drive = $Root.Substring(0, 1).ToLower()
  $restPath = $Root.Substring(2).Replace('\', '/')
  $posixRoot = "/$drive$restPath"

  if (-not $env:LD_TEST_DSN) {
    $env:LD_TEST_DSN = 'postgres://postgres:postgres@127.0.0.1:25432/ldtest_ci?sslmode=disable'
  }
  $env:LD_REQUIRE_TEST_DSN = '1'

  $allPass = (Invoke-Gate -Name 'scripts/gates/run.sh' -WorkDir $Root -Command @(
    $bash, '-lc', "cd '$posixRoot' && bash scripts/gates/run.sh"
  )) -and $allPass
}

# ---- 跨仓生成物（仅在包含外层生成器的工作区执行）----
$genContract = Join-Path $Workspace 'scripts/gen-model-contract-types.mjs'
$genField = Join-Path $Workspace 'scripts/gen-model-field-catalog.mjs'
if ((Test-Path -LiteralPath $genContract) -and (Test-Path -LiteralPath $genField)) {
  $allPass = (Invoke-Gate -Name 'generated: model contract types' -WorkDir $Workspace -Command @(
    'node', 'scripts/gen-model-contract-types.mjs', '--check'
  )) -and $allPass
  $allPass = (Invoke-Gate -Name 'generated: model field catalog' -WorkDir $Workspace -Command @(
    'node', 'scripts/gen-model-field-catalog.mjs', '--check'
  )) -and $allPass
} else {
  Add-Skipped 'generated: cross-repo artifacts' '外层生成器不存在（独立 clone 无法重生成）'
}

# ---- Playwright ----
if ($SkipPlaywright) {
  Add-Skipped 'pnpm exec playwright test' '本机调试跳过；正式门禁不得跳过'
} elseif ($bash) {
  $allPass = (Invoke-Gate -Name 'pnpm exec playwright test' -WorkDir (Join-Path $Root 'web') -Command @(
    'pnpm', 'exec', 'playwright', 'test'
  )) -and $allPass
} else {
  Add-Skipped 'pnpm exec playwright test' 'Git Bash 不可用，已跳过'
}

# ---- 归档报告 ----
$lines = New-Object System.Collections.ArrayList
[void]$lines.Add("# 质量门禁报告 $Stamp")
[void]$lines.Add("")
[void]$lines.Add("- 提交：$Commit")
[void]$lines.Add("- 总结果：$(if ($allPass) { 'PASS' } else { 'FAIL' })")
[void]$lines.Add("- 执行方式：串行（vitest 与 playwright 不并发）")
[void]$lines.Add("")
[void]$lines.Add('| 步骤 | 结果 | 耗时(s) |')
[void]$lines.Add('|---|---|---|')
foreach ($r in $Results) { [void]$lines.Add("| $($r.Name) | $($r.Status) | $($r.Seconds) |") }
[void]$lines.Add("")
[void]$lines.Add('## 各步骤输出（末尾 40 行）')
foreach ($r in $Results) {
  [void]$lines.Add("")
  [void]$lines.Add("### $($r.Name) — $($r.Status)")
  [void]$lines.Add('```')
  $tail = ($r.Output -split "`r?`n")
  if ($tail.Count -gt 40) { $tail = $tail[($tail.Count - 40)..($tail.Count - 1)] }
  [void]$lines.Add(($tail -join "`n"))
  [void]$lines.Add('```')
}
[System.IO.File]::WriteAllText($ReportPath, ($lines -join "`n"), (New-Object System.Text.UTF8Encoding($true)))

Write-Host ""
Write-Host "报告已归档：$ReportPath" -ForegroundColor Cyan
if ($allPass) {
  Write-Host '门禁通过。' -ForegroundColor Green
  exit 0
}
Write-Host '门禁失败（已阻断）。' -ForegroundColor Red
exit 1
