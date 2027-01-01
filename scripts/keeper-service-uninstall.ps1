# keeper-service-uninstall.ps1 —— aiteam keeper 服务卸载（Windows NSSM 形态）
# 【已退役 v0.6.1】keeper 服务化已改原生 SCM 动词 aiteam keeper install-service/uninstall-service
# （docs/keeper部署运维.md §三）——本卸载脚本不再用于新面，保留理由=失败回滚动线依赖
# （原生安装失败时按本脚本回滚 NSSM 形态），删除候清理族。
# 反注册 NSSM 托管的 keeper Windows 服务（安装脚本 keeper-service-install.ps1 的逆动作）。
# 命令形对齐 README §8 serve 先例（`nssm remove aiteam confirm`）与 keeper 段
# （`nssm remove aiteam-keeper confirm`）；卸载只删服务注册，不碰 keeper.json/库文件/工作区
# ——反向重装=重跑 keeper-service-install.ps1。
#
# 用法（管理员 PowerShell——NSSM 反注册服务写注册表需管理员令牌）:
#   powershell -File scripts/keeper-service-uninstall.ps1 [-ServiceName aiteam-keeper] [-ConfigPath <keeper.json 绝对路径>] [-NssmPath nssm]
#
# 参数（全参数化，零硬编码路径）:
#   -ServiceName  服务名（缺省 aiteam-keeper=生产将用名惯例；演练/E2E 一律传演练专用名
#                 如 aiteam-keeper-demo，不与生产将用名冲突）
#   -ConfigPath   keeper.json 绝对路径（可选）——给了则按其 targets 清单逐坐标打印对应
#                 工作区 .aiteam/keeper-managed.json 声明文件的【提醒清单】（P2-2 最小形态：
#                 只打印提醒，不自动删除——卸载/移出清单后声明文件残留会让 AI 窗按判定表
#                 误读「已管辖→零哨兵动作」而坐标失守，删除动作须人工核对执行）；不给则
#                 维持纯反注册现状（结尾有提示可补该参数获取清单）
#   -NssmPath     nssm 可执行（缺省按 PATH 探测 `nssm`）
#
# 三动作语义（本脚本承担「卸载」）: stop（未运行/已停=容忍继续）+ remove confirm。
#
# 幂等语义（重复跑零副作用）:
#   服务不存在 → 提示无需清理，退出 0（幂等收敛）
#   服务存在   → stop（容忍未运行）→ remove confirm → 成功退出 0
#
# 退出码: 0=成功（含服务本就不存在的幂等收敛）  1=报错类（前提缺失/stop 后反注册失败）
#
# 前提（五项，任一不满足即报错退出）:
#   ① 范围声明: 本脚本仅覆盖 Windows NSSM 形态；systemd/launchd 等 OS 形态范围外候后续迭代。
#   ② 服务运行账户: NSSM 服务缺省以 LocalSystem 运行——卸载动作本身需管理员令牌；卸载不
#     改文件权限，keeper.json 与工作区按部署账户落下的权限残留须人工另行处置。
#   ③ 路径全绝对化: 本脚本只按服务名反注册，不解析任何路径；重装时照安装脚本口径给绝对路径。
#   ④ 执行端依赖: 卸载后 keeper 不再拉起 headless 回合——在途回合由 keeper 优雅停机迁移
#     queued（安装脚本前提④的执行端依赖面在卸载侧不适用，此处仅提示语义）。
#   ⑤ 部署安全口径: 卸载不减安全面——若同时下线 serve，按 README §8 反注册与回环/token
#     收紧口径一并核对；仅卸 keeper 时 serve 侧安全形态不受影响。
param(
    [string]$ServiceName = 'aiteam-keeper',
    [string]$ConfigPath,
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

# ---- 前提 0: 管理员令牌（NSSM 服务反注册需要管理员权限）----
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "[报错] 请在管理员 PowerShell 中运行（NSSM 服务反注册需要管理员令牌）"
    exit 1
}

# ---- 前提 1: nssm 可用（按 PATH 探测，或 -NssmPath 显式全路径）----
try {
    $nssm = (Get-Command -Name $NssmPath -ErrorAction Stop).Source
} catch {
    Write-Host "[报错] nssm 不可用: $NssmPath（未安装或不在 PATH；可用 -NssmPath 显式给全路径）"
    exit 1
}

# ---- 可选: -ConfigPath 声明文件提醒清单（P2-2 最小形态——置于幂等闸之前，
# ---- 服务在位与否两个出口都能拿到清单；只打印不删除）----
if (-not [string]::IsNullOrWhiteSpace($ConfigPath)) {
    if (-not (Test-Path -LiteralPath $ConfigPath -PathType Leaf)) {
        Write-Host "[报错] -ConfigPath keeper.json 不存在: $ConfigPath"
        exit 1
    }
    try {
        $keeperCfg = Get-Content -LiteralPath $ConfigPath -Raw | ConvertFrom-Json
    } catch {
        Write-Host "[报错] -ConfigPath keeper.json 解析失败: $ConfigPath（$($_.Exception.Message)）"
        exit 1
    }
    Write-Host "[提醒清单] .aiteam/keeper-managed.json 声明文件（只打印不删除——卸载/移出清单后残留会令 AI 窗按判定表误读已管辖）:"
    $listed = 0
    $idx = 0
    foreach ($t in @($keeperCfg.targets)) {
        if ($null -eq $t) { continue }
        if ([string]::IsNullOrWhiteSpace($t.cwd)) {
            Write-Host ("  targets[{0}] cwd 为空，跳过（project={1} column={2} session={3} role={4}）" -f $idx, $t.project, $t.column, $t.session, $t.role)
        } else {
            Write-Host ("  targets[{0}] {1}（project={2} column={3} session={4} role={5}）" -f $idx, (Join-Path $t.cwd '.aiteam\keeper-managed.json'), $t.project, $t.column, $t.session, $t.role)
            $listed++
        }
        $idx++
    }
    if ($listed -eq 0) {
        Write-Host "  keeper.json 无有效坐标（targets 空或全缺 cwd），无声明文件清单"
    } else {
        Write-Host ("  共 {0} 处——存在者须人工核对删除（本脚本不自动删除）" -f $listed)
    }
}

# ---- 幂等闸: 服务不存在=无需清理，幂等收敛退出 0 ----
if (-not (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue)) {
    Write-Host "[跳过] 服务不存在，无需清理: $ServiceName"
    exit 0
}

# ---- 停止（未运行/已停=容忍继续——remove 不依赖 running 态）----
$stopCode = Invoke-Nssm -NssmExe $nssm -Argline ("stop `"$ServiceName`"")
if ($stopCode -ne 0) {
    Write-Host "[跳过] nssm stop 未成功（退出码 $stopCode）——服务可能未运行，继续反注册"
} else {
    Write-Host "[停止] $ServiceName"
}

# ---- 反注册: 命令形对齐 README §8（nssm remove <服务名> confirm）----
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("remove `"$ServiceName`" confirm")
if ($exitCode -ne 0) {
    Write-Host "[报错] nssm remove 失败（退出码 $exitCode）: $ServiceName（服务仍在注册表，核对服务名或服务状态后重试）"
    exit 1
}
Write-Host "[反注册] $ServiceName（服务注册已删，keeper.json/库文件/工作区未触碰）"
if ([string]::IsNullOrWhiteSpace($ConfigPath)) {
    Write-Host "[提示] 各工作区可能残留 .aiteam/keeper-managed.json 声明文件（AI 窗按判定表会读成已管辖）——给 -ConfigPath <keeper.json 绝对路径> 可打印逐坐标提醒清单"
}
exit 0
