# build-zcode-cli.ps1 —— ZCode 开源 CLI 构建脚本（无人值守执行端产物来源，b2-spec R5 / research §3.1）
# 作用: 在仓外的 ZCode 源码克隆中构建开源 zcode CLI。产物 zcode.cjs = keeper 命中后 spawn 的
#       headless 执行端二进制（`-p "<任务>" --mode yolo` 回合载体）。
#
# 【前提】
#   1. ZCode 源码克隆位于本仓之外的受控位置——路径经参数或环境变量注入，本脚本零真实路径零硬编码
#   2. 构建链工具在 PATH: Node >= 24.14、pnpm >= 10.33（research §3.1 实测版本线；默认门即此，
#      可用 -MinNodeVersion / -MinPnpmVersion 覆盖，-SkipVersionCheck 跳过核验不推荐）
#   3. 本脚本与 provider 配置无关: 个人 provider 配置（含 key）属执行端启动环境/keeper.json 的事，
#      经环境变量 ZCODE_PERSONAL_PROVIDER_CONFIG_FILE 指受控位置——本脚本零触碰零回显
#
# 【命令链】（脚本自动执行，工作目录=克隆根）
#   pnpm --filter '@zcode/cli...' install
#   pnpm --filter '@zcode/cli...' build
#
# 【产物】
#   <ZCodeRepoDir>\apps\zcode-cli\packages\cli\dist\zcode.cjs
#   构建后存在性断言 + 输出产物绝对路径；重复执行幂等（增量重建）。产物调用方（keeper.json /
#   执行端启动环境）自持路径，本脚本只负责构建与断言。
#
# 【用法】powershell -File scripts/build-zcode-cli.ps1 [-ZCodeRepoDir <ZCode克隆根>]
#          [-MinNodeVersion 24.14.0] [-MinPnpmVersion 10.33.0] [-SkipVersionCheck]
#   -ZCodeRepoDir 缺省 = 环境变量 ZCODE_REPO_DIR；两者皆空即报错退出（零缺省路径）
#   示例（占位形）: powershell -File scripts\build-zcode-cli.ps1 -ZCodeRepoDir <ZCODE_REPO_DIR>
#
# 【纪律声明】
#   1. ZCode 克隆不入仓: 本脚本以 ZCodeRepoDir 变量引用仓外克隆路径，本仓零携带 external 克隆
#      （零 clone / 零复制进仓动作；脚本与文档均不落任何真实克隆路径，示例一律 <ZCODE_REPO_DIR> 占位）
#   2. 个人 provider 配置不入仓零回显: 配置文件（含 key）只以环境变量名
#      ZCODE_PERSONAL_PROVIDER_CONFIG_FILE 形态出现在文档面，变量值与路径实况不进本仓任何文件，
#      本脚本不读不写不回显该配置
#
# 【退出码】 0=构建成功且产物在位
#           1=参数/环境报错（克隆路径缺失或非 ZCode 仓布局 / node、pnpm 缺失或版本不足）
#           2=构建命令失败（install 或 build 非零退出）
#           3=产物存在性断言失败（build 报成功但 zcode.cjs 不在位）
param(
    [string]$ZCodeRepoDir = $env:ZCODE_REPO_DIR,
    [string]$MinNodeVersion = '24.14.0',
    [string]$MinPnpmVersion = '10.33.0',
    [switch]$SkipVersionCheck
)

$ErrorActionPreference = 'Stop'

# ---- 版本比较（语义化三元组，支持 v 前缀）----
function Test-VersionAtLeast([string]$Actual, [string]$Minimum) {
    $a = $Actual.TrimStart('v', 'V').Split('.')
    $m = $Minimum.Split('.')
    for ($i = 0; $i -lt 3; $i++) {
        $ai = 0; $mi = 0
        if ($i -lt $a.Count) { [void][int]::TryParse($a[$i], [ref]$ai) }
        if ($i -lt $m.Count) { [void][int]::TryParse($m[$i], [ref]$mi) }
        if ($ai -gt $mi) { return $true }
        if ($ai -lt $mi) { return $false }
    }
    return $true
}

# ---- 克隆根解析（参数 > 环境变量；皆空=报错，零缺省私有路径）----
if ([string]::IsNullOrWhiteSpace($ZCodeRepoDir)) {
    Write-Host "[报错] 未指定 ZCode 克隆根: 传参 -ZCodeRepoDir <路径> 或设环境变量 ZCODE_REPO_DIR"
    exit 1
}
if (-not (Test-Path -LiteralPath $ZCodeRepoDir)) {
    Write-Host "[报错] ZCode 克隆根不存在: $ZCodeRepoDir"
    exit 1
}
$repoRoot = (Resolve-Path -LiteralPath $ZCodeRepoDir).Path.TrimEnd('\', '/')

# 克隆布局合理性核（防止指错目录后 pnpm 报出难读的错误）
$workspaceDir = Join-Path $repoRoot 'apps/zcode-cli'
if (-not (Test-Path -LiteralPath $workspaceDir)) {
    Write-Host "[报错] 目录不像 ZCode 源码仓（缺 apps/zcode-cli）: $repoRoot"
    exit 1
}

# ---- 前提核: node / pnpm 在 PATH 且版本达线 ----
$nodeCmd = Get-Command node -ErrorAction SilentlyContinue
$pnpmCmd = Get-Command pnpm -ErrorAction SilentlyContinue
if ($null -eq $nodeCmd) { Write-Host "[报错] node 不在 PATH"; exit 1 }
if ($null -eq $pnpmCmd) { Write-Host "[报错] pnpm 不在 PATH"; exit 1 }

$nodeVer = (& node --version).Trim()
$pnpmVer = (& pnpm --version).Trim()
Write-Host "node $nodeVer / pnpm $pnpmVer（前提线: node >= $MinNodeVersion, pnpm >= $MinPnpmVersion）"

if (-not $SkipVersionCheck) {
    if (-not (Test-VersionAtLeast $nodeVer $MinNodeVersion)) {
        Write-Host "[报错] node 版本不足: $nodeVer < $MinNodeVersion（research §3.1 实测线；可用 -MinNodeVersion 覆盖）"
        exit 1
    }
    if (-not (Test-VersionAtLeast $pnpmVer $MinPnpmVersion)) {
        Write-Host "[报错] pnpm 版本不足: $pnpmVer < $MinPnpmVersion（research §3.1 实测线；可用 -MinPnpmVersion 覆盖）"
        exit 1
    }
}

# ---- 构建链（工作目录=克隆根；pnpm --filter 需在 workspace 根执行）----
Push-Location $repoRoot
try {
    Write-Host "[1/2] pnpm --filter '@zcode/cli...' install"
    & pnpm --filter '@zcode/cli...' install
    if ($LASTEXITCODE -ne 0) {
        Write-Host "[报错] install 失败（退出码 $LASTEXITCODE）"
        exit 2
    }

    Write-Host "[2/2] pnpm --filter '@zcode/cli...' build"
    & pnpm --filter '@zcode/cli...' build
    if ($LASTEXITCODE -ne 0) {
        Write-Host "[报错] build 失败（退出码 $LASTEXITCODE）"
        exit 2
    }
}
finally {
    Pop-Location
}

# ---- 产物存在性断言 + 绝对路径输出 ----
$artifact = Join-Path $repoRoot 'apps/zcode-cli/packages/cli/dist/zcode.cjs'
if (-not (Test-Path -LiteralPath $artifact)) {
    Write-Host "[报错] 构建命令报成功但产物不在位: $artifact"
    exit 3
}
$artifactFull = (Resolve-Path -LiteralPath $artifact).Path
$artifactKB = [math]::Round((Get-Item -LiteralPath $artifactFull).Length / 1KB)
Write-Host "[完成] 产物在位: $artifactFull（$artifactKB KB）"
exit 0
