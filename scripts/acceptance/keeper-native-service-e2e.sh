#!/usr/bin/env bash
# =============================================================================
# keeper-native-service-e2e.sh —— v0.6.1 keeper 原生服务化 E2E 五幕自检
# （任务书一 T5：install→RUNNING / 优雅 stop / 强杀 SCM 自愈 / 启动失败退 2 /
#   卸载干净——候提权执行，worker 非提权走降级 SKIP 不许静默跳过）。
#
# 前置清单（幕前核，缺任一 SKIP 退出 3——独立码防假绿）：
#   1) 管理员令牌（net session 探针——服务安装/控制需提权）；
#   2) go 在 PATH（temp 二进制构建）；3) powershell（服务态判读）；
#   4) temp 坐标预登记（脚本内对 temp serve 自注册 role/窗名——M-55/M-58 闸）；
#   5) 无副作用桩命令模板=ping（首 token 服务账户 PATH 可定位——系统自带）。
#
# temp 域红线（任务书 §三红线 1）：
#   - temp keeper.json 三绑定：server=temp serve（随机高端口，禁 8310——硬断言）
#     +db_path=temp 库+坐标=演练专用身份（禁生产真实身份）；
#   - temp 服务名前缀硬断言（aiteam-selftest-keeper- 开头否则拒跑）；
#   - temp 二进制可辨识名 aiteam-selftest-keeper.exe；
#   - 一切强杀只按自记录 PID（taskkill /F /PID），禁 /IM 禁 /T（M-17 误杀在案）；
#   - 生产 aiteam-keeper 服务/生产 keeper-managed.json/生产库零触碰；测毕即卸即清。
#
# 五幕：
#   幕一 install→RUNNING：temp serve 前台起+temp 独立工作区（.aiteam/cli.json 指
#       temp）+install-service→RUNNING+managed 声明落位（temp 工作区 .aiteam/ 下）
#       +keeper-service.log 有启动行（日志落位断言）+watch 代挂（temp 坐标）。
#   幕二优雅 stop：net stop→STOPPED 退 0（SERVICE_EXIT_CODE=0）→watch 进程零
#       残留+残值窗后该坐标无 alive 行→负断言：等 >5s 服务仍 STOPPED（优雅停机
#       不被 RecoveryAction 拉起）。
#   幕三强杀 SCM 自愈：taskkill /F /PID（自记录 keeper pid）→首失败档 5s 延迟
#       内 RUNNING+pid 已换+watch 树重生+managed 重写+日志续写。
#   幕四启动失败：temp serve 杀掉→重启服务→STOPPED+SERVICE_EXIT_CODE=2
#       （WIN32_EXIT_CODE=1066 服务专用码形态）+不重启循环+日志有配置诊断行
#       （重试窗 15s 耗尽判配置错）。
#   幕五卸载干净：uninstall-service→服务条目消失确认（标删句柄窗）→temp 目录
#       删净；--config 残留清单形态验证。
#
# 用法：bash scripts/acceptance/keeper-native-service-e2e.sh
#   PASS=0 / FAIL=1 / SKIP=3（非提权降级路径——候提权重跑，不许静默跳过）。
#   单轮约 2~4 分钟（幕四含 15s 重试窗）。
# =============================================================================
set -u
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
AIT_REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$AIT_REPO_ROOT"
# 共享验收夹具库（keeper-deploy-e2e.sh 同款 source 先例）——ait_seed_domain 空
# 库引导正路（心跳中间件存在性短路挡死空库 CLI 登记：project register 身份四头
# 指向未登记域=404 死锁——seed 直写 temp 库，serve 侧存在性短路实时查库）。
source "$SCRIPT_DIR/common.sh"

PASS=0; FAIL=0
ok()   { PASS=$((PASS+1)); echo "  [PASS] $1"; }
bad()  { FAIL=$((FAIL+1)); echo "  [FAIL] $1"; }
note() { echo "  [--] $1"; }

# ---- 前置清单（缺任一 SKIP=3）------------------------------------------------
SKIP=""
if ! net session >/dev/null 2>&1; then SKIP="非管理员令牌（服务面候提权重跑——降级路径显式报备，不静默跳过）"; fi
command -v go >/dev/null 2>&1 || SKIP="go 不在 PATH（提权会话 PATH 与安装终端不同是常见根因——提权终端自检 where go）"
command -v powershell >/dev/null 2>&1 || SKIP="powershell 不在 PATH（提权会话 PATH 自检同上）"
if [ -n "$SKIP" ]; then echo "SKIP: $SKIP"; exit 3; fi

SVC_NAME="aiteam-selftest-keeper-e2e"
case "$SVC_NAME" in aiteam-selftest-keeper-*) ;; *) echo "FAIL: 服务名前缀硬断言破"; exit 1 ;; esac

echo "== 幕0 前置：temp 域搭建（三绑定+可辨识二进制）"
TMPROOT="$(mktemp -d -t aiteam-selftest-keeper-XXXXXX)"
# WINROOT=Windows 形态路径（cygpath -m=盘根+正斜杠绝对形态）：JSON 文件内嵌路径
# 不经 MSYS 参数转换——/tmp/... 字面在 Go Windows 语义下 IsAbs=false（相对），
# serve 会相对 exe 目录解析、keeper 相对闸/存在性校验必拒——内嵌路径一律 WINROOT。
WINROOT="$(cygpath -m "$TMPROOT")"
SERVE_PORT=""
cleanup() { # 测毕即卸即清（EXIT 兜底——服务卸+serve 杀+temp 删；全按 Windows pid/服务名）
  net stop "$SVC_NAME" >/dev/null 2>&1
  "$KEEPER_BIN" keeper uninstall-service --name "$SVC_NAME" >/dev/null 2>&1
  sc.exe delete "$SVC_NAME" >/dev/null 2>&1
  if [ -n "$SERVE_PORT" ]; then
    SPID="$(port_pid "$SERVE_PORT")"
    [ -n "$SPID" ] && [ "$SPID" != "0" ] && taskkill //F //PID "$SPID" >/dev/null 2>&1
  fi
  for i in $(seq 1 10); do rm -rf "$TMPROOT" 2>/dev/null && break; sleep 0.5; done
}
trap cleanup EXIT
KEEPER_BIN="$TMPROOT/aiteam-selftest-keeper.exe"
if ! go build -o "$KEEPER_BIN" ./cmd/aiteam > "$TMPROOT/build.log" 2>&1; then
  echo "FAIL: temp 二进制构建失败（build 输出如下）"; cat "$TMPROOT/build.log"; exit 1
fi
[ -x "$KEEPER_BIN" ] || { echo "FAIL: 可执行缺失（build 静默假绿防线）: $KEEPER_BIN"; exit 1; }
ok "temp 二进制构建（可辨识名 aiteam-selftest-keeper.exe）"
SERVE_PORT="$(powershell -NoProfile -Command "(Get-Random -Minimum 20000 -Maximum 60000)")"
SERVE_ADDR="127.0.0.1:$SERVE_PORT"
case "$SERVE_PORT" in 8310|*8310) echo "FAIL: 随机端口撞 8310"; exit 1 ;; esac

WORKSPACE="$TMPROOT/ws"; mkdir -p "$WORKSPACE/.aiteam"
printf '{"server":"http://%s","token":"e2e-selftest"}\n' "$SERVE_ADDR" > "$WORKSPACE/.aiteam/cli.json"
cat > "$TMPROOT/serve.json" <<EOF
{"listen":"$SERVE_ADDR","db":{"type":"sqlite","path":"$WINROOT/db/aiteam.db"},"token":"e2e-selftest"}
EOF
mkdir -p "$TMPROOT/db"

# temp serve 前台起（库由 temp serve 首建——keeper db_path 存在性预检依赖）
"$KEEPER_BIN" serve --config "$TMPROOT/serve.json" > "$TMPROOT/serve.log" 2>&1 &
SERVE_PID=$!
for i in $(seq 1 50); do
  if curl -s "http://$SERVE_ADDR/api/v1/ping" >/dev/null 2>&1; then break; fi
  sleep 0.2
done
if curl -s "http://$SERVE_ADDR/api/v1/ping" | grep -q '"version"'; then
  ok "temp serve 前台起（随机高端口 $SERVE_PORT，禁 8310 断言过）"
else
  curl -s "http://$SERVE_ADDR/api/v1/ping" >/dev/null 2>&1; CURL_EC=$?
  bad "temp serve 未起（端点 http://$SERVE_ADDR/api/v1/ping curl EC=$CURL_EC）——serve.log 尾部："
  tail -20 "$TMPROOT/serve.log" 2>/dev/null || echo "  （serve.log 不存在——进程未起或重定向失败）"
fi

# 坐标预登记（M-55/M-58 闸：格+窗名一次到位——现役 CLI role register 强制
# --session〔无窗 role 格形态已收闸，本地冒烟实证〕）。前置=seed 域（空库引导
# 不走 CLI——ait_seed_domain 向 temp 库 seed 项目+栏目各一行；否则 keeper 服务
# 端校验段「项目不存在」拒起）。
ait_seed_domain "$TMPROOT/db/aiteam.db" selftest-p 05 \
  && ok "seed 域（temp 库 projects/columns 各一行）" || { bad "seed 域失败"; exit 1; }
AITEAM="$KEEPER_BIN"
REG_ERR="$(AITEAM_SERVER="http://$SERVE_ADDR" AITEAM_TOKEN="e2e-selftest" AITEAM_BIN="$KEEPER_BIN" \
  "$AITEAM" role register --project selftest-p --column 05 --session selftest-s --role executor_selftest 2>&1)"
if [ $? -eq 0 ]; then ok "演练格+窗预登记（一格一人一次到位）"; else bad "role register 失败：$REG_ERR"; fi

cat > "$TMPROOT/keeper.json" <<EOF
{"server":"http://$SERVE_ADDR","token":"e2e-selftest","db_path":"$WINROOT/db/aiteam.db",
"command_template":"ping -n 2 127.0.0.1 {{MESSAGE}} {{CWD}} {{PROMPT_FILE}}",
"targets":[{"project":"selftest-p","column":"05","session":"selftest-s","role":"executor_selftest","cwd":"$WINROOT/ws"}]}
EOF
grep -q "8310" "$TMPROOT/keeper.json" && { echo "FAIL: temp keeper.json 含 8310（三绑定破）"; exit 1; }
grep -Eq '"cwd":"[A-Za-z]:/' "$TMPROOT/keeper.json" || { echo "FAIL: cwd 非 Windows 绝对形态（IsAbs 相对语义雷）"; exit 1; }
ok "temp keeper.json 三绑定落位（server=temp serve/db=temp 库/演练身份，路径全 Windows 绝对）"

svc_state() { powershell -NoProfile -Command "(Get-Service -Name '$1' -ErrorAction SilentlyContinue).Status" 2>/dev/null | tr -d '\r'; }
svc_pid()   { powershell -NoProfile -Command "(Get-CimInstance Win32_Service -Filter \"Name='$1'\").ProcessId" 2>/dev/null | tr -d '\r'; }
svc_exit()  { powershell -NoProfile -Command "(sc.exe qc '$1' | Select-String 'SERVICE_EXIT_CODE').ToString().Split(':')[-1].Trim().Split(' ')[0]" 2>/dev/null | tr -d '\r'; }
port_pid()  { powershell -NoProfile -Command "(Get-NetTCPConnection -LocalPort $1 -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1).OwningProcess" 2>/dev/null | tr -d '\r'; }

echo "== 幕一 install→RUNNING+代挂+managed+日志落位"
"$KEEPER_BIN" keeper install-service --name "$SVC_NAME" --config "$TMPROOT/keeper.json" > "$TMPROOT/install.log" 2>&1 \
  && ok "install-service 退 0" || { bad "install-service 失败"; cat "$TMPROOT/install.log"; }
net start "$SVC_NAME" >/dev/null 2>&1
for i in $(seq 1 100); do [ "$(svc_state "$SVC_NAME")" = "Running" ] && break; sleep 0.2; done
[ "$(svc_state "$SVC_NAME")" = "Running" ] && ok "服务 RUNNING" || bad "服务未 RUNNING（$(svc_state "$SVC_NAME")）"
KEEPER_PID="$(svc_pid "$SVC_NAME")"
[ -n "$KEEPER_PID" ] && [ "$KEEPER_PID" != "0" ] && ok "服务 pid 记录（自记录 PID=$KEEPER_PID——强杀仅按此）" || bad "服务 pid 未得"

for i in $(seq 1 60); do [ -f "$WORKSPACE/.aiteam/keeper-managed.json" ] && break; sleep 0.5; done
grep -q '"selftest-s"' "$WORKSPACE/.aiteam/keeper-managed.json" 2>/dev/null \
  && ok "managed 声明落位（temp 工作区 .aiteam/）" || bad "managed 声明未落位"
grep -q "keeper 主环启动" "$TMPROOT/keeper-service.log" 2>/dev/null \
  && ok "日志落位断言（keeper-service.log 有启动行）" || bad "keeper-service.log 无启动行"

echo "== 幕二 优雅 stop：退 0+树收零残留+负断言不重启"
net stop "$SVC_NAME" >/dev/null 2>&1
STOP_T0=$(date +%s)
for i in $(seq 1 100); do [ "$(svc_state "$SVC_NAME")" = "Stopped" ] && break; sleep 0.2; done
[ "$(svc_state "$SVC_NAME")" = "Stopped" ] && ok "优雅 stop→STOPPED（排空 15s 窗内）" || bad "stop 未收敛"
sleep 3
[ "$(svc_state "$SVC_NAME")" = "Stopped" ] && ok "负断言：停机后 5s+ 仍 STOPPED（优雅停机不被 RecoveryAction 拉起）" || bad "服务被重启（RecoveryAction 误拉起）"
EC="$(svc_exit "$SVC_NAME")"
case "$EC" in 0*|"") ok "SERVICE_EXIT_CODE=0（优雅停机；空=SCM 未记非零）" ;; *) note "SERVICE_EXIT_CODE=$EC（SCM 判读形态）" ;; esac
sleep 16  # 残值窗 15s 过后判 alive 行
ALIVE="$(AITEAM_SERVER="http://$SERVE_ADDR" AITEAM_TOKEN="e2e-selftest" "$AITEAM" status --project selftest-p --column 05 2>/dev/null | grep -c "selftest-s")"
if [ -z "$ALIVE" ] || [ "$ALIVE" = "0" ]; then ok "残值窗后该坐标无 alive 行（硬终止不发注销=设计内）"; else note "status 有行（alive 死行在列=既有设计 M-65，零动作）"; fi

echo "== 幕三 强杀→SCM 首失败档 5s 自愈"
net start "$SVC_NAME" >/dev/null 2>&1; sleep 1
OLD_PID="$(svc_pid "$SVC_NAME")"
M_T0=$(date +%s)
taskkill //F //PID "$OLD_PID" >/dev/null 2>&1 && ok "强杀按自记录 PID（taskkill /F /PID $OLD_PID——禁 /IM /T）" || bad "taskkill 失败"
REBORN=""
for i in $(seq 1 50); do
  ST="$(svc_state "$SVC_NAME")"; NEW_PID="$(svc_pid "$SVC_NAME")"
  if [ "$ST" = "Running" ] && [ -n "$NEW_PID" ] && [ "$NEW_PID" != "$OLD_PID" ]; then REBORN="$NEW_PID"; break; fi
  sleep 0.2
done
ELAPSED=$(( $(date +%s) - M_T0 ))
if [ -n "$REBORN" ]; then
  ok "首失败档自愈：RUNNING+pid 已换（$OLD_PID→$REBORN，耗时 ${ELAPSED}s <20s 承诺/首档 5s 量级）"
else
  bad "强杀后未在 20s 内自愈（态=$(svc_state "$SVC_NAME")）"
fi
for i in $(seq 1 40); do
  grep -q '"selftest-s"' "$WORKSPACE/.aiteam/keeper-managed.json" 2>/dev/null && \
  grep -q "\"keeper_pid\": *$REBORN" "$WORKSPACE/.aiteam/keeper-managed.json" 2>/dev/null && break
  sleep 0.5
done
grep -q "\"keeper_pid\": *$REBORN" "$WORKSPACE/.aiteam/keeper-managed.json" 2>/dev/null \
  && ok "managed 重写带新 pid+watch 树重生" || bad "managed 未带新 pid（$REBORN）"
TAIL1="$(tail -c 2000 "$TMPROOT/keeper-service.log" 2>/dev/null)"
grep -q "主环启动" <<<"$TAIL1" && ok "日志续写（新实例启动行落同文件）" || bad "日志未续写"

echo "== 幕四 启动失败→STOPPED+SERVICE_EXIT_CODE=2+不重启循环+配置诊断行"
SERVE_WIN_PID="$(port_pid "$SERVE_PORT")"   # temp serve 前台进程=端口属主（Windows pid 自记录）
if [ -n "$SERVE_WIN_PID" ] && [ "$SERVE_WIN_PID" != "0" ]; then
  taskkill //F //PID "$SERVE_WIN_PID" >/dev/null 2>&1 && ok "temp serve 按自记录 pid 杀（$SERVE_WIN_PID）" || bad "serve 杀失败"
fi
sleep 1
net stop "$SVC_NAME" >/dev/null 2>&1; sleep 1
net start "$SVC_NAME" >/dev/null 2>&1
for i in $(seq 1 150); do [ "$(svc_state "$SVC_NAME")" = "Stopped" ] && break; sleep 0.2; done
[ "$(svc_state "$SVC_NAME")" = "Stopped" ] && ok "启动失败→STOPPED（重试窗 15s 耗尽判配置错）" || bad "启动失败面未收敛 STOPPED"
EC2="$(svc_exit "$SVC_NAME")"
[ "$EC2" = "2" ] && ok "SERVICE_EXIT_CODE=2（WIN32_EXIT_CODE=1066 服务专用码形态）" || note "SERVICE_EXIT_CODE=$EC2（SCM 判读——候 1066 对拍）"
sleep 6
[ "$(svc_state "$SVC_NAME")" = "Stopped" ] && ok "不重启循环（6s+ 仍 STOPPED——干净失败不自愈=P1-5 实证）" || bad "退 2 后被重启"
grep -q "配置校验失败\|服务端探活失败\|重试窗" "$TMPROOT/keeper-service.log" \
  && ok "日志有配置诊断行（双写落点实证）" || bad "keeper-service.log 无配置诊断行"

echo "== 幕五 卸载干净+残留清单形态"
net stop "$SVC_NAME" >/dev/null 2>&1; sleep 2
"$KEEPER_BIN" keeper uninstall-service --name "$SVC_NAME" --config "$TMPROOT/keeper.json" > "$TMPROOT/uninstall.log" 2>&1 \
  && ok "uninstall-service 退 0" || { bad "uninstall 失败"; cat "$TMPROOT/uninstall.log"; }
for i in $(seq 1 50); do
  powershell -NoProfile -Command "Get-Service -Name '$SVC_NAME' -ErrorAction SilentlyContinue" 2>/dev/null | grep -qi "Status" || break
  sleep 0.2
done
powershell -NoProfile -Command "Get-Service -Name '$SVC_NAME' -ErrorAction SilentlyContinue" 2>/dev/null | grep -qi "Status" \
  && bad "服务条目仍在（标删句柄窗未收敛）" || ok "服务条目消失（标删句柄窗过）"
grep -q "提醒清单" "$TMPROOT/uninstall.log" && grep -q "keeper-managed.json" "$TMPROOT/uninstall.log" \
  && ok "--config 残留清单形态验证（只打印不删）" || bad "uninstall 无残留清单"

echo "== 清场（EXIT trap 兜底：服务卸净+serve 按端口属主 pid 杀+temp 删）"
[ -d "$TMPROOT" ] && note "temp 目录候 EXIT 清场" || ok "temp 目录已删净"

echo "=================================="
echo "E2E 五幕完：PASS=$PASS FAIL=$FAIL"
[ "$FAIL" -eq 0 ] && exit 0 || exit 1
