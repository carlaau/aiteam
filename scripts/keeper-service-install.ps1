# keeper-service-install.ps1 —— aiteam keeper 服务安装（Windows NSSM 形态）
# 【已退役 v0.6.1】keeper 服务化已改原生 SCM 动词 aiteam keeper install-service/uninstall-service
# （docs/keeper部署运维.md §三）——本安装脚本不再用于新面，保留理由=失败回滚动线依赖
# （原生安装失败时按本脚本回滚 NSSM 形态），删除候清理族。
# 把 `aiteam keeper`（无人值守执行端编排器）注册为 NSSM 托管的 Windows 服务并启动。
# 服务参数 = keeper --config "<keeper.json 绝对路径>"——命令形对齐 README §8 serve 先例
# （`nssm install aiteam "<安装根>\aiteam.exe" serve`；keeper 版把 serve 换成 keeper + --config）。
#
# 用法（管理员 PowerShell——NSSM 注册服务写注册表需管理员令牌）:
#   powershell -File scripts/keeper-service-install.ps1 -BinPath "<安装根>\aiteam.exe" -ConfigPath "<keeper.json 绝对路径>" [-ServiceName aiteam-keeper] [-NssmPath nssm]
#
# 参数（全参数化，零硬编码路径）:
#   -BinPath      aiteam.exe 绝对路径（必填，须存在；<安装根>=exe 所在目录）
#   -ConfigPath   keeper.json 绝对路径（必填，须存在；脚本内部再强制 Resolve-Path 绝对化）
#   -ServiceName  服务名（缺省 aiteam-keeper=生产将用名惯例；演练/E2E 一律传演练专用名
#                 如 aiteam-keeper-demo，不与生产将用名冲突）
#   -NssmPath     nssm 可执行（缺省按 PATH 探测 `nssm`）
#
# 三动作语义（本脚本承担「安装」）: install + 托管参数 set + 启动（nssm start）。
#   托管参数（NSSM 能力面——README §8 注「日志重定向/崩溃自拉等托管能力更全」）:
#   - AppDirectory = keeper.json 所在目录: 部署配置的家=服务进程缺省工作目录的确定性兜底；
#     各目标工作区 cwd 由 keeper.json command_template 的 {{CWD}} 逐目标传入，不依赖服务级工作目录。
#   - AppStdout/AppStderr 同指 keeper.json 所在目录\keeper-service.log（keeper 自身日志走 stderr，
#     不重定向则服务日志散失）。
#   - AppRotateOnline 1: 在役轮转开关——keeper 常驻不重启期间日志无界增长（NSSM 缺省只在
#     服务重启时轮转）；在线轮转触发还需配字节阈值（nssm set <服务名> AppRotateBytes <字节>，
#     阈值运维自定，本脚本不代设）。
#   - AppExit 2 Exit: 退出码 2=keeper 配置校验失败拒起（CLI 退码 2）——按 NSSM AppExit
#     三动作（Restart=缺省重启并指数退避 / Ignore=不处理 / Exit=停止服务，官方语义
#     nssm.cc/usage）选 Exit：服务整体停在可见 STOPPED 态并留事件日志，避免缺省 Restart
#     以约 4 分钟一次的节奏无限重启持续写 ERROR（Ignore 的 RUNNING 假活态反而掩盖配置错误）。
#
# 幂等语义（重复跑零副作用）:
#   服务不存在 → 注册（install+set）并启动
#   服务已存在 → 报错退出 1（不覆盖不重启——先跑 keeper-service-uninstall.ps1 或改演练专用名）
#
# 退出码: 0=成功（注册并启动）  1=报错类（前提缺失/服务已存在/注册或启动失败）
#
# 前提（五项，任一不满足即报错退出）:
#   ① 范围声明: 本脚本仅覆盖 Windows NSSM 形态；systemd/launchd 等 OS 形态范围外候后续迭代
#     （Linux/macOS 无对应脚本，服务参数同理 = keeper --config <绝对路径>，可手工照搬）。
#   ② 服务运行账户: NSSM 服务缺省以 LocalSystem 运行——keeper.json 与工作区路径的读权限
#     须按实际部署账户核对（换账户: nssm set <服务名> ObjectName <域>\<账户> <密码>）。
#     部署风险: keeper 拉起的无人值守回合为 yolo 档 AI——缺省 LocalSystem(SYSTEM) 等于让
#     自动执行的 AI 以 SYSTEM 权限落在机器上，生产建议换专用最小权限账户运行服务。
#   ③ 路径全绝对化: NSSM 服务账户 profile 下 `~` 解析不可靠——--config 必须显式绝对路径
#     （keeper 自身拒起缺省隐式路径，同口径；本脚本对 BinPath/ConfigPath 均强制绝对化校验）。
#   ④ 执行端依赖: keeper 拉起的 headless 回合依赖 node 在 PATH + provider 配置文件路径
#     （keeper.json 的 provider_config_path 显式给绝对路径，含密钥不入仓）；服务账户的 PATH
#     与交互账户不同，部署后先以演练配置单回合验证执行端可达再上生产。command_template
#     按空白拆分，各 token 不能含空格（keeper 启动即校验首 token 可定位性，定位不到拒起）
#     ——执行端路径含空格需用无空格的启动器。
#   ⑤ 部署安全口径（分形态，同 README §8 keeper 部署段）: 单机部署=serve 监听强制回环
#     （aiteam-config.json listen 改 127.0.0.1:8310）+token 开启；多机团队形态=回环不可用，
#     token 强制开启+网络隔离指引（防火墙把 8310 限制在可信网段）——无人值守 yolo 回合面，
#     serve 不开 token 且全网监听=任何可达发送方可触发 keeper 拉起 AI 回合，务必按形态收紧。
param(
    [string]$BinPath,
    [string]$ConfigPath,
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

# ---- 前提 0: 管理员令牌（NSSM 服务注册需要管理员权限）----
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host "[报错] 请在管理员 PowerShell 中运行（NSSM 服务注册需要管理员令牌）"
    exit 1
}

# ---- 前提 1: nssm 可用（按 PATH 探测，或 -NssmPath 显式全路径）----
try {
    $nssm = (Get-Command -Name $NssmPath -ErrorAction Stop).Source
} catch {
    Write-Host "[报错] nssm 不可用: $NssmPath（未安装或不在 PATH；可用 -NssmPath 显式给全路径）"
    exit 1
}

# ---- 前提 2: 必填参数在位 + BinPath 绝对路径且存在（前提③路径全绝对化的脚本面强制）----
if ([string]::IsNullOrWhiteSpace($BinPath)) {
    Write-Host "[报错] 缺少必填参数 -BinPath <aiteam.exe 绝对路径>（用法见头注释）"
    exit 1
}
if ([string]::IsNullOrWhiteSpace($ConfigPath)) {
    Write-Host "[报错] 缺少必填参数 -ConfigPath <keeper.json 绝对路径>（用法见头注释）"
    exit 1
}
if (-not ([System.IO.Path]::IsPathRooted($BinPath))) {
    Write-Host "[报错] -BinPath 须为绝对路径（服务账户 profile 下相对路径解析不可靠）: $BinPath"
    exit 1
}
if (-not (Test-Path -LiteralPath $BinPath -PathType Leaf)) {
    Write-Host "[报错] aiteam.exe 不存在: $BinPath"
    exit 1
}
$binFull = (Resolve-Path -LiteralPath $BinPath).Path

# ---- 前提 3: ConfigPath 存在并强制绝对化（keeper 自身拒起隐式路径，同口径）----
if (-not (Test-Path -LiteralPath $ConfigPath -PathType Leaf)) {
    Write-Host "[报错] keeper.json 不存在: $ConfigPath"
    exit 1
}
$configFull = (Resolve-Path -LiteralPath $ConfigPath).Path
$configDir = Split-Path -Parent $configFull

# ---- 幂等闸: 服务已存在=报错退出（不覆盖不重启）----
if (Get-Service -Name $ServiceName -ErrorAction SilentlyContinue) {
    Write-Host "[报错] 服务已存在: $ServiceName（先跑 keeper-service-uninstall.ps1 -ServiceName $ServiceName 反注册；演练/E2E 请改用演练专用名如 aiteam-keeper-demo）"
    exit 1
}

# ---- 安装: 命令形对齐 README §8（nssm install <服务名> "<bin>" keeper --config "<keeper.json>"）----
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("install `"$ServiceName`" `"$binFull`" keeper --config `"$configFull`"")
if ($exitCode -ne 0) {
    Write-Host "[报错] nssm install 失败（退出码 $exitCode）: $ServiceName"
    exit 1
}
Write-Host "[安装] $ServiceName = `"$binFull`" keeper --config `"$configFull`""

# ---- 托管参数: AppDirectory=keeper.json 所在目录；日志重定向同目录（set 失败=警告继续，
# ---- 核心注册已成功；可照头注释形态手工补 set）----
$logFile = Join-Path $configDir 'keeper-service.log'
$setFailed = $false
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("set `"$ServiceName`" AppDirectory `"$configDir`"")
if ($exitCode -ne 0) {
    Write-Host "[警告] AppDirectory 设置失败（退出码 $exitCode）——可手工执行: nssm set $ServiceName AppDirectory `"$configDir`""
    $setFailed = $true
}
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("set `"$ServiceName`" AppStdout `"$logFile`"")
if ($exitCode -ne 0) {
    Write-Host "[警告] AppStdout 设置失败（退出码 $exitCode）——可手工执行: nssm set $ServiceName AppStdout `"$logFile`""
    $setFailed = $true
}
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("set `"$ServiceName`" AppStderr `"$logFile`"")
if ($exitCode -ne 0) {
    Write-Host "[警告] AppStderr 设置失败（退出码 $exitCode）——可手工执行: nssm set $ServiceName AppStderr `"$logFile`""
    $setFailed = $true
}

# ---- 在役日志轮转开关（P2-9②: keeper 常驻不重启期间日志无界增长面；缺省 AppRotateOnline 0
# ---- 只在服务重启时轮转。触发还需配字节阈值，运维自定——可手工: nssm set <服务名> AppRotateBytes 10485760）----
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("set `"$ServiceName`" AppRotateOnline 1")
if ($exitCode -ne 0) {
    Write-Host "[警告] AppRotateOnline 设置失败（退出码 $exitCode）——可手工执行: nssm set $ServiceName AppRotateOnline 1（在线轮转触发还需配字节阈值: nssm set $ServiceName AppRotateBytes <字节>）"
    $setFailed = $true
}

# ---- 退出码 2（keeper 配置校验失败拒起）不重启（P2-9③: NSSM 缺省对任意退出码 Restart 并
# ---- 指数退避——配置错误会以约 4 分钟节奏无限重启持续写 ERROR；AppExit 2 Exit 停在可见 STOPPED 态）----
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("set `"$ServiceName`" AppExit 2 Exit")
if ($exitCode -ne 0) {
    Write-Host "[警告] AppExit 设置失败（退出码 $exitCode）——可手工执行: nssm set $ServiceName AppExit 2 Exit"
    $setFailed = $true
}

# ---- 启动（三动作语义收尾: 安装=install+启动）----
$exitCode = Invoke-Nssm -NssmExe $nssm -Argline ("start `"$ServiceName`"")
if ($exitCode -ne 0) {
    Write-Host "[报错] 服务已注册但启动失败（nssm start 退出码 $exitCode）——排障后手工: nssm start $ServiceName（状态: nssm status $ServiceName；日志: $logFile）"
    exit 1
}
Write-Host "[启动] $ServiceName（状态: nssm status $ServiceName；日志: $logFile）"
exit 0
