# keeper-service-restart.ps1 —— aiteam keeper 服务重启（Windows NSSM 形态）
# 【已退役 v0.6.1】keeper 服务化已改原生 SCM 动词 aiteam keeper install-service/uninstall-service
# （docs/keeper部署运维.md §三）——本重启脚本不再用于新面，保留理由=失败回滚动线依赖
# （原生安装失败时按本脚本回滚 NSSM 形态），删除候清理族。
# 重启 NSSM 托管的 keeper Windows 服务（keeper-service-install.ps1 所注册服务的管理动作）。
# 语义=stop（未运行/已停=容忍继续）+ start 两步——对运行中/已停服务同式可起；NSSM 原生
# 单命令等价形 `nssm restart <服务名>`（本脚本取两步形态便于分步报错定位）。
#
# 用法（管理员 PowerShell——服务控制需管理员令牌）:
#   powershell -File scripts/keeper-service-restart.ps1 [-ServiceName aiteam-keeper] [-NssmPath nssm]
#
# 参数（全参数化，零硬编码路径）:
#   -ServiceName  服务名（缺省 aiteam-keeper=生产将用名惯例；演练/E2E 一律传演练专用名
#                 如 aiteam-keeper-demo，不与生产将用名冲突）
#   -NssmPath     nssm 可执行（缺省按 PATH 探测 `nssm`）
#
# 幂等语义（重复跑零副作用）:
#   服务不存在 → 报错退出 1（重启对未注册服务无意义——先跑 keeper-service-install.ps1）
#   服务存在   → stop（容忍未运行）→ start → 成功退出 0（重复跑=再次重启，收敛）
#
# 退出码: 0=成功（服务已带新进程拉起）  1=报错类（前提缺失/服务不存在/停止或启动失败）
#
# 前提（五项，任一不满足即报错退出）:
#   ① 范围声明: 本脚本仅覆盖 Windows NSSM 形态；systemd/launchd 等 OS 形态范围外候后续迭代。
#   ② 服务运行账户: 重启沿用注册时账户（缺省 LocalSystem）——keeper.json 与工作区路径
#     权限变化后重启前先按部署账户核对（前提面同安装脚本②）。
#   ③ 路径全绝对化: 本脚本只按服务名控制服务，不解析任何路径；服务参数在注册时已固化为
#     绝对路径形态，重启不改参数。
#   ④ 执行端依赖: 重启触发 keeper 启动回收三步序（清扫遗留树→running→queued→进巡检），
#     拉起 headless 回合仍依赖 node 在 PATH + provider 配置文件路径（服务账户视角，同安装
#     脚本④）——重启后先核 nssm status 与 keeper-service.log 再确认回合可达。
#   ⑤ 部署安全口径: 重启不改变监听与 token 面——安全形态同安装脚本⑤（单机=回环+token/
#     多机=token 强制+网络隔离），重启前后零变化，无额外动作。
param(
    [string]$ServiceName = 'aiteam-keeper',
    [string]$NssmPath = 'nssm'
)

$ErrorActionPreference = 'Stop'

# ---- NSSM 调用 helper: ProcessStartInfo.Arguments 原样传命令行——引号在命令行字符串内
# ---- 显式给出，绕开 Windows PowerShell 5.1 原生参数自动加引号对含空格路径的二次包裹陷阱。
function Invoke-Nssm {
    param([string]$NssmExe, [string]$Argline)
    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $NssmExe
    $psi.Arguments = $Argline
    $psi.UseShellExecute = $false
    $proc = [System.Diagnostics.Process]::Start($psi)
    $proc.WaitForExit()
    return $proc.ExitCode
}

# ---- 前提 0: 管理员令牌（NSSM 服务控制需要管理员权限）----
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "[报错] 请在管理员 PowerShell 中运行（NSSM 服务控制需要管理员令牌）"
    exit 1
}

# ---- 前提 1: nssm 可用（按 PATH 探测，或 -NssmPath 显式全路径）----
try {
    $nssm = (Get-Command -Name $NssmPath -ErrorAction Stop).Source
} catch {
    Write-Host "[报错] nssm 不可用: $NssmPath（未安装或不在 PATH；可用 -NssmPath 显式给全路径）"
    exit 1
}

# ---- 前提 2: 服务已注册（重启对未注册服务无意义）----
if (-not (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue)) {
    Write-Host "[报错] 服务不存在: $ServiceName（先跑 keeper-service-install.ps1 注册；演练/E2E 请传演练专用名）"
    exit 1
}

# ---- 停止（未运行/已停=容忍继续）----
$stopCode = Invoke-Nssm -NssmExe $nssm -Argline ("stop `"$ServiceName`"")
if ($stopCode -ne 0) {
    Write-Host "[跳过] nssm stop 未成功（退出码 $stopCode）——服务可能未运行，继续启动"
} else {
    Write-Host "[停止] $ServiceName"
}

# ---- 启动（重启语义收尾；启动回收三步序由 keeper 进程自身承担）----
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("start `"$ServiceName`"")
if ($exitCode -ne 0) {
    Write-Host "[报错] nssm start 失败（退出码 $exitCode）: $ServiceName（排障: nssm status $ServiceName 与 keeper.json 同目录 keeper-service.log）"
    exit 1
}
Write-Host "[启动] $ServiceName（状态: nssm status $ServiceName）"
exit 0
