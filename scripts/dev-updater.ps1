# 灵动 API · 本地更新执行器（dev-updater）
#
# 作用：把管理台的「一键更新」接到**本地开发环境**上。它和生产上的 ld-updater.sh
# 是同一套契约的两个执行器：
#   - 读同一张 release_update_jobs，只领 executor='dev' 且 target_host 是本机的任务；
#   - 写同一组 status/step/progress，后端因此不需要为"本地"再写一份状态机；
#   - 区别只有一个：生产靠 Docker 换镜像，这里靠 git + go build + 进程替换。
#
# 为什么它必须独立于后端进程：更新会替换正在运行的后端（Windows 上运行中的 exe
# 甚至无法覆盖）。后端自己动手等于自己拔掉自己脚下的地板；而这条约束与生产完全一致。
#
# 用法（在仓库根目录）：
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dev-updater.ps1            # 常驻（每 5 秒领一次）
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dev-updater.ps1 -Once      # 只跑一轮（调试）
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dev-updater.ps1 -DryRun    # 只打印将执行的命令
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dev-updater.ps1 -Status    # 看状态后退出
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dev-updater.ps1 -Reconcile # 只做启动自检
#
# 安全边界（缺一不可）：
#   1) APP_ENV 必须是 dev/test —— 产线上跑这个脚本没有任何意义，只应该跑 ld-updater.sh；
#   2) DATABASE_URL 必须指向本机 —— 否则"本地更新"会去改远端库里的任务状态；
#   3) 只领 executor='dev' 的任务 —— 不与生产 agent 抢活；
#   4) 命令序列固定，没有"执行任意命令"的入口；tag 只接受 vX.Y.Z 形状。
#
# 硬规则（不要改）：
#   - 只用 `merge --ff-only` / `switch --detach`；**禁止** reset --hard / clean -fd / checkout -f；
#   - 脏工作区默认直接拒绝，**不自动 stash**（开发者的未提交改动比一次更新重要）；
#   - 编译在独立 worktree 里做，失败时工作区一个字节都不动；
#   - 回滚用备份的旧二进制，不重新编译。

[CmdletBinding()]
param(
  [switch]$Once,
  [switch]$DryRun,
  [switch]$Status,
  [switch]$Reconcile,
  [int]$Interval = 5,
  [string]$Repo = ''
)

$ErrorActionPreference = 'Stop'

$Root      = if ($Repo) { (Resolve-Path $Repo).Path } else { Split-Path -Parent $PSScriptRoot }
$Tools     = if ($env:LD_TOOLS) { $env:LD_TOOLS } else { 'C:\xm\tools' }
$BackendDir = Join-Path $Root 'backend'
$EnvFile    = Join-Path $BackendDir '.env'
$Psql       = Join-Path $Tools 'pgsql\bin\psql.exe'
$GoExe      = Join-Path $Tools 'go\bin\go.exe'
$DevDir     = Join-Path $Root '.dev'
$LogDir     = Join-Path $DevDir 'logs'
$StageDir   = Join-Path $DevDir 'stage'
$BackupDir  = Join-Path $DevDir 'backups'
$LogFile    = Join-Path $LogDir 'updater.log'
$Port       = 8080
$HealthUrl  = "http://127.0.0.1:$Port/api/health"
$AgentVersion = '2'   # 与 ld-updater.sh 同一能力级别（懂 prepare/apply 两段式）

# 本地后端最终以**固定路径的可执行文件**运行（apply 换的就是它，回滚备份也指向它）。
# 开发期用 `go run` 起的临时进程在更新时会被停掉、换成这个 exe —— 之后以 exe 常驻。
$BinDir    = Join-Path $Tools 'bin'
$BackendExe = Join-Path $BinDir 'lingdong-api.exe'

foreach ($d in @($DevDir, $LogDir, $StageDir, $BackupDir)) {
  if (-not (Test-Path $d)) { New-Item -ItemType Directory -Path $d -Force | Out-Null }
}

function Write-Log([string]$msg, [string]$color = 'Gray') {
  $line = ('[{0}] {1}' -f (Get-Date -Format 'yyyy-MM-dd HH:mm:ss'), $msg)
  Write-Host $line -ForegroundColor $color
  try { Add-Content -Path $LogFile -Value $line -Encoding utf8 } catch {}
}

# ---------- 配置 ----------
function Get-EnvMap {
  $map = @{}
  if (-not (Test-Path $EnvFile)) { return $map }
  foreach ($line in Get-Content -Path $EnvFile -Encoding utf8) {
    $t = $line.Trim()
    if (-not $t -or $t.StartsWith('#')) { continue }
    $i = $t.IndexOf('=')
    if ($i -lt 1) { continue }
    $k = $t.Substring(0, $i).Trim()
    $v = $t.Substring($i + 1).Trim().Trim('"').Trim("'")
    $map[$k] = $v
  }
  return $map
}

$script:Cfg = Get-EnvMap
$script:DatabaseUrl = if ($env:DATABASE_URL) { $env:DATABASE_URL } elseif ($script:Cfg['DATABASE_URL']) { $script:Cfg['DATABASE_URL'] } else { '' }
$script:AppEnv = if ($env:APP_ENV) { $env:APP_ENV } elseif ($script:Cfg['APP_ENV']) { $script:Cfg['APP_ENV'] } else { '' }

function Test-LoopbackDb([string]$url) {
  # 只接受本机库：这个脚本会改任务状态、跑迁移、备份数据，
  # 指错库的后果是"开发机的更新把远端环境改了"。
  return $url -match '@(127\.0\.0\.1|localhost|\[::1\])[:/]'
}

function Get-PreflightError {
  if (-not (Test-Path $Psql)) { return "找不到 psql：$Psql" }
  if (-not $script:DatabaseUrl) { return '未配置 DATABASE_URL（backend/.env 或环境变量）' }
  if (-not (Test-LoopbackDb $script:DatabaseUrl)) { return 'DATABASE_URL 不指向本机，拒绝执行（本地更新器只服务本机库）' }
  if ($script:AppEnv -notin @('dev', 'test')) { return "APP_ENV=$($script:AppEnv) 不是 dev/test：生产环境请用 deploy/optional/agent/ld-updater.sh" }
  if (-not (Test-Path (Join-Path $Root '.git'))) { return "不是 git 工作区：$Root" }
  return ''
}

# ---------- 数据库（直连，不走 Docker） ----------
function Invoke-Sql([string]$sql, [hashtable]$vars = @{}) {
  # 三个 Windows 上的坑，这里一起解决：
  #  1) psql 用 POSIX getopt 解析，连接串（dbname，位置参数）必须放最后，否则之后的
  #     -v 会被当多余参数忽略 → :'var' 不替换 → syntax error at or near ":"；
  #  2) 中文值不能走 -v 命令行参数：PowerShell→native 的编码在 GBK locale 下会
  #     invalid multibyte character，且变量仍不替换。改用 stdin 的 \set 元命令传值；
  #  3) return 会把单元素数组摊平成标量，调用方 $rows[0] 会拿到单个字符，用
  #     return ,@(...) 的逗号运算符再包一层保住数组。
  $env:PGCLIENTENCODING = 'UTF8'
  $prevOut = $OutputEncoding
  $prevConsole = [Console]::OutputEncoding
  $OutputEncoding = [Text.Encoding]::UTF8
  [Console]::OutputEncoding = [Text.Encoding]::UTF8

  $psqlArgs = @('--quiet', '--no-psqlrc', '--no-align', '--tuples-only', '--field-separator=|')

  # 变量通过 stdin 的 \set 传入（值里的单引号翻倍转义，防破坏 SQL 字面量），
  # 不用 -v：既绕开 POSIX getopt 的参数顺序陷阱，又绕开命令行中文编码问题。
  $setLines = @()
  foreach ($k in $vars.Keys) {
    $v = "$($vars[$k])".Replace("'", "''")
    $setLines += ("\set {0} '{1}'" -f $k, $v)
  }
  $full = ($setLines -join "`n") + "`n" + $sql

  $psqlArgs += $script:DatabaseUrl
  $out = ($full | & $Psql @psqlArgs) 2>&1
  if ($LASTEXITCODE -ne 0) { throw ("SQL 失败：$out") }

  $OutputEncoding = $prevOut
  [Console]::OutputEncoding = $prevConsole
  return ,@($out | ForEach-Object { "$_".TrimEnd("`r") })
}

function Set-AgentSeen {
  $tag = (Get-Git @('describe', '--tags', '--always') 2>$null | Select-Object -First 1)
  if (-not $tag) { $tag = '' }
  try {
    Invoke-Sql @"
INSERT INTO release_agent_state (id, executor, host, version, repo_path, current_tag, seen_at)
VALUES (1, 'dev', :'host', :'ver', :'repo', :'tag', now())
ON CONFLICT (id) DO UPDATE
  SET executor='dev', host=excluded.host, version=excluded.version,
      repo_path=excluded.repo_path, current_tag=excluded.current_tag, seen_at=now()
"@ @{ host = $env:COMPUTERNAME; ver = $AgentVersion; repo = $Root; tag = $tag } | Out-Null
  } catch { Write-Log "心跳写入失败：$($_.Exception.Message)" 'Yellow' }
}

function Get-Job([uint64]$id) {
  $row = Invoke-Sql "SELECT status || '|' || coalesce(mode,'') || '|' || target_tag || '|' || coalesce(staged_at::text,'') FROM release_update_jobs WHERE id = :'id'" @{ id = $id }
  if (-not $row -or -not $row[0]) { return $null }
  $p = $row[0].Split('|')
  return @{ status = $p[0]; mode = $p[1]; tag = $p[2]; stagedAt = $p[3] }
}

function Update-Job([uint64]$id, [hashtable]$f) {
  $sets = @()
  $vars = @{ id = $id }
  foreach ($k in $f.Keys) {
    if ("$($f[$k])" -eq 'NOW') {
      # 时间列必须写成 now()：把它当字符串参数会得到 "invalid input syntax for type timestamptz"。
      $sets += ("{0}=now()" -f $k)
    } else {
      $sets += ("{0}=:'{0}'" -f $k)
      $vars[$k] = $f[$k]
    }
  }
  Invoke-Sql ("UPDATE release_update_jobs SET " + ($sets -join ', ') + ", last_heartbeat_at=now() WHERE id=:'id'") $vars | Out-Null
}

function Claim-Job {
  $sql = @"
UPDATE release_update_jobs
   SET status='fetching', step='fetching', progress=5,
       agent_host=:'host', started_at=now(), last_heartbeat_at=now(), attempt=attempt+1
 WHERE id = (
   SELECT id FROM release_update_jobs
    WHERE status='queued'
      AND coalesce(executor,'agent')='dev'
      AND (coalesce(target_host,'')='' OR target_host=:'host')
    ORDER BY id
    LIMIT 1
    FOR UPDATE SKIP LOCKED
 )
RETURNING id || '|' || target_tag || '|' || coalesce(target_commit,'') || '|' || coalesce(mode,'oneshot')
"@
  $rows = Invoke-Sql $sql @{ host = $env:COMPUTERNAME }
  if (-not $rows -or -not $rows[0]) { return $null }
  $p = $rows[0].Split('|')
  return @{ id = [uint64]$p[0]; tag = $p[1]; commit = $p[2]; mode = $p[3] }
}

# ---------- 任务心跳（独立子进程） ----------
# 主循环是同步单线程：Invoke-Apply 里的编译（3–8 分钟）、装依赖、重启、健康等待都会
# 阻塞主循环，期间不写心跳。后端 heartbeatTimeout=90s，一旦编译超 90s 就会被判
# 「失联（agent_lost）」→ 前端报「与更新程序失去联系」。所以领取任务后必须另起一个
# 独立进程专门刷 last_heartbeat_at，任务结束后再停掉（与 ld-updater.sh 对齐）。
$script:TaskHeartbeatJob = $null

function Start-TaskHeartbeat([uint64]$id) {
  Stop-TaskHeartbeat
  $script:TaskHeartbeatJob = Start-Job -ScriptBlock {
    param($id, $psql, $dburl)
    while ($true) {
      try {
        # -v 必须在 dburl（位置参数）之前，否则 psql 的 POSIX getopt 会忽略它。
        "UPDATE release_update_jobs SET last_heartbeat_at=now() WHERE id=:'id'" |
          & $psql --quiet --no-psqlrc --no-align --tuples-only -v "id=$id" $dburl 2>&1 | Out-Null
      } catch {}
      Start-Sleep -Seconds 10
    }
  } -ArgumentList $id, $Psql, $script:DatabaseUrl
}

function Stop-TaskHeartbeat {
  if ($script:TaskHeartbeatJob) {
    Stop-Job $script:TaskHeartbeatJob -ErrorAction SilentlyContinue
    Remove-Job $script:TaskHeartbeatJob -Force -ErrorAction SilentlyContinue
    $script:TaskHeartbeatJob = $null
  }
}

# ---------- git / 命令 ----------
function Get-Git {
  param([string[]]$GitArgs)
  # git fetch 等命令会把进度信息写到 stderr；在 $ErrorActionPreference='Stop' 下，
  # PS5.1 会把 native 命令的 stderr 行包装成 ErrorRecord 抛终止异常（消息即 stderr 首行）。
  # 临时降级为 Continue 再调用，让 stderr 正常合并进 $out，仅凭 $LASTEXITCODE 判成败。
  $prevEap = $ErrorActionPreference
  $ErrorActionPreference = 'Continue'
  try {
    $out = & git -C $Root @GitArgs 2>&1
  } finally {
    $ErrorActionPreference = $prevEap
  }
  if ($LASTEXITCODE -ne 0) { return $null }
  # 用 `return ,@(...)` 保住数组：git fetch 成功但无输出时，@($out) 是空数组，
  # 普通 return 会把它摊平成 null，调用方会误判成「拉取失败」。逗号运算符再包一层。
  return ,@($out)
}

function Invoke-Cmd([string]$exe, [string[]]$CmdArgs, [string]$workdir = '') {
  if ($DryRun) { Write-Log ("DRY-RUN: $exe $($CmdArgs -join ' ')") 'DarkGray'; return 0 }
  $p = if ($workdir) { Start-Process -FilePath $exe -ArgumentList $CmdArgs -WorkingDirectory $workdir -NoNewWindow -Wait -PassThru } else { Start-Process -FilePath $exe -ArgumentList $CmdArgs -NoNewWindow -Wait -PassThru }
  return $p.ExitCode
}

# 跑一个 native 命令并吞掉 stdout/stderr，只返回退出码。
# 与 Get-Git 同理：$ErrorActionPreference='Stop' 下 native 命令写 stderr 会抛终止异常，
# 必须临时降级，否则 go/pnpm/pg_dump 的正常进度输出（stderr）会中断 apply。
function Invoke-Native([string]$exe, [string[]]$CmdArgs, [string]$workdir = '') {
  $prevEap = $ErrorActionPreference
  $ErrorActionPreference = 'Continue'
  try {
    if ($workdir) { Push-Location $workdir }
    try {
      & $exe @CmdArgs 2>&1 | Out-Null
      return $LASTEXITCODE
    } finally {
      if ($workdir) { Pop-Location }
    }
  } finally {
    $ErrorActionPreference = $prevEap
  }
}

# ---------- 进程管理（内联替换 + 重启，不依赖 dev-up.ps1） ----------
# 为什么内联而不调 dev-up.ps1：那个脚本用 `go run` 起临时进程、且本身不入库。
# 更新必须换成**固定路径的 exe** 才能「备份旧二进制、秒级回滚」，
# 所以这里自己完成「停旧进程 → 换 exe → 起新进程」，执行器自包含、clone 即可用。

function Get-BackendPids {
  # 8080 监听进程 + 它派生出的子进程（go run 会先起 go.exe 再起真正的 exe）。
  $pids = @()
  Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue |
    ForEach-Object { $pids += $_.OwningProcess }
  return @($pids | Select-Object -Unique)
}

function Stop-Backend {
  $pids = Get-BackendPids
  if ($pids.Count -eq 0) { Write-Log '8080 无监听进程，跳过停止' 'DarkGray'; return }
  foreach ($pid in $pids) {
    try {
      Stop-Process -Id $pid -Force -ErrorAction Stop
      Write-Log "已停止旧后端进程 PID=$pid" 'Gray'
    } catch { Write-Log "停止 PID=$pid 失败：$($_.Exception.Message)" 'Yellow' }
  }
  # 等端口真正释放：Windows 释放监听端口有 1 秒上下的 TIME_WAIT 余韵，立即再起会撞端口。
  $deadline = (Get-Date).AddSeconds(10)
  while ((Get-BackendPids).Count -gt 0 -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 300 }
}

function Start-Backend([string]$exe) {
  if ($DryRun) { Write-Log "DRY-RUN: 启动 $exe（工作目录 $BackendDir，日志 .dev/logs/backend.log）" 'DarkGray'; return $true }
  if (-not (Test-Path $exe)) { Write-Log "找不到可执行文件：$exe" 'Red'; return $false }
  $log = Join-Path $LogDir 'backend.log'
  $err = Join-Path $LogDir 'backend.err.log'
  $p = Start-Process -FilePath $exe -WorkingDirectory $BackendDir `
        -WindowStyle Hidden -PassThru `
        -RedirectStandardOutput $log -RedirectStandardError $err
  Write-Log "已启动后端 PID=$($p.Id)（$exe）" 'Gray'
  return $true
}

function Replace-AndRestart([string]$builtExe) {
  # 把 worktree 编译出的 exe 落位到固定路径：先备份旧的（回滚就靠它），再原子替换，再重启。
  $prevExe = Join-Path $BinDir 'lingdong-api.exe.prev'
  if ($DryRun) {
    Write-Log "DRY-RUN: 备份 $BackendExe → $prevExe" 'DarkGray'
    Write-Log "DRY-RUN: 复制 $builtExe → $BackendExe" 'DarkGray'
    Stop-Backend
    Write-Log "DRY-RUN: Start-Backend $BackendExe" 'DarkGray'
    return $true
  }
  if (-not (Test-Path $builtExe)) { Write-Log "构建产物缺失：$builtExe" 'Red'; return $false }

  # 先停旧进程再换文件：Windows 上运行中的 exe 无法覆盖。
  Stop-Backend

  if (Test-Path $BackendExe) {
    Copy-Item -Path $BackendExe -Destination $prevExe -Force
    Write-Log "已备份旧二进制 → $prevExe" 'Gray'
  }
  Copy-Item -Path $builtExe -Destination $BackendExe -Force
  if (-not (Test-Path $BackendExe)) { Write-Log "替换 exe 失败" 'Red'; return $false }

  return Start-Backend $BackendExe
}

# ---------- 健康校验 ----------
function Get-HealthVersion {
  try {
    $r = Invoke-RestMethod -Uri $HealthUrl -TimeoutSec 5 -ErrorAction Stop
    return [string]$r.data.version
  } catch { return '' }
}

function Wait-ExpectedVersion([string]$expect, [int]$timeoutSec = 120) {
  $deadline = (Get-Date).AddSeconds($timeoutSec)
  while ((Get-Date) -lt $deadline) {
    $v = Get-HealthVersion
    if ($v -eq $expect) { return $true }
    Start-Sleep -Milliseconds 800
  }
  return $false
}

# ---------- 预检 ----------
function Get-DiffFiles([string]$tag) {
  $out = Get-Git @('diff', '--name-only', "HEAD..$tag")
  if (-not $out) { return @() }
  return @($out | Where-Object { $_ -and $_.Trim() })
}

function Invoke-Preflight($job) {
  $tag = $job.tag
  if ($tag -notmatch '^v?[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}([-+][0-9A-Za-z.\-]+)?$') {
    return @{ ok = $false; code = 'tag_invalid'; msg = "版本号形状不合法：$tag" }
  }

  $fetch = Get-Git @('fetch', '--tags', '--prune', 'origin')
  if ($null -eq $fetch) { return @{ ok = $false; code = 'fetch_failed'; msg = '拉取远端失败（网络或凭据）' } }

  $commit = (Get-Git @('rev-parse', '-q', '--verify', "refs/tags/$tag^{commit}"))
  if (-not $commit) { return @{ ok = $false; code = 'tag_not_found'; msg = "本地没有这个版本：$tag" } }
  $commit = $commit[0].Trim()
  if ($job.commit -and $job.commit -ne $commit) {
    return @{ ok = $false; code = 'commit_mismatch'; msg = "清单声明的提交与 $tag 不一致（tag 可能被移动过）" }
  }

  $dirty = @(Get-Git @('status', '--porcelain', '-uall'))
  $dirtyFiles = @($dirty | Where-Object { $_ })
  if ($dirtyFiles.Count -gt 0) {
    return @{ ok = $false; code = 'dev_dirty_worktree'; msg = "有 $($dirtyFiles.Count) 个文件未提交：先 git stash -u 或提交后再更新" }
  }

  $shallow = (Get-Git @('rev-parse', '--is-shallow-repository'))
  $isShallow = $shallow -and $shallow[0].Trim() -eq 'true'

  $branch = (Get-Git @('rev-parse', '--abbrev-ref', 'HEAD'))
  $isDetached = $branch -and $branch[0].Trim() -eq 'HEAD'

  $diff = Get-DiffFiles $tag
  $needsPnpm = ($diff -contains 'web/pnpm-lock.yaml') -or (-not (Test-Path (Join-Path $Root 'web\node_modules')))
  $needsGo = ($diff -contains 'backend/go.sum') -or ($diff -contains 'backend/go.mod')
  $touchesDb = @($diff | Where-Object { $_ -like 'backend/internal/db/*' -or $_ -like 'backend/internal/model/*' }).Count -gt 0

  $portOwner = $null
  $conn = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1
  if ($conn) { $portOwner = $conn.OwningProcess }

  $summary = "$($diff.Count) 个文件"
  if ($touchesDb) { $summary += '，含数据迁移' }
  if ($needsPnpm) { $summary += '，需安装前端依赖' }
  if ($needsGo) { $summary += '，需下载 Go 依赖' }

  return @{
    ok = $true; commit = $commit; diff = $diff; needsPnpm = $needsPnpm; needsGo = $needsGo;
    touchesDb = $touchesDb; isShallow = $isShallow; detached = $isDetached;
    portOwner = $portOwner; summary = $summary
  }
}

function Invoke-Prepare($job) {
  $pf = Invoke-Preflight $job
  if (-not $pf.ok) {
    Update-Job $job.id @{ status = 'failed'; step = 'failed'; progress = 100; failure_code = $pf.code; message = $pf.msg; finished_at = 'NOW' }
    Write-Log "任务 #$($job.id) 预检失败：$($pf.msg)" 'Red'
    return
  }
  Update-Job $job.id @{
    status = 'staged'; step = 'staged'; progress = 100; failure_code = ''
    message = "更新包已就绪（$($pf.summary)），等待重启"; staged_at = 'NOW'
  }
  Write-Log "任务 #$($job.id) → staged（$($pf.summary)）" 'Green'
}

# ---------- 应用 ----------
function Get-BuildExePath([uint64]$id) { return (Join-Path $StageDir ("build-$id.exe")) }

function Build-InWorktree([uint64]$id, [string]$tag) {
  $wt = Join-Path $StageDir ("wt-$id")
  if (Test-Path $wt) { Get-Git @('worktree', 'remove', '--force', $wt) | Out-Null }
  if (Test-Path $wt) { Remove-Item -Recurse -Force $wt -ErrorAction SilentlyContinue }

  if ($DryRun) {
    Write-Log "DRY-RUN: git worktree add --detach $wt $tag" 'DarkGray'
    Write-Log "DRY-RUN: (cd $wt/backend; go build -ldflags ... -o $(Get-BuildExePath $id) .)" 'DarkGray'
    return $true
  }

  $out = Get-Git @('worktree', 'add', '--detach', $wt, $tag)
  if ($null -eq $out) { Write-Log "创建构建工作树失败" 'Red'; return $false }

  $env:PATH = (Join-Path $Tools 'go\bin') + ';' + $env:PATH
  $env:GOMODCACHE = Join-Path $Tools 'gomodcache'
  $ld = "-X 'lingdong-api/internal/controller.Version=$tag'"
  $exe = Get-BuildExePath $id
  if (Test-Path $exe) { Remove-Item $exe -Force -ErrorAction SilentlyContinue }
  $log = Join-Path $LogDir ("update-build-$id.log")
  $p = Start-Process -FilePath $GoExe -ArgumentList @('build', '-ldflags', $ld, '-o', $exe, '.') `
        -WorkingDirectory (Join-Path $wt 'backend') -NoNewWindow -Wait -PassThru `
        -RedirectStandardOutput $log -RedirectStandardError ($log + '.err')
  if ($p.ExitCode -ne 0 -or -not (Test-Path $exe)) {
    Write-Log "编译失败（详见 $log）：工作区未改动" 'Red'
    Get-Git @('worktree', 'remove', '--force', $wt) | Out-Null
    return $false
  }
  return $true
}

function Switch-Checkout([string]$tag) {
  $branch = (Get-Git @('rev-parse', '--abbrev-ref', 'HEAD'))[0].Trim()
  if ($DryRun) { Write-Log "DRY-RUN: git switch --detach $tag" 'DarkGray'; return $true }

  # 在 main 上干净时用 ff-only：开发者会继续在 main 上工作，不该被丢进 detached HEAD。
  if ($branch -eq 'main') {
    $m = Get-Git @('merge', '--ff-only', $tag)
    if ($null -ne $m) { return $true }
    Write-Log "main 无法快进到 $tag，改为 detached 检出" 'Yellow'
  }
  $out = Get-Git @('switch', '--detach', $tag)
  if ($null -eq $out) { Write-Log "检出失败：$tag" 'Red'; return $false }
  return $true
}

function Install-Deps($pf) {
  if ($pf.needsGo) {
    if ($DryRun) { Write-Log 'DRY-RUN: go mod download' 'DarkGray' }
    else {
      $env:PATH = (Join-Path $Tools 'go\bin') + ';' + $env:PATH
      $env:GOMODCACHE = Join-Path $Tools 'gomodcache'
      if (-not $env:GOPROXY) { $env:GOPROXY = 'https://goproxy.cn,direct' }
      if ((Invoke-Native 'go' @('mod', 'download') (Join-Path $Root 'backend')) -ne 0) { Write-Log 'go mod download 失败' 'Red'; return $false }
    }
  }
  if ($pf.needsPnpm) {
    $pnpm = Get-Command pnpm -ErrorAction SilentlyContinue
    if (-not $pnpm) { Write-Log '找不到 pnpm，无法安装前端依赖' 'Red'; return $false }
    if ($DryRun) { Write-Log 'DRY-RUN: pnpm install --frozen-lockfile' 'DarkGray' }
    else {
      if ((Invoke-Native 'pnpm' @('install', '--frozen-lockfile') (Join-Path $Root 'web')) -ne 0) { Write-Log 'pnpm install 失败' 'Red'; return $false }
    }
  }
  return $true
}

function Backup-Database([uint64]$id) {
  $dump = Join-Path $Tools 'pgsql\bin\pg_dump.exe'
  if (-not (Test-Path $dump)) { Write-Log '找不到 pg_dump，跳过数据库备份' 'Yellow'; return '' }
  $out = Join-Path $BackupDir ("update-$id.sql")
  if ($DryRun) { Write-Log "DRY-RUN: pg_dump → $out" 'DarkGray'; return $out }
  if ((Invoke-Native $dump @('--dbname=' + $script:DatabaseUrl, '--file=' + $out)) -ne 0) { Write-Log '数据库备份失败：无备份不升级' 'Red'; return $null }
  return $out
}

function Invoke-Apply($job) {
  $pf = Invoke-Preflight $job
  if (-not $pf.ok) {
    Update-Job $job.id @{ status = 'failed'; step = 'failed'; progress = 100; failure_code = $pf.code; message = $pf.msg; finished_at = 'NOW' }
    return
  }

  $prevCommit = (Get-Git @('rev-parse', 'HEAD'))[0].Trim()
  $prevTag = (Get-Git @('describe', '--tags', '--abbrev=0'))[0]
  if (-not $prevTag) { $prevTag = '' }

  Update-Job $job.id @{ status = 'backing_up'; step = 'backup'; progress = 65; message = '备份数据（含迁移时）' }

  $backup = ''
  if ($pf.touchesDb) {
    $backup = Backup-Database $job.id
    if ($null -eq $backup) {
      Update-Job $job.id @{ status = 'failed'; step = 'failed'; progress = 100; failure_code = 'backup_failed'; message = '数据库备份失败，已中止（工作区未改动）'; finished_at = 'NOW' }
      return
    }
  }

  Update-Job $job.id @{ status = 'building'; step = 'build'; progress = 70; message = "在独立工作树编译 $($job.tag)" }
  if (-not (Build-InWorktree $job.id $job.tag)) {
    Update-Job $job.id @{ status = 'failed'; step = 'failed'; progress = 100; failure_code = 'build_failed'; message = '编译失败，工作区与运行服务均未改动'; finished_at = 'NOW' }
    return
  }

  Update-Job $job.id @{ status = 'switching'; step = 'switch'; progress = 75; message = "切换到 $($job.tag)" }
  if (-not (Switch-Checkout $job.tag)) {
    Update-Job $job.id @{ status = 'failed'; step = 'failed'; progress = 100; failure_code = 'checkout_failed'; message = '检出失败，未做任何切换'; finished_at = 'NOW' }
    return
  }

  if (-not (Install-Deps $pf)) {
    Invoke-Rollback $job $prevCommit $prevTag 'deps_failed' '依赖安装失败，已回滚到更新前的代码'
    return
  }

  Update-Job $job.id @{ status = 'verifying'; step = 'restart'; progress = 85; message = '重启后端并校验版本' }
  $exe = Get-BuildExePath $job.id
  $applyOk = Replace-AndRestart $exe
  if (-not $applyOk -or -not (Wait-ExpectedVersion $job.tag 120)) {
    Invoke-Rollback $job $prevCommit $prevTag 'verify_failed' '新版本未通过校验，已回滚'
    return
  }

  Update-Job $job.id @{ status = 'success'; step = 'success'; progress = 100; failure_code = ''; message = "已更新到 $($job.tag)"; finished_at = 'NOW' }
  if ($backup) {
    Invoke-Sql "UPDATE release_update_jobs SET backup_path=:'p' WHERE id=:'id'" @{ p = $backup; id = $job.id } | Out-Null
  }
  Write-Log "任务 #$($job.id) 完成：$($job.tag)" 'Green'

  # 清理：构建工作树与临时产物都删掉，只在 .dev/backups 留一份数据备份。
  Get-Git @('worktree', 'remove', '--force', (Join-Path $StageDir ("wt-$($job.id)"))) | Out-Null
  Remove-Item (Get-BuildExePath $job.id) -Force -ErrorAction SilentlyContinue
}

function Invoke-Rollback($job, [string]$prevCommit, [string]$prevTag, [string]$code, [string]$msg) {
  Write-Log "任务 #$($job.id) 失败（$code），开始回滚到 $prevCommit" 'Yellow'
  Update-Job $job.id @{ status = 'rolling_back'; step = 'rollback'; progress = 95; message = '回滚到更新前的版本' }

  $ok = $true
  if (-not $DryRun) {
    # 先切代码，再换回备份的二进制：顺序反了会让"新二进制 + 旧代码"短暂共存。
    $co = Get-Git @('switch', '--detach', $prevCommit)
    if ($null -eq $co) { $ok = $false; Write-Log "回滚检出失败：$prevCommit" 'Red' }

    $prevExe = Join-Path $BinDir 'lingdong-api.exe.prev'
    if ($ok -and (Test-Path $prevExe)) {
      # 回滚用备份的旧二进制，**不重新编译**：Copy 回固定路径 + 重启即可秒级恢复。
      if (-not (Replace-AndRestart $prevExe)) { $ok = $false }
    }
  }

  if ($ok) {
    Update-Job $job.id @{ status = 'rolled_back'; step = 'rolled_back'; progress = 100; failure_code = $code; message = "$msg（当前代码：$prevCommit）"; finished_at = 'NOW' }
    Write-Log "任务 #$($job.id) 已回滚" 'Yellow'
  } else {
    Update-Job $job.id @{ status = 'manual_required'; step = 'manual'; progress = 100; failure_code = "$($code)_rollback_failed"; message = '回滚失败：请手工 git switch --detach ' + $prevCommit + ' 后执行 scripts/dev-up.ps1 重建'; finished_at = 'NOW' }
    Write-Log "任务 #$($job.id) 回滚失败，需人工处理" 'Red'
  }
}

# ---------- 启动自检 ----------
function Invoke-Reconcile {
  # 上次进程被杀/断电：任务停在中间态，现场可能一半新一半旧。
  # 这里只做"说清楚 + 清理" —— 不猜它想干什么，让人确认。
  $rows = Invoke-Sql @"
SELECT id || '|' || status || '|' || coalesce(target_tag,'')
  FROM release_update_jobs
 WHERE coalesce(executor,'agent')='dev'
   AND status IN ('fetching','building','backing_up','switching','verifying','rolling_back')
   AND coalesce(last_heartbeat_at, started_at, requested_at) < now() - interval '3 minutes'
"@ @{}
  foreach ($r in $rows) {
    if (-not $r) { continue }
    $p = $r.Split('|')
    $id = [uint64]$p[0]
    Invoke-Sql "UPDATE release_update_jobs SET status='manual_required', step='interrupted', progress=100, failure_code='interrupted', message='上次执行中断：请检查 git 状态后重试', finished_at=now() WHERE id=:'id'" @{ id = $id } | Out-Null
    Write-Log "任务 #$id 上次执行中断，已标记为需要人工确认" 'Yellow'
  }
  # 残留的构建工作树：产物已经没用了，留着会让 git worktree list 越来越长。
  $wtRoot = Join-Path $StageDir 'wt-'
  if (Test-Path $StageDir) {
    Get-ChildItem $StageDir -Directory -Filter 'wt-*' -ErrorAction SilentlyContinue | ForEach-Object {
      try { & git -C $Root worktree remove --force $_.FullName 2>&1 | Out-Null } catch {}
    }
  }
  try { Get-Git @('worktree', 'prune') | Out-Null } catch {}
}

# ---------- 主循环 ----------
function Show-Status {
  $err = Get-PreflightError
  if ($err) { Write-Log "预检未通过：$err" 'Red' } else { Write-Log '预检通过（dev 执行器可用）' 'Green' }
  try {
    $state = Invoke-Sql "SELECT executor || '|' || host || '|' || current_tag || '|' || (extract(epoch from now()-seen_at))::int FROM release_agent_state WHERE id=1" @{}
    if ($state -and $state[0]) { Write-Log "心跳：$($state[0])" }
    $jobs = Invoke-Sql "SELECT id || '|' || status || '|' || target_tag FROM release_update_jobs ORDER BY id DESC LIMIT 5" @{}
    foreach ($j in $jobs) { if ($j) { Write-Log "任务：$j" } }
  } catch { Write-Log "读取状态失败：$($_.Exception.Message)" 'Yellow' }
}

$preErr = Get-PreflightError
if ($preErr) { Write-Log "拒绝启动：$preErr" 'Red'; exit 1 }

# -Status 是只读诊断：不写心跳、不碰任务，出问题时也能安全执行。
if ($Status) { Show-Status; exit 0 }

Invoke-Reconcile
if ($Reconcile) { Write-Log '自检完成'; exit 0 }

Set-AgentSeen

Write-Log "本地更新执行器已启动（host=$($env:COMPUTERNAME) repo=$Root interval=${Interval}s dryRun=$DryRun）" 'Cyan'

while ($true) {
  try {
    Set-AgentSeen
    $job = Claim-Job
    if ($job) {
      Write-Log "领取任务 #$($job.id) → $($job.tag)（mode=$($job.mode)）" 'Cyan'
      Start-TaskHeartbeat $job.id
      try {
        switch ($job.mode) {
          'prepare' { Invoke-Prepare $job }
          'apply'   { Invoke-Apply $job }
          default   { Invoke-Prepare $job; if ((Get-Job $job.id).status -eq 'staged') { Invoke-Apply $job } }
        }
      } finally {
        Stop-TaskHeartbeat
      }
    }
  } catch {
    Write-Log "循环异常：$($_.Exception.Message)" 'Red'
  }
  if ($Once) { exit 0 }
  Start-Sleep -Seconds $Interval
}
