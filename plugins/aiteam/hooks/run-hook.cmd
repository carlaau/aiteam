: << 'CMDBLOCK'
@echo off
REM aiteam 插件 hook 跨平台 wrapper（M-60 Phase B T3，M-59 ③——官方 design-plugin
REM run-hook.cmd 活例同款双段单文件：Windows cmd.exe 跑 batch 段（找 Git Bash 执行
REM sh 段），macOS/Linux shell 读 ":" 为 no-op 跳过 heredoc 后直接跑 sh 段。
REM 命令形态=预审 P2-8 默认落笔②（${ZCODE_PLUGIN_ROOT} 展开白名单已核实）。
REM
REM aiteam 二进制探测链（任务书②）：AITEAM_BIN env → ~/.aiteam/aiteam(.exe) → PATH。
REM 身份面=M-60 绑定解析（hook heartbeat/action 显式四参缺省→stdin session_id→
REM serve 绑定表解析，Phase B T1——用户零手编零身份参数）。
REM Usage: run-hook.cmd hook <heartbeat|action> [args...]
REM stdin 宿主 hook input JSON 原样透传给 aiteam（cmd/bash 管道继承）。

set "SCRIPT_DIR=%~dp0"

if defined AITEAM_BIN if exist "%AITEAM_BIN%" (
    "%AITEAM_BIN%" %*
    exit /b %ERRORLEVEL%
)
if exist "%USERPROFILE%\.aiteam\aiteam.exe" (
    "%USERPROFILE%\.aiteam\aiteam.exe" %*
    exit /b %ERRORLEVEL%
)
where aiteam >nul 2>nul
if %ERRORLEVEL% equ 0 (
    aiteam %*
    exit /b %ERRORLEVEL%
)

REM 无 aiteam：exit 0 静默（观测层永不阻塞宿主回合——hook 恒 exit 0 惯例）。
exit /b 0
CMDBLOCK

# sh 段（macOS/Linux/Git Bash）：aiteam 二进制探测链同款。
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd) || exit 0

BIN="${AITEAM_BIN:-}"
if [ -z "$BIN" ] || [ ! -x "$BIN" ]; then
  if [ -x "$HOME/.aiteam/aiteam" ]; then
    BIN="$HOME/.aiteam/aiteam"
  elif command -v aiteam >/dev/null 2>&1; then
    BIN="aiteam"
  else
    exit 0  # 无 aiteam 静默（观测层恒 exit 0）
  fi
fi

exec "$BIN" "$@"
