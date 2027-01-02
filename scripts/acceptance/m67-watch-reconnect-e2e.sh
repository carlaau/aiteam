#!/usr/bin/env bash
# =============================================================================
# m67-watch-reconnect-e2e.sh —— M-67 watch 断线自愈+exit 7 真机验收五幕（v0.6.2）
#
# 任务书 task-m67-watch-reconnect.md §二 T3「真机验收五幕」（temp 域）自动化：
#   幕① 窗内自愈：断线（停 serve）≤ 自愈窗 → watch 退避重连零语义退出继续侦，
#        恢复后命中正常送达；stderr 断线/恢复两行横幅。
#   幕② 超窗自证退出：env 缩短窗 → 停 serve 超窗 → exit 7 + stderr 语义句
#        （码字面/管辖分叉在前/无 --force）；复启 serve 后 status 该坐标无 alive 行
#        （死行在列=设计内——del 在 serve 不可达时发不出）。
#   幕③ 甲案归属：原进程失联超 15s（行 dead）→ 补挂者注册=死行换代新 id →
#        原进程重连恢复后 poll 旧 id 得 404 → 退 4 让位（stderr 退位自诊断）。
#   幕④ 清场断言：本脚本一切 CLI 调用显式 --server（temp 地址）+temp 端口 ≠8310
#        显式断言+按自记录 PID 清场核无残留+TCP 连接表零 :8310（生产零触碰）。
#   幕⑤ keeper 管辖态：前台 temp keeper+temp serve+env 缩短 → 子哨兵退 7 →
#        keeper 日志现 7 分支行（Warn+等下轮 tick 重挂）→ 复启后下轮 tick 重挂
#        （对家主形态——T2c 单测之外的真机闭环）。
#
# 红线（任务书 §五）：temp serve 随机高位端口+显式断言 ≠8310；temp 库 config 内
# 写绝对路径（Windows 盘符形态，cygpath -m——serve 按 exe 目录解析相对 db.path，
# 库落错位=复启空库）停启复用同一库；演练专用身份四参（禁真实身份）；强杀只按
# 自记录 PID（kill -9 $pid，禁 taskkill /IM /T）；生产 serve 8310 零触碰。
#
# 用法：bash scripts/acceptance/m67-watch-reconnect-e2e.sh（Git Bash；Linux bash 同理）
# 依赖：common.sh 脚手（pass/fail/summary/ait_ensure_bin/ai_cli/ai_send/ait_seed_domain）
# =============================================================================
cd "$(dirname "$0")/../.." || exit 1
AIT_REPO_ROOT="$PWD" # ait_seed_domain 的 go -C 依赖解析根（module root）

# shellcheck source=common.sh
source scripts/acceptance/common.sh

set -u

# ---- 演练专用身份四参（红线：禁本仓与对家真实身份）+ 域常量 -------------------
M67_PROJ="m67e2e"
M67_COL="99"
M67_ROLE_W1="executor_m67w1"        # 被值守信箱格（watch 目标）
M67_SESS_A="m67e2e-a"          # 原进程窗名（哨兵坐标 session 维——补挂者同坐标同身份）
M67_ROLE_SND="executor_m67snd"  # 发消息方格（controller 格已被引导窗绑定——一格一人，snd 用专属格）
M67_SESS_SND="m67e2e-snd"      # 发消息窗名
M67_CTL_SESS="m67e2e-ctl"      # controller 引导窗名（M-55 空栏首建豁免链）
M67_HEAL="8s"                  # 幕②⑤ 缩短窗（行内 env 形态，勿写 profile）
M67_PORT=8310                  # 生产端口（只读对照断言用，绝不触碰）

M67_TMP=""
M67_WATCH_PIDS=()
M67_KEEPER_PID=""

m67_cleanup() {
  local p
  for p in "${M67_WATCH_PIDS[@]:-}"; do
    [ -n "$p" ] && kill -9 "$p" 2>/dev/null || true
  done
  # keeper 按自记录 PID 强杀；其 watch 子哨兵 PID 从 keeper 日志记录（M67_SUB_PIDS）。
  [ -n "$M67_KEEPER_PID" ] && kill -9 "$M67_KEEPER_PID" 2>/dev/null || true
  for p in "${M67_SUB_PIDS[@]:-}"; do
    [ -n "$p" ] && kill -9 "$p" 2>/dev/null || true
  done
  [ -n "$M67_SERVE_PID" ] && kill -9 "$M67_SERVE_PID" 2>/dev/null || true
  [ -n "$M67_TMP" ] && rm -rf "$M67_TMP" 2>/dev/null || true
  ait_cleanup
}
trap 'm67_cleanup' EXIT
trap 'exit 130' INT TERM

# ---- 自管 serve 生命周期（common.sh stop_server 删临时目录——本脚本需要
# 「停而不删+复启同一库」，故库与目录自管；start 面复用 ait_ensure_bin/端口探测）----
M67_SERVE_PID=""
M67_PORT_NUM=""
M67_URL=""

m67_serve_start() {
  local attempt=0 port
  while [ "$attempt" -lt 5 ]; do
    attempt=$((attempt + 1))
    # 断线自愈幕=serve 重启回同地址：首启随机高位端口；复启（M67_PORT_NUM 非空）
    # 恒用首次端口——真实场景 serve 重启=同端口同库，watch 的 --server 才能重连回。
    if [ -n "$M67_PORT_NUM" ]; then port="$M67_PORT_NUM"; else port=$((RANDOM % 15000 + 40000)); fi # 随机高位段（common.sh 同段策略）
    if ait_port_taken "$port"; then
      if [ "$port" = "$M67_PORT_NUM" ]; then
        sleep 0.5 # 复启撞残留监听=上实例未死透，等待释放重试（同端口是幕语义硬要求）
        continue
      else
        continue
      fi
    fi
    printf '{"listen":"127.0.0.1:%s","db":{"type":"sqlite","path":"%s"}}\n' \
      "$port" "$M67_DB_WIN" > "$M67_TMP/config.json"
    ( cd "$M67_TMP" && exec "$AIT_BIN" serve --config config.json ) \
      > "$M67_TMP/serve-$port.log" 2>&1 &
    M67_SERVE_PID=$!
    M67_PORT_NUM=$port
    M67_URL="http://127.0.0.1:$port"
    local deadline=$((SECONDS + 20))
    while ! curl -fsS -o /dev/null "$M67_URL/api/v1/ping" 2>/dev/null; do
      if ! kill -0 "$M67_SERVE_PID" 2>/dev/null; then break; fi
      if [ "$SECONDS" -ge "$deadline" ]; then break; fi
      sleep 0.2
    done
    if curl -fsS -o /dev/null "$M67_URL/api/v1/ping" 2>/dev/null; then
      AIT_ALL_PIDS+=("$M67_SERVE_PID")
      echo "OK: temp serve 就绪 $M67_URL (pid=$M67_SERVE_PID)"
      return 0
    fi
    kill -9 "$M67_SERVE_PID" 2>/dev/null || true
    M67_SERVE_PID=""
  done
  echo "FAIL: temp serve 起动重试耗尽" >&2
  return 1
}

# m67_serve_stop_keep_dir 停 serve 保留目录与库（复启同一库）；等进程真死
# （Windows 文件句柄释放——common.sh ait_wait_gone 同理由）。
m67_serve_stop_keep_dir() {
  [ -n "$M67_SERVE_PID" ] || return 0
  local pid="$M67_SERVE_PID"
  kill -9 "$pid" 2>/dev/null || true # 强杀只按自记录 PID（红线：禁 taskkill /IM /T）
  local deadline=$((SECONDS + 10))
  while kill -0 "$pid" 2>/dev/null; do
    [ "$SECONDS" -ge "$deadline" ] && break
    sleep 0.2
  done
  M67_SERVE_PID=""
}

# m67_watch_bg <heal窗值> <session> <role> <out.log> <err.log> [extra args...]
# 行内 env 形态挂 watch（任务书 A4-5：测试缩短窗用行内形态不写 profile）。
# 命令行保持单行——幕④静态审计按「$AIT_BIN 调用行必含 --server」逐行过检。
# 幕①③用长窗（600s：断线幕中原进程须活到恢复/让位）；幕②⑤用缩短窗验超窗退 7。
# 退出码经 M67_LAST_PID 传主 shell（wait 只对主 shell 子进程有效——命令替换
# subshell 内的后台 pid 在主 shell wait 必 127，v1c 幕形同理不用命令替换包挂载）。
M67_LAST_PID=""
m67_watch_bg() {
  local heal="$1" sess="$2" role="$3" out="$4" err="$5"
  shift 5
  AITEAM_WATCH_HEAL_WINDOW="$heal" "$AIT_BIN" watch --server "$M67_URL" --project "$M67_PROJ" --column "$M67_COL" --session "$sess" --role "$role" "$@" > "$out" 2> "$err" &
  M67_LAST_PID=$!
  M67_WATCH_PIDS+=("$M67_LAST_PID")
}

# m67_wait_rc <pid> <期望退出码> <超时秒> —— 轮询等待后台 watch 退出并核退出码。
m67_wait_rc() {
  local pid="$1" want="$2" timeout="$3" rc=""
  local deadline=$((SECONDS + timeout))
  while :; do
    if ! kill -0 "$pid" 2>/dev/null; then
      wait "$pid" 2>/dev/null; rc=$?
      [ "$rc" -eq "$want" ] && return 0
      echo "  检测: watch(pid=$pid) 退出码=$rc 期望=$want" >&2
      return 1
    fi
    [ "$SECONDS" -ge "$deadline" ] && { echo "  检测: watch(pid=$pid) ${timeout}s 未退出" >&2; return 1; }
    sleep 0.5
  done
}

# check_sentinel_w1 <alive|dead*|none> —— status --global 观测 w1 信箱哨兵三态
# （v1c-sentinel-kill.sh check_sentinel 同款形态+M-63 evidence 后缀扩展：v0.6 起
# 三态渲染带查岗证据后缀——alive(verified)/alive(residual)/dead*(degraded)——
# 断言按前缀匹配核心三态字面，证据后缀不入选断言面；观测身份=发送方窗）。
check_sentinel_w1() {
  local expect="$1" out line got
  out="$(ai_cli "$M67_URL" "$M67_PROJ" "$M67_COL" "$M67_SESS_SND" "$M67_ROLE_SND" status --global 2>/dev/null)" \
    || { echo "  检测: status --global 命令失败" >&2; return 1; }
  line="$(grep "^${M67_PROJ}  ${M67_COL}  ${M67_ROLE_W1}  " <<<"$out" | head -1)"
  [ -z "$line" ] && { echo "  检测: 信箱行未出现（proj=$M67_PROJ col=$M67_COL role=$M67_ROLE_W1；status 输出: $(head -3 <<<"$out")）" >&2; return 1; }
  got="$(tr -s ' ' '\t' <<<"$line" | cut -f6)"
  # 前缀匹配：核心三态字面（alive/dead*/none）+可选 evidence 后缀 ((verified)/
  # (degraded)/(residual)——v0.6-M63 查岗证据渲染，不入选断言面）。
  case "$got" in
    "sentinel=$expect"*) return 0 ;;
    *)
      echo "  检测: got=$got 期望 sentinel=$expect（行: $line）" >&2
      return 1
      ;;
  esac
}

wait_sentinel_w1() {
  local expect="$1" timeout="$2"
  local deadline=$((SECONDS + timeout))
  while :; do
    check_sentinel_w1 "$expect" && return 0
    [ "$SECONDS" -ge "$deadline" ] && return 1
    sleep 1
  done
}

# =============================================================================
echo "==> [幕〇] temp 域搭建（build/seed/身份预登记/生产端口零触碰断言）"
# =============================================================================
ait_ensure_bin || { fail "被测二进制构建失败"; summary; exit 1; }

M67_TMP="$(mktemp -d "${TMPDIR:-/tmp}/m67-e2e.XXXXXX")" || { fail "mktemp 失败"; summary; exit 1; }
# 红线：temp 库 config 内写绝对路径（Windows 盘符形态——serve 按 exe 目录解析
# 相对 db.path，库落错位=复启空库；Git Bash /tmp 不被原生 Go 认作绝对路径）。
M67_DB_WIN="$(cygpath -m "$M67_TMP/m67-e2e.db" 2>/dev/null || echo "$M67_TMP/m67-e2e.db")"

m67_serve_start || { fail "temp serve 起动失败"; summary; exit 1; }

# 幕④断言前置记录：temp 端口显式 ≠8310（红线）。
if [ "$M67_PORT_NUM" -eq "$M67_PORT" ]; then
  fail "temp serve 端口撞生产 8310（红线违例）"
else
  pass "temp serve 端口 $M67_PORT_NUM ≠ 生产 $M67_PORT（红线：生产 8310 零触碰）"
fi

# seed 夹具域（项目+栏目直插——空库 CLI 引导死锁既有裁定）+身份预登记链
# （M-55 空栏 controller 首建豁免 → 总控给 w1/snd 格+窗登记）。role register 是
# 动词组命令（aiteam role register …）——ai_cli 封装面把 --server 拼动词位前会
# 错位，故预登记用直调形态（直调行含 --server，入幕④审计面）。
ait_seed_domain "$M67_DB_WIN" "$M67_PROJ" "$M67_COL" || fail "seed 夹具域失败"
"$AIT_BIN" role register --server "$M67_URL" --project "$M67_PROJ" --column "$M67_COL" --session "$M67_CTL_SESS" --role controller >/dev/null 2>&1 \
  && pass "controller 格+窗预登记（空栏首建豁免链）" || fail "controller 预登记失败"
"$AIT_BIN" role register --server "$M67_URL" --project "$M67_PROJ" --column "$M67_COL" --session "$M67_CTL_SESS" --role controller --role "$M67_ROLE_W1" --session "$M67_SESS_A" >/dev/null 2>&1 \
  && pass "w1 格+窗预登记（$M67_SESS_A）" || fail "w1 格预登记失败"
"$AIT_BIN" role register --server "$M67_URL" --project "$M67_PROJ" --column "$M67_COL" --session "$M67_CTL_SESS" --role controller --role "$M67_ROLE_SND" --session "$M67_SESS_SND" >/dev/null 2>&1 \
  && pass "snd 格+窗预登记" || fail "snd 格预登记失败"

# =============================================================================
echo "==> [幕①] 窗内自愈：停 serve→复启（同一库）→watch 自愈恢复后命中送达"
# =============================================================================
# 信箱位点行先行落（w1 身份 poll 空拉一次——v1c「位点先行落行」同款前置：信箱行
# 渲染依赖位点行存在，防 wait 观测期信箱行缺失假阴）。
ai_cli "$M67_URL" "$M67_PROJ" "$M67_COL" "$M67_SESS_A" "$M67_ROLE_W1" poll --limit 1 >/dev/null 2>&1 || true
# 幕①用长窗（600s：断线幕中原进程须活到恢复命中——窗值语义见 m67_watch_bg 注）。
m67_watch_bg 600s "$M67_SESS_A" "$M67_ROLE_W1" "$M67_TMP/a1.out" "$M67_TMP/a1.err"
A_ID="$M67_LAST_PID"
if wait_sentinel_w1 "alive" 10; then
  pass "幕①：watch 注册成功（status sentinel=alive）"
else
  fail "幕①：watch 未注册成功（sentinel 未 alive）"
fi

# 断线：强杀 temp serve（按自记录 PID）→ 断线窗 6s（watch poll 间隔 5s——窗必
# 横跨至少一个 poll 时刻，防断线从轮询间隙滑过）→ 复启同一库 → 立即发消息 → 自愈。
m67_serve_stop_keep_dir
sleep 6
m67_serve_start || { fail "幕①：serve 复启失败"; summary; exit 1; }
ai_send "$M67_URL" "$M67_PROJ" "$M67_COL" "$M67_SESS_SND" "$M67_ROLE_SND" \
  --to-role "$M67_ROLE_W1" --level important \
  --body "m67 幕① 断线期消息（复启后送达自愈闭环验证）" >/dev/null 2>&1 \
  && pass "幕①：断线期消息已发（serve 复启后落库）" || fail "幕①：send 失败"

if m67_wait_rc "$A_ID" 0 30; then
  pass "幕①：watch 窗内自愈零语义退出后命中退 0"
else
  fail "幕①：watch 未在窗内恢复命中（退出码非 0 或超时）"
fi
grep -q "HIT seq=" "$M67_TMP/a1.out" \
  && pass "幕①：命中输出面正常（HIT 行送达——断线期消息零丢失）" \
  || fail "幕①：stdout 无 HIT 行"
grep -q "serve 不可用——重连中" "$M67_TMP/a1.err" \
  && pass "幕①：stderr 断线首行横幅" || fail "幕①：stderr 缺断线首行"
grep -q "serve 已恢复（断线 " "$M67_TMP/a1.err" \
  && pass "幕①：stderr 恢复横幅（断线 Ns/重试 M 次）" || fail "幕①：stderr 缺恢复横幅"

# 幕毕 ack 清账（位点式：999=本栏全账已读）：防积压消息把后续幕的 watch/子哨兵
# 首探即命中杀死（哨兵命中即退=下幕哨兵起跑即被残留 seq 命中——M-66 形态）。
ai_cli "$M67_URL" "$M67_PROJ" "$M67_COL" "$M67_SESS_A" "$M67_ROLE_W1" ack --seq 999 >/dev/null 2>&1 \
  && pass "幕①：消费清账（w1 格位点推进，后续幕哨兵空轮前提就位）" \
  || fail "幕①：ack 清账失败"

# =============================================================================
echo "==> [幕②] 超窗自证退出：env 缩短窗 8s→停 serve 超窗→exit 7→复启 status 无 alive 行"
# =============================================================================
m67_watch_bg "$M67_HEAL" "$M67_SESS_A" "$M67_ROLE_W1" "$M67_TMP/b2.out" "$M67_TMP/b2.err"
B_ID="$M67_LAST_PID"
if wait_sentinel_w1 "alive" 10; then
  pass "幕②：watch 注册成功（前幕死行在列不阻注册——无活哨兵分支即换代）"
else
  fail "幕②：watch 未注册成功"
fi

m67_serve_stop_keep_dir
# 断线超窗（8s 窗+退避封顶 5s——P3-6 断言余量：45s 等待窗防慢机误报）。
if m67_wait_rc "$B_ID" 7 45; then
  pass "幕②：自愈窗耗尽退 7（新语义退出码）"
else
  fail "幕②：watch 未在超窗后退 7"
fi
grep -q "exit 7=serve 不可用自愈窗耗尽" "$M67_TMP/b2.err" \
  && pass "幕②：stderr 语义句含码字面" || fail "幕②：stderr 缺 exit 7 码字面"
grep -q "已入 keeper 管辖：零动作，keeper 下轮 tick 自动补挂" "$M67_TMP/b2.err" \
  && pass "幕②：管辖分叉在前（前半句）" || fail "幕②：stderr 缺管辖分叉句"
grep -q "未管辖坐标：先探活 serve，可达再重挂一次" "$M67_TMP/b2.err" \
  && pass "幕②：未管辖处置句（后半句）" || fail "幕②：stderr 缺未管辖处置句"
if grep -q '\-\-force' "$M67_TMP/b2.err"; then
  fail "幕②：stderr 语义句不应含 --force（裁定 d）"
else
  pass "幕②：语义句无 --force"
fi

# 复启 serve（同一库）→ 死行在列（sentinel=dead*——del 在 serve 不可达时发不出，
# 既有设计）；「无 alive 行」= 该坐标无活哨兵（dead 残值行属死行在列非 alive）。
m67_serve_start || { fail "幕②：serve 复启失败"; summary; exit 1; }
if check_sentinel_w1 "dead*"; then
  pass "幕②：复启后该坐标无 alive 行（sentinel=dead*——死行在列=设计内）"
else
  check_sentinel_w1 "alive" && fail "幕②：复启后仍见 alive 行（退 7 前注销未发/被复活——违验收②）" \
    || fail "幕②：复启后未见 dead* 死行（断言形态见上）"
fi

# =============================================================================
echo "==> [幕③] 甲案归属：原进程失联>15s（行 dead）→补挂者死行换代→原进程恢复退 4 让位"
# =============================================================================
m67_watch_bg 600s "$M67_SESS_A" "$M67_ROLE_W1" "$M67_TMP/c3.out" "$M67_TMP/c3.err"
C_ID="$M67_LAST_PID"
if wait_sentinel_w1 "alive" 10; then
  pass "幕③：原进程注册成功（sentinel=alive）"
else
  fail "幕③：原进程未注册成功"
fi

m67_serve_stop_keep_dir
sleep 16 # 失联超失活阈值 15s（行 dead——重连窗内原哨兵视同不在岗）
m67_serve_start || { fail "幕③：serve 复启失败"; summary; exit 1; }

# 补挂者同坐标同身份注册（真机形态：AI 重挂/keeper 代挂同款）→ 无活哨兵分支
# =TakeoverSentinel 死行换代（新 id 不继承）。
m67_watch_bg 600s "$M67_SESS_A" "$M67_ROLE_W1" "$M67_TMP/d3.out" "$M67_TMP/d3.err"
D_ID="$M67_LAST_PID"
sleep 2 # 补挂者注册+首轮 poll 落位（M-53 时序前提外——死行必换代）

# 原进程恢复（serve 已复启，其重连循环下一拍 poll 旧 id）→ 404+holder → 退 4 让位。
if m67_wait_rc "$C_ID" 4 30; then
  pass "幕③：原进程重连后 poll 旧 id 得 404 退 4 让位"
else
  fail "幕③：原进程未退 4（甲案归属破防——旧 id 仍可 poll=同 id 并存）"
fi
grep -q "哨兵已被后续挂载顶替" "$M67_TMP/c3.err" \
  && pass "幕③：原进程 stderr 退位自诊断（顶替指认）" || fail "幕③：stderr 缺退位自诊断"
grep -q "已让位给后继哨兵（force 接管或死行换代）" "$M67_TMP/c3.err" \
  && pass "幕③：退位尾句=双态改述（B4）" || fail "幕③：退位尾句失配"
grep -q "现持有者=" "$M67_TMP/c3.err" \
  && pass "幕③：holder 诊断在位（后继行活时附）" || fail "幕③：缺现持有者诊断"

# 收尾：杀补挂者（按自记录 PID）。
kill -9 "$D_ID" 2>/dev/null || true

# =============================================================================
echo "==> [幕④] 清场断言：显式 --server 面自证+按 PID 清场核无残留+TCP 零 :8310"
# =============================================================================
# 显式 --server 面自证（脚本源静态审计）：一切 CLI 命令「$AIT_BIN <五命令族>」直接
# 调用行必含 --server（幕④红线：漏传会走 cli.json 缺省链=生产 8310）；ai_cli/ai_send
# 封装内部恒拼 --server（common.sh，不在本审计面重复）；serve/keeper 非五命令族
# （连接参数走 --config，服务地址在 config/keeper.json 内），不入审计面。
M67_CMD_RE='"\$AIT_BIN" (watch|send|status|poll|ack|role|history|recall|project|column|session|audit|progress|init|backup|config)'
M67_SERVERLESS="$(grep -E "$M67_CMD_RE" "$0" | grep -vc -- '--server' || true)"
M67_TOTAL_DIRECT="$(grep -cE "$M67_CMD_RE" "$0" || true)"
if [ "${M67_SERVERLESS:-1}" -eq 0 ]; then
  pass "幕④：脚本内 $M67_TOTAL_DIRECT 处 CLI 直调全显式 --server（ai_cli/ai_send 封装面由 common.sh 恒带；serve/keeper 走 --config 面不入审计）"
else
  fail "幕④：脚本内存在不带 --server 的 CLI 直调（$M67_SERVERLESS 处）"
fi

# kill -9 收尾自记录 watch PID（幕①②③ watch 已自然退出/强杀）——核全消失
# （Windows TerminateProcess 后 kill -0 假阳窗——等消失循环 3s）。
for p in "${M67_WATCH_PIDS[@]:-}"; do
  [ -n "$p" ] && kill -9 "$p" 2>/dev/null || true
done
M67_GONE_DEADLINE=$((SECONDS + 3))
while :; do
  M67_LEAK=0
  for p in "${M67_WATCH_PIDS[@]:-}"; do
    if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then M67_LEAK=$((M67_LEAK + 1)); fi
  done
  [ "$M67_LEAK" -eq 0 ] && break
  [ "$SECONDS" -ge "$M67_GONE_DEADLINE" ] && break
  sleep 0.3
done
[ "$M67_LEAK" -eq 0 ] \
  && pass "幕④：自记录 watch PID 全部清场（零残留）" \
  || fail "幕④：仍有 $M67_LEAK 个 watch 进程残留"

# TCP 连接表 :8310 零本脚本连接（生产零触碰——本机生产 serve 若在跑属正常监听，
# 断言口径=自记录 PID 集在 :8310 上零连接行，非「端口无监听」误报）。
if command -v netstat >/dev/null 2>&1; then
  M67_PID_RE=""
  for p in $(jobs -p 2>/dev/null; echo "${M67_WATCH_PIDS[@]}" "${AIT_ALL_PIDS[@]:-}" "$M67_SERVE_PID" "$M67_KEEPER_PID" 2>/dev/null); do
    [ -n "$p" ] && M67_PID_RE="$M67_PID_RE\\b$p\\b|"
  done
  M67_PID_RE="${M67_PID_RE%|}"
  if [ -n "$M67_PID_RE" ] && netstat -ano 2>/dev/null | grep ":$M67_PORT " | grep -Eq "$M67_PID_RE"; then
    fail "幕④：自记录 PID 在 :$M67_PORT 上出现连接（生产端口被本脚本触碰——红线违例）"
  else
    pass "幕④：自记录 PID 零 :$M67_PORT 连接（生产 8310 零触碰——端口在听属生产常态不入断言）"
  fi
else
  pass "幕④：netstat 不可用（非 Windows/Linux 环境跳过——按平台观察登记）"
fi

# =============================================================================
echo "==> [幕⑤] keeper 管辖态：前台 temp keeper+子哨兵退 7+keeper 日志 7 分支+复启 tick 重挂"
# =============================================================================
M67_KCFG="$M67_TMP/keeper.json"
M67_KLOG="$M67_TMP/keeper.log"
M67_TICK=2 # tick 缩短（等重挂的观测窗——生产缺省 30s）
# env_allowlist：缺省白名单不含 AITEAM_WATCH_HEAL_WINDOW（spawn 子哨兵环境注入面）
# ——显式清单=基础键+窗键（显式清单替换缺省清单，loadKeeperConfig normalize 语义）。
printf '{"targets":[{"project":"%s","column":"%s","session":"%s","role":"%s","cwd":"%s"}],"db_path":"%s","server":"%s","token":"m67-e2e-token","command_template":"cmd /c echo {{MESSAGE}} {{CWD}} {{PROMPT_FILE}}","interval_seconds":%s,"env_allowlist":["PATH","TEMP","TMP","TMPDIR","HOME","AITEAM_WATCH_HEAL_WINDOW"]}\n' \
  "$M67_PROJ" "$M67_COL" "$M67_SESS_A" "$M67_ROLE_W1" \
  "$(cygpath -m "$M67_TMP/ws" 2>/dev/null || echo "$M67_TMP/ws")" \
  "$M67_DB_WIN" "$M67_URL" "$M67_TICK" > "$M67_KCFG"
mkdir -p "$M67_TMP/ws"

# 前台 temp keeper（免提权形态）——env 缩短窗经 env_allowlist 白名单注入子哨兵。
AITEAM_WATCH_HEAL_WINDOW="$M67_HEAL" "$AIT_BIN" keeper --config "$M67_KCFG" \
  > "$M67_KLOG" 2>&1 &
M67_KEEPER_PID=$!
# keeper spawn 的 watch 子哨兵 PID 从 keeper 日志抓取（自记录——清场按 PID）。
M67_SUB_PIDS=()
sleep 1
if wait_sentinel_w1 "alive" 20; then
  pass "幕⑤：keeper 子哨兵已代挂（sentinel=alive——对家主形态）"
else
  fail "幕⑤：keeper 子哨兵未代挂（keeper.log 尾部见下）"
  tail -15 "$M67_KLOG" >&2 2>/dev/null || true
fi
# 从 keeper 日志记录子哨兵 PID（清场面——keeper 强杀不树收，按 PID 兜杀）。
while read -r sub; do
  M67_SUB_PIDS+=("$sub")
done < <(grep -o 'pid=[0-9]*' "$M67_KLOG" 2>/dev/null | cut -d= -f2 | sort -u)

# 停 serve → 子哨兵窗耗尽（8s）自证退 7 → keeper 日志 7 分支行。
m67_serve_stop_keep_dir
K7_DEADLINE=$((SECONDS + 45))
until grep -q "自愈窗耗尽" "$M67_KLOG" 2>/dev/null; do
  [ "$SECONDS" -ge "$K7_DEADLINE" ] && break
  sleep 1
done
if grep -q "自愈窗耗尽" "$M67_KLOG" && grep -q "等下轮 tick 重挂" "$M67_KLOG"; then
  pass "幕⑤：keeper 日志现 7 分支行（Warn+等下轮 tick 重挂指引）"
else
  fail "幕⑤：keeper 日志未现 7 分支行（keeper.log 尾部见下）"
  tail -20 "$M67_KLOG" >&2 2>/dev/null || true
fi
if grep -q "exit_code=7" "$M67_KLOG"; then
  pass "幕⑤：keeper 日志 exit_code=7 留痕"
else
  fail "幕⑤：keeper 日志缺 exit_code=7"
fi

# 复启 serve → 下轮 tick 重挂（tick=$M67_TICK 秒——观测窗 30s）。
m67_serve_start || { fail "幕⑤：serve 复启失败"; summary; exit 1; }
if wait_sentinel_w1 "alive" 30; then
  pass "幕⑤：复启后下轮 tick 重挂（sentinel=alive——管辖态自愈闭环）"
else
  fail "幕⑤：复启后未见 tick 重挂"
fi

# 幕⑤收尾：keeper 停（按自记录 PID）+子哨兵兜杀。
kill -9 "$M67_KEEPER_PID" 2>/dev/null || true
M67_KEEPER_PID=""
for p in "${M67_SUB_PIDS[@]:-}"; do
  [ -n "$p" ] && kill -9 "$p" 2>/dev/null || true
done

# 收尾总清场：临时 serve 停（按 PID）+serve 端口空闲复核。
m67_serve_stop_keep_dir
if ait_port_taken "$M67_PORT_NUM"; then
  fail "收尾：temp 端口 $M67_PORT_NUM 仍被占用（进程残留）"
else
  pass "收尾：temp 端口已释放（$M67_PORT_NUM）"
fi

summary
