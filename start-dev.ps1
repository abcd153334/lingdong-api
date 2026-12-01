<#
.SYNOPSIS
  一键启动灵动 API 本地开发环境（PostgreSQL + Redis + Go 后端 + Vite 前端）。

.DESCRIPTION
  - 端口被占用时先终止监听进程，再启动（默认 18081 / 5178；依赖 55432 / 56379 由 Docker 管理）。
  - 自动读取 deploy/.env；缺失时生成 dev 配置。
  - 日志写到 .dev-logs/，PID 记在 .dev-logs/pids.json。
  - 只影响本项目：容器名 ldapi-local-*，不碰机器上其它 lingdong 栈。

.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\start-dev.ps1
  powershell -ExecutionPolicy Bypass -File .\start-dev.ps1 -Stop
#>
[CmdletBinding()]
param(
  [int]$BackendPort = 18081,
  [int]$WebPort = 5178,
  [switch]$NoBrowser,
  [switch]$Stop
)

$ErrorActionPreference = 'Stop'
# Invoke-WebRequest 的进度条在非交互终端会刷屏，且会拖慢轮询
$ProgressPreference = 'SilentlyContinue'
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $root

# PowerShell 5.1 在进程环境里同时存在 HTTPS_PROXY / https_proxy 时，
# Start-Process 复制环境会抛「字典中的关键字重复」。本地开发不需要出网代理，
# 统一清掉（大小写两种写法都会删）。
foreach ($name in @('http_proxy', 'https_proxy', 'no_proxy', 'all_proxy')) {
  [Environment]::SetEnvironmentVariable($name, $null, 'Process')
}

$logDir = Join-Path $root '.dev-logs'
$pidFile = Join-Path $logDir 'pids.json'
New-Item -ItemType Directory -Force -Path $logDir | Out-Null

function Write-Step([string]$Message) { Write-Host "[ldapi] $Message" -ForegroundColor Cyan }
function Write-Warn2([string]$Message) { Write-Host "[ldapi] $Message" -ForegroundColor Yellow }

function Stop-Port([int]$Port) {
  $conns = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue
  if (-not $conns) { return }
  foreach ($conn in $conns) {
    $procId = $conn.OwningProcess
    if (-not $procId -or $procId -eq 0) { continue }
    $proc = Get-Process -Id $procId -ErrorAction SilentlyContinue
    if (-not $proc) { continue }
    Write-Warn2 "端口 $Port 被 $($proc.ProcessName) (PID $procId) 占用，终止后重启"
    try { Stop-Process -Id $procId -Force -ErrorAction Stop } catch { Write-Warn2 "终止 PID $procId 失败：$($_.Exception.Message)" }
  }
  for ($i = 0; $i -lt 20; $i++) {
    if (-not (Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue)) { return }
    Start-Sleep -Milliseconds 250
  }
}

function Stop-Dev {
  if (Test-Path $pidFile) {
    $saved = Get-Content $pidFile -Raw | ConvertFrom-Json
    foreach ($p in @($saved.backendPid, $saved.webPid)) {
      if ($p) { Stop-Process -Id $p -Force -ErrorAction SilentlyContinue }
    }
    Remove-Item $pidFile -Force -ErrorAction SilentlyContinue
  }
  Stop-Port $BackendPort
  Stop-Port $WebPort
  Write-Step '已停止本项目的后端与前端（依赖容器保留，可用 docker compose stop 关闭）'
}

if ($Stop) { Stop-Dev; exit 0 }

# ---------- 1. 配置 ----------
$envFile = Join-Path $root 'deploy\.env'
if (-not (Test-Path $envFile)) {
  Write-Step 'deploy/.env 不存在，生成 dev 配置'
  function New-Hex([int]$Bytes) {
    $buf = New-Object byte[] $Bytes
    [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($buf)
    ($buf | ForEach-Object { $_.ToString('x2') }) -join ''
  }
  @(
    'APP_ENV=dev'
    "POSTGRES_PASSWORD=$(New-Hex 16)"
    "REDIS_PASSWORD=$(New-Hex 16)"
    "APP_ENCRYPTION_KEY=$(New-Hex 32)"
    "APP_PORT=8088"
    'LISTEN_ADDR=:8080'
  ) | Set-Content -Path $envFile -Encoding utf8
}

$cfg = @{}
Get-Content $envFile | ForEach-Object {
  $line = $_.Trim()
  if ($line -and -not $line.StartsWith('#') -and $line.Contains('=')) {
    $k, $v = $line.Split('=', 2)
    $cfg[$k.Trim()] = $v.Trim()
  }
}
if (-not $cfg['POSTGRES_PASSWORD'] -or -not $cfg['REDIS_PASSWORD'] -or -not $cfg['APP_ENCRYPTION_KEY']) {
  throw 'deploy/.env 缺少 POSTGRES_PASSWORD / REDIS_PASSWORD / APP_ENCRYPTION_KEY'
}
$env:APP_ENV = if ($cfg['APP_ENV']) { $cfg['APP_ENV'] } else { 'dev' }
$env:APP_ENCRYPTION_KEY = $cfg['APP_ENCRYPTION_KEY']

# ---------- 2. Docker ----------
try { docker info --format '{{.ServerVersion}}' | Out-Null } catch {
  $dockerExe = 'C:\Program Files\Docker\Docker\Docker Desktop.exe'
  if (Test-Path $dockerExe) {
    Write-Step 'Docker 未运行，启动 Docker Desktop…'
    Start-Process $dockerExe | Out-Null
    for ($i = 0; $i -lt 60; $i++) {
      Start-Sleep -Seconds 3
      try { docker info --format '{{.ServerVersion}}' | Out-Null; break } catch { }
    }
  }
  try { docker info --format '{{.ServerVersion}}' | Out-Null } catch { throw 'Docker 未就绪：请先启动 Docker Desktop' }
}

Write-Step '启动 PostgreSQL / Redis（隔离项目 lingdong-api-local）'
# 依赖端口由 Docker 发布：不按进程强杀（会打断 Docker Desktop），冲突时交给 compose 报错。
$prevEap = $ErrorActionPreference
$ErrorActionPreference = 'Continue'   # docker compose 把进度写到 stderr，EAP=Stop 会误判为失败
$composeOut = docker compose -f (Join-Path $root 'deploy\docker-compose.local.yml') --env-file $envFile up -d 2>&1
$composeCode = $LASTEXITCODE
$ErrorActionPreference = $prevEap
if ($composeCode -ne 0) {
  $composeOut | Write-Host
  throw 'docker compose up 失败'
}

# ---------- 3. 端口清理 ----------
Stop-Port $BackendPort
Stop-Port $WebPort

# ---------- 4. 后端 ----------
$env:DATABASE_URL = "postgres://lingdong:$($cfg['POSTGRES_PASSWORD'])@127.0.0.1:55432/lingdong?sslmode=disable"
$env:REDIS_ADDR = '127.0.0.1:56379'
$env:REDIS_PASSWORD = $cfg['REDIS_PASSWORD']
$env:LISTEN_ADDR = ":$BackendPort"
$env:STORAGE_DIR = Join-Path $root 'backend\data-local'
New-Item -ItemType Directory -Force -Path $env:STORAGE_DIR | Out-Null

if (-not (Get-Command go -ErrorAction SilentlyContinue)) { throw '未找到 go，可执行文件不在 PATH' }
Write-Step "启动 Go 后端（:$BackendPort）"
$backendLog = Join-Path $logDir 'backend.log'
# 独立窗口：启动器退出后服务仍存活；窗口关掉即停服。Tee 让日志同时进文件。
$backendCmd = "Set-Location '$root\backend'; `$Host.UI.RawUI.WindowTitle='lingdong backend'; go run . 2>&1 | Tee-Object -FilePath '$backendLog'"
$backend = Start-Process -FilePath 'powershell.exe' `
  -ArgumentList @('-NoExit', '-NoProfile', '-ExecutionPolicy', 'Bypass', '-Command', $backendCmd) `
  -WindowStyle Minimized -PassThru

# ---------- 5. 前端 ----------
if (-not (Get-Command pnpm -ErrorAction SilentlyContinue)) { throw '未找到 pnpm，请先安装并加入 PATH' }
if (-not (Test-Path (Join-Path $root 'web\node_modules'))) {
  Write-Step '首次运行，安装前端依赖…'
  Push-Location (Join-Path $root 'web')
  try { pnpm install --reporter=append-only } finally { Pop-Location }
  if ($LASTEXITCODE -ne 0) { throw 'pnpm install 失败' }
}
Write-Step "启动前端 dev server（:$WebPort）"
$env:LD_DEV_API = "http://127.0.0.1:$BackendPort"
$webLog = Join-Path $logDir 'web.log'
$webCmd = "Set-Location '$root\web'; `$env:LD_DEV_API='http://127.0.0.1:$BackendPort'; `$Host.UI.RawUI.WindowTitle='lingdong web'; pnpm dev --port $WebPort --strictPort 2>&1 | Tee-Object -FilePath '$webLog'"
$web = Start-Process -FilePath 'powershell.exe' `
  -ArgumentList @('-NoExit', '-NoProfile', '-ExecutionPolicy', 'Bypass', '-Command', $webCmd) `
  -WindowStyle Minimized -PassThru

@{ backendPid = $backend.Id; webPid = $web.Id } | ConvertTo-Json | Set-Content -Path $pidFile -Encoding utf8

# ---------- 6. 等就绪 ----------
function Wait-Http([string]$Url, [int]$TimeoutSeconds) {
  $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
  while ((Get-Date) -lt $deadline) {
    try {
      $resp = Invoke-WebRequest -Uri $Url -UseBasicParsing -TimeoutSec 3
      if ($resp.StatusCode -ge 200 -and $resp.StatusCode -lt 500) { return $true }
    } catch { }
    Start-Sleep -Seconds 2
  }
  return $false
}

Write-Step '等待后端健康检查…'
$healthUrl = "http://127.0.0.1:$BackendPort/api/health"
if (-not (Wait-Http $healthUrl 180)) {
  Write-Warn2 "后端未就绪，最后 20 行错误日志："
  if (Test-Path $backendLog) { Get-Content $backendLog -Tail 20 }
  throw "后端启动失败（日志：$backendLog）"
}
$health = (Invoke-WebRequest -Uri $healthUrl -UseBasicParsing).Content | ConvertFrom-Json
Write-Step "后端就绪：version=$($health.data.version) mode=$($health.data.mode)"

Write-Step '等待前端 dev server…'
if (-not (Wait-Http "http://127.0.0.1:$WebPort/" 120)) {
  if (Test-Path $webLog) { Get-Content $webLog -Tail 20 }
  throw "前端启动失败（日志：$webLog）"
}

Write-Host ''
Write-Host '==========================================' -ForegroundColor Green
Write-Host ' 灵动 API 本地开发环境已启动' -ForegroundColor Green
Write-Host "  控制台   http://127.0.0.1:$WebPort" -ForegroundColor Green
Write-Host "  后端 API http://127.0.0.1:$BackendPort" -ForegroundColor Green
Write-Host "  健康检查 $healthUrl" -ForegroundColor Green
Write-Host '  管理员   admin / admin123（首登强制改密）' -ForegroundColor Green
Write-Host "  日志     $logDir" -ForegroundColor Green
Write-Host '  停止     powershell -File .\start-dev.ps1 -Stop' -ForegroundColor Green
Write-Host '==========================================' -ForegroundColor Green

if (-not $NoBrowser) { Start-Process "http://127.0.0.1:$WebPort" | Out-Null }
