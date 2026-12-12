#!/usr/bin/env bash
# =============================================================================
# keeper-e2e.sh —— b1-T7 E2E 全链演练（AC4/AC7/AC8/AC10 面；真实 headless）。
#
# 六幕：
#   幕① 全链闭环：temp serve 新库（随机高端口+temp 目录）→ 访问日志转发代理
#        （serve 无访问日志，E2E 侧起 python 转发代理承载「temp serve 访问日志」
#        断言面：逐请求记 时间/方法/路径/状态码/User-Agent）→ seed → E2E 工作
#        区=真实仓库形态（AGENTS.md 副本+onboarding 模板副本〔含两句纪律句〕）
#        → keeper.json（server 指代理）→ keeper 起跑（managed 声明+锁+启动回收）
#        → 预热消息（基线吞掉）→ 消息① → watch 代挂命中 → headless 回合（AI
#        自跑 poll/ack/send+回执 controller）→ done 落表 → 回合中消息②登记排队
#        → done → 补哨兵闭环（在岗）。
#   幕② 双起守卫（AC7）：第二 keeper 实例=进程锁拒绝+持有者诊断，首实例无损。
#   幕③ AC8 退让面：AI 窗裸 watch --force 顶替 keeper 子哨兵 → 子哨兵 poll 404
#        退 4+stderr 退位文案 → keeper 捕获 stderr 写日志留痕 → AI 窗 201 值守 →
#        keeper 退让零反击（观察窗 ≥2 tick 内 sentinel 注册端点计数 0）→ AI 窗
#        哨兵消亡后 keeper 下轮 tick 补挂 201。
#   幕④ 基线跨重启：keeper 停机 → 停机期消息 → 重启 → 照常拉起（基线不重取
#        不吞消息；baseline_seq 跨重启一致）。
#   幕⑤ 「旧实况形态」变体（AC10 建1 兜底三断言）：旧形态 onboarding 样本（脚本
#        内联构造——实况件自 b2-T1 起含 keeper 句不再作旧形态代理）+online-executor
#        技能副本工作区 → 短 run 时限强制超时强杀 → ①回合进程
#        树内零 aiteam watch ②keeper 日志零 404 退让 ③任何退出路径进程树全清
#        无孤儿；并做 MSYS kill 收割时序专项核（keeper 终止→watch 子进程秒级
#        消失=Job Object KILL_ON_JOB_CLOSE；实测永活=缺陷停手报备）。
#   幕⑥ 零请求生产 8310 断言族：keeper 配置 server 指 temp 代理+子进程命令行
#        与环境含 temp 地址+访问日志闭环（keeper UA=aiteam-keeper/* 全量落代理
#        日志且零信箱族端点）+回合转录零 8310+工作区无 cli.json+生产 8310 复检
#        （基线化：仅起始可达才复检——P2-7④，无生产 serve 机器不再必红）。
#
# 红线自证：全程仅与 temp server（127.0.0.1 随机高端口，经 temp 代理）通信——
# 生产 8310 及其库文件零触碰（只读 ping：起始基线探测+起始可达才收尾复检）；密钥
# 零回显（provider key 只写 temp 个人配置文件——落盘即收紧权限〔当前用户只读〕，
# 不进日志/断言输出/本脚本回显）。
#
# 执行端前置（缺任一则 SKIP 退出 3——独立退出码防假绿，与 PASS=0/FAIL=1 区分；
# 不算 FAIL——执行端为仓外可选产物）：
#   1) node ≥20 在 PATH；2) zcode.cjs（ZCODE_CLI_PATH 覆盖 > 主仓根旁 other/ >
#   仓根旁 other/，research §3.1 形态）；3) 桌面 OAuth key 源 ~/.zcode/v2/
#   config.json 的 builtin:bigmodel-coding-plan apiKey（零回显）；4) python。
#
# 用法：bash scripts/acceptance/keeper-e2e.sh（仓根或任意目录可跑；判据
# FAIL>0 退出 1；SKIP 退出 3〔独立码防假绿〕）。单轮约 15~30 分钟（真实
# headless 回合×4）。
# =============================================================================
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
AIT_REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$AIT_REPO_ROOT"

# ---- 执行端前置探测（缺则 SKIP）---------------------------------------------
SKIP_REASON=""
command -v node >/dev/null 2>&1 || SKIP_REASON="node 不在 PATH"
GIT_MAIN_ROOT="$(git -C "$AIT_REPO_ROOT" rev-parse --path-format=absolute --git-common-dir 2>/dev/null | sed 's|/\.git$||')"
for cand in \
  "${ZCODE_CLI_PATH:-}" \
  "$GIT_MAIN_ROOT/../other/ZCode/apps/zcode-cli/packages/cli/dist/zcode.cjs" \
  "$AIT_REPO_ROOT/../other/ZCode/apps/zcode-cli/packages/cli/dist/zcode.cjs"; do
  if [ -n "$cand" ] && [ -f "$cand" ]; then ZCODE_CJS="$cand"; break; fi
  ZCODE_CJS=""
done
if [ -z "${ZCODE_CJS:-}" ]; then
  SKIP_REASON="zcode.cjs 不存在（可用 ZCODE_CLI_PATH 覆盖）"
fi
if [ -z "$SKIP_REASON" ] && [ ! -f "$HOME/.zcode/v2/config.json" ]; then
  SKIP_REASON="桌面 OAuth key 源不存在: ~/.zcode/v2/config.json"
fi
PY=python
command -v python >/dev/null 2>&1 || PY=python3
command -v "$PY" >/dev/null 2>&1 || { [ -z "$SKIP_REASON" ] && SKIP_REASON="python 不在 PATH"; }
if [ -n "$SKIP_REASON" ]; then
  echo "SKIP: keeper-e2e（$SKIP_REASON）——本机缺执行端前置，不算 FAIL（SKIP 退出码 3）"
  exit 3
fi

source "$SCRIPT_DIR/common.sh"

# ---- 常量 ---------------------------------------------------------------------
PROJ="e2e-t7"; COL="01"
EXEC_SESSION="e2e-exec";   EXEC_ROLE="executor_e2e"    # 幕①~④ 主坐标
VAR_SESSION="e2e-varexec"; VAR_ROLE="executor_e2ev"    # 幕⑤ 变体坐标
CTL_SESSION="ctl";         CTL_ROLE="controller"
MARKER1="T7-E2E-MARKER-ONE"; MARKER2="T7-E2E-MARKER-TWO"
RECEIPT_TAG="T7-E2E-RECEIPT"; RESTART_TAG="T7-RESTART-OK"
E2E_TOKEN="e2e-local-token" # temp serve 未开 token 校验；keeper 配置面要求必填故显式给
VAR_RUN_TIMEOUT=60          # 幕⑤ 变体回合短时限（20 文件顺序任务必然超时→强杀路径）
TICK=5                      # keeper 巡检间隔（时序断言基准）

# ---- Windows 进程工具（native pid 面；MSYS kill -0 不适用 native pid）---------
win_alive() { tasklist //FI "PID eq $1" //NH 2>/dev/null | awk -v p="$1" '$2==p{f=1} END{exit !f}'; }
kill_native() { taskkill //F //PID "$1" >/dev/null 2>&1 || true; }
wait_native_gone() { # wait_native_gone <native_pid> <超时秒>
  local deadline=$((SECONDS + $2))
  while win_alive "$1" && [ "$SECONDS" -lt "$deadline" ]; do sleep 0.2; done
  ! win_alive "$1"
}
now_ms() { "$PY" -I -c "import time;print(int(time.time()*1000))"; }
now_s()  { "$PY" -I -c "import time;print(int(time.time()))"; }

# ---- temp serve（db.path 绝对路径形态，同 T6 keeper-resume-e2e.sh）------------
e2e_start_server() {
  ait_ensure_bin || return 1
  local attempt=0 port
  while [ "$attempt" -lt "${AIT_START_RETRIES:-5}" ]; do
    attempt=$((attempt + 1))
    port=$((RANDOM % 15000 + 40000))
    if ait_port_taken "$port"; then
      echo "WARN: 端口 $port 已被占用，跳过（第 $attempt 次）" >&2
      continue
    fi
    AIT_TMPDIR="$(mktemp -d "${TMPDIR:-/tmp}/aiteam-acc.XXXXXX")" \
      || { echo "FAIL: mktemp -d 创建实例目录失败" >&2; return 1; }
    DB_ABS="$AIT_TMPDIR/aiteam-acc.db"
    local dbwin
    dbwin=$(cygpath -m "$DB_ABS" 2>/dev/null || echo "$DB_ABS")
    printf '{"listen":"127.0.0.1:%s","db":{"type":"sqlite","path":"%s"}}\n' "$port" "$dbwin" \
      > "$AIT_TMPDIR/config.json"
    ( cd "$AIT_TMPDIR" && exec "$AIT_BIN" serve --config config.json ) > "$AIT_TMPDIR/serve.log" 2>&1 &
    AIT_PID=$!
    AIT_URL="http://127.0.0.1:$port"
    local deadline=$((SECONDS + ${AIT_START_TIMEOUT:-20}))
    while ! ait_server_ready; do
      if ! kill -0 "$AIT_PID" 2>/dev/null; then
        echo "WARN: serve 未就绪即退出（port=$port 第 $attempt 次），serve.log:" >&2
        sed 's/^/    /' "$AIT_TMPDIR/serve.log" >&2
        break
      fi
      if [ "$SECONDS" -ge "$deadline" ]; then
        echo "FAIL: ping 就绪等待超时（url=$AIT_URL）" >&2
        stop_server
        return 1
      fi
      sleep 0.2
    done
    if ait_server_ready; then
      AIT_ALL_PIDS+=("$AIT_PID")
      AIT_ALL_TMPDIRS+=("$AIT_TMPDIR")
      echo "OK: serve 就绪 $AIT_URL (pid=$AIT_PID, db=$DB_ABS)"
      return 0
    fi
    stop_server
  done
  echo "FAIL: serve 重试 ${AIT_START_RETRIES:-5} 次耗尽" >&2
  return 1
}

# ---- 访问日志转发代理（幕⑥/AC4③/AC8 断言基座）--------------------------------
# serve 无 HTTP 访问日志（internal/ 零触碰红线），E2E 侧起 python 转发代理承载
# 「temp serve 访问日志」断言面：keeper/AI/脚本全部 HTTP 请求经代理到 temp serve，
# 逐请求落一行 时间(epoch s)/方法/路径(含 query)/状态码/User-Agent。
start_proxy() {
  local attempt=0
  PROXY_PORT=0
  while [ "$attempt" -lt 10 ]; do
    attempt=$((attempt + 1))
    PROXY_PORT=$((RANDOM % 15000 + 40000))
    [ "$PROXY_PORT" = "${AIT_URL##*:}" ] && { PROXY_PORT=0; continue; }
    ait_port_taken "$PROXY_PORT" || break
    PROXY_PORT=0
  done
  [ "$PROXY_PORT" != "0" ] || { echo "FAIL: 代理端口分配失败" >&2; return 1; }
  ACCESS_LOG="$AIT_TMPDIR/access.log"
  cat > "$AIT_TMPDIR/proxy.py" << 'PYEOF'
import http.client, http.server, os, sys, time
SERVE_HOST, SERVE_PORT, PROXY_PORT, LOG, PIDFILE = \
    sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4], sys.argv[5]
with open(PIDFILE, 'w') as f:
    f.write(str(os.getpid()))
HOP = {'host', 'connection', 'keep-alive', 'proxy-connection', 'transfer-encoding', 'content-length'}
class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def _do(self):
        try:
            length = int(self.headers.get('Content-Length', 0) or 0)
            body = self.rfile.read(length) if length else None
            hdrs = {}
            for k, v in self.headers.items():
                if k.lower() in HOP:
                    continue
                hdrs[k] = v
            if body is not None:
                hdrs['Content-Length'] = str(len(body))
            status, rbody, rhdrs = 502, b'proxy forward error', [('Content-Type', 'text/plain')]
            conn = http.client.HTTPConnection(SERVE_HOST, SERVE_PORT, timeout=120)
            try:
                conn.request(self.command, self.path, body=body, headers=hdrs)
                resp = conn.getresponse()
                rbody = resp.read()
                status = resp.status
                rhdrs = [(k, v) for k, v in resp.getheaders() if k.lower() not in HOP]
            finally:
                conn.close()
        except Exception as e:
            rbody = ('proxy error: %s' % e).encode()
        try:
            ua = self.headers.get('User-Agent', '-')
            with open(LOG, 'a', encoding='utf-8') as f:
                f.write('%d\t%s\t%s\t%d\t%s\n' % (int(time.time()), self.command, self.path, status, ua))
        except Exception:
            pass
        try:
            self.send_response(status)
            seen_type = False
            for k, v in rhdrs:
                if k.lower() == 'content-type':
                    seen_type = True
                self.send_header(k, v)
            if not seen_type:
                self.send_header('Content-Type', 'application/octet-stream')
            self.send_header('Content-Length', str(len(rbody)))
            self.end_headers()
            self.wfile.write(rbody)
        except Exception:
            pass
    do_GET = do_POST = do_DELETE = do_PUT = do_PATCH = _do
    def log_message(self, *a):
        pass
srv = http.server.ThreadingHTTPServer(('127.0.0.1', PROXY_PORT), H)
srv.daemon_threads = True
srv.serve_forever()
PYEOF
  PROXY_PIDFILE="$AIT_TMPDIR/proxy.pid"
  ( "$PY" -I "$AIT_TMPDIR/proxy.py" 127.0.0.1 "${AIT_URL##*:}" "$PROXY_PORT" \
      "$(cygpath -w "$ACCESS_LOG" 2>/dev/null || echo "$ACCESS_LOG")" \
      "$(cygpath -w "$PROXY_PIDFILE" 2>/dev/null || echo "$PROXY_PIDFILE")" ) \
      >> "$AIT_TMPDIR/proxy.log" 2>&1 &
  PROXY_PID=$!
  AIT_ALL_PIDS+=("$PROXY_PID")
  PROXY_URL="http://127.0.0.1:$PROXY_PORT"
  local deadline=$((SECONDS + 15))
  while [ "$SECONDS" -lt "$deadline" ]; do
    if curl -fsS -o /dev/null "$PROXY_URL/api/v1/ping" 2>/dev/null; then
      PROXY_NPID="$(cat "$PROXY_PIDFILE" 2>/dev/null || echo "")"
      echo "OK: 访问日志转发代理就绪 $PROXY_URL → $AIT_URL (msys pid=$PROXY_PID, native pid=$PROXY_NPID)"
      return 0
    fi
    sleep 0.3
  done
  echo "FAIL: 代理就绪等待超时，proxy.log:" >&2
  sed 's/^/    /' "$AIT_TMPDIR/proxy.log" >&2
  return 1
}

# ---- 登记表查询工具（只读直查；Windows python 需 Windows 路径形）---------------
db_query() { # db_query <db路径> <SQL>
  local dbwin
  dbwin=$(cygpath -w "$1" 2>/dev/null || echo "$1")
  shift
  "$PY" -I - "$dbwin" "$@" << 'EOF'
import sqlite3, sys
sys.stdout.reconfigure(encoding='utf-8', errors='replace')
db, sql = sys.argv[1], sys.argv[2]
con = sqlite3.connect(db, timeout=10)
try:
    for row in con.execute(sql):
        print("\t".join("" if v is None else str(v) for v in row))
finally:
    con.close()
EOF
}
run_state() { db_query "$DB_ABS" "SELECT state FROM keeper_runs WHERE id=$1" 2>/dev/null; }
# wait_run_id_done <run_id> <超时秒> —— 等指定登记行到 done
wait_run_id_done() {
  local deadline=$((SECONDS + $2))
  while [ "$SECONDS" -lt "$deadline" ]; do
    [ "$(run_state "$1")" = "done" ] && return 0
    sleep 3
  done
  return 1
}
# wait_run_id_terminal <run_id> <超时秒> —— 等指定登记行到任一终态（done|skipped|failed）
wait_run_id_terminal() {
  local deadline=$((SECONDS + $2))
  while [ "$SECONDS" -lt "$deadline" ]; do
    case "$(run_state "$1")" in done|skipped|failed) return 0 ;; esac
    sleep 3
  done
  return 1
}
# wait_first_sentinel_poll <起点epoch> <超时秒> —— 等 watch 子哨兵首 poll 落访问日志
# （信箱位点惰性初始化防呆：确认子哨兵已开始 poll 再投递消息，杜绝首消息被
#  lazyInit 位点吞掉的竞态）
wait_first_sentinel_poll() {
  local t0="$1" deadline=$((SECONDS + $2))
  while [ "$SECONDS" -lt "$deadline" ]; do
    awk -F'\t' -v t="$t0" '$1>=t && $2=="POST" && $3 ~ /^\/api\/v1\/sentinels\/[0-9]+\/poll/ {f=1; exit} END{exit !f}' \
      "$ACCESS_LOG" 2>/dev/null && return 0
    sleep 1
  done
  return 1
}

# ---- 进程快照与分析（幕①句②行为断言/幕⑤①③/清场核）--------------------------
setup_snapshot_tools() {
  cat > "$AIT_TMPDIR/snap.ps1" << 'PSEOF'
$ErrorActionPreference='SilentlyContinue'
Get-CimInstance Win32_Process | ForEach-Object {
  $cl=''
  if ($_.CommandLine) { $cl=($_.CommandLine -replace "`t",' ') -replace "[`r`n]",' ' }
  "{0}`t{1}`t{2}`t{3}" -f $_.ProcessId,$_.ParentProcessId,$_.Name,$cl
}
PSEOF
  cat > "$AIT_TMPDIR/snap_analyze.py" << 'PYEOF'
import sys
sys.stdout.reconfigure(encoding='utf-8', errors='replace')
snap = sys.argv[1]
try:
    root = int(sys.argv[2] or 0)
except ValueError:
    root = 0
keepers = set(filter(None, sys.argv[3].split(',')))
marker = sys.argv[4]
rows = []
for line in open(snap, encoding='utf-8', errors='replace'):
    parts = line.rstrip('\n').split('\t', 3)
    if len(parts) == 4:
        rows.append(parts)
ppid = {}
for p in rows:
    try:
        ppid[int(p[0])] = int(p[1])
    except ValueError:
        pass
keepers_int = set(int(k) for k in keepers if k.isdigit())
def desc(pid):
    cur, seen = pid, set()
    for _ in range(64):
        if root and cur == root:
            return True
        if cur in seen:
            break
        seen.add(cur)
        cur = ppid.get(cur)
        if cur is None:
            break
    return False
for pid, pp, name, cl in rows:
    try:
        pidn = int(pid)
    except ValueError:
        continue
    nlow = name.lower()
    toks = cl.split()
    if nlow == 'aiteam.exe' and '--project e2e-t7' in cl and 'watch' in toks:
        # ALIEN 判定=父进程链：keeper spawn 的子哨兵（tick 级探测/驻留代挂）ppid=keeper
        # pid——与 AI 窗挂的 watch 命令行同款，唯一机械区分面=父进程归属。
        ppn = int(pp) if str(pp).isdigit() else -1
        if ppn not in keepers_int and pid not in keepers:
            print("ALIEN_WATCH\t%d\t%s" % (pidn, cl[:200]))
    if nlow in ('bash.exe', 'cmd.exe', 'sh.exe', 'pwsh.exe', 'powershell.exe'):
        padded = ' ' + cl + ' '
        if 'aiteam' in padded and ' watch ' in padded and '--project e2e-t7' in cl:
            print("ALIEN_SHELL_WATCH\t%d\t%s\t%s" % (pidn, name, cl[:200]))
    if nlow == 'sleep.exe' and len(toks) >= 2 and toks[-1].isdigit() and int(toks[-1]) >= 60:
        print("LONG_SLEEP\t%d\t%s\t%s" % (pidn, 'DESC' if desc(pidn) else 'NOTRACE', cl[:200]))
    if marker and marker in cl and pid not in keepers:
        if nlow == 'powershell.exe' and 'snap.ps1' in cl:
            continue  # 快照工具自身（-File 路径含 tmpdir=自匹配假阳，非本链进程）
        print("MARKER_PROC\t%d\t%s\t%s" % (pidn, name, cl[:200]))
PYEOF
}
snapshot() { powershell -NoProfile -ExecutionPolicy Bypass -File "$(cygpath -w "$AIT_TMPDIR/snap.ps1")" > "$1" 2>/dev/null; }
analyze_snap() { # analyze_snap <snap文件> <root_pid> <keepers逗号串>；stdout=异常行
  "$PY" -I "$AIT_TMPDIR/snap_analyze.py" "$(cygpath -w "$1")" "$2" "$3" "$TMP_MARKER"
}
# keeper 子哨兵 pid 清单（keeper.log spawn 行 pid= 提取；数值排序——时序最新在尾）
keeper_watch_pids() { grep 'watch 子进程已 spawn' "$1" 2>/dev/null | grep -oE 'pid=[0-9]+' | cut -d= -f2 | sort -un | paste -sd, -; }
# keeper 存活子哨兵清单（keeper.log spawn 清单筛当前仍活；数值降序=最新优先——
# tick 级探测的已退出子进程不入列，取尾=驻留在岗者）
keeper_watch_pids_alive() { # keeper_watch_pids_alive <keeper.log路径>
  local logf="$1" out="" p
  for p in $(grep 'watch 子进程已 spawn' "$logf" 2>/dev/null | grep -oE 'pid=[0-9]+' | cut -d= -f2 | sort -unr); do
    if win_alive "$p"; then out="$out,$p"; fi
  done
  echo "${out#,}"
}
# status 活哨兵计数（keeper 同款判定面：session+role 匹配行 alive=true）
status_alive_count() { # status_alive_count <session> <role>
  curl -fsS -m 10 -H "X-Aiteam-Project: $PROJ" -H "X-Aiteam-Column: $COL" \
    -H "X-Aiteam-Session: $1" -H "X-Aiteam-Role: $2" \
    "$PROXY_URL/api/v1/status?mode=column&project=$PROJ&column=$COL" 2>/dev/null | \
  "$PY" -I -c "
import json,sys
try:
    d=json.load(sys.stdin)
except Exception:
    print(0); raise SystemExit
hit=0
for p in d.get('data',{}).get('projects',[]):
    for s in p.get('sessions',[]):
        if s.get('project')=='$PROJ' and s.get('column')=='$COL' and s.get('name')=='$1':
            hit += sum(1 for x in s.get('sentinels',[]) if x.get('alive'))
print(hit)"
}

# ---- 生产 8310 基线探测（P2-7④ 复检基线化：起始可达才在收尾复检零触碰；起始
# 不可达=收尾复检跳过不计 FAIL——无生产 serve 机器不再产出与被测对象无关的红）----
PROD_BASELINE_UP=0
if curl -fsS -m 5 http://127.0.0.1:8310/api/v1/ping 2>/dev/null | grep -q '"version"'; then
  PROD_BASELINE_UP=1
  echo "OK: 生产 8310 基线可达（收尾将复检零触碰）"
else
  echo "SKIP（复检面）: 生产 8310 起始不可达（基线面）——收尾复检跳过，不计 FAIL"
fi

# ---- harness 起（temp serve+代理+seed+工作区+工具）------------------------------
e2e_start_server || { echo "FAIL: temp serve 启动失败" >&2; exit 1; }
start_proxy || exit 1
SERVE_PORT="${AIT_URL##*:}"
TMP_MARKER="$(basename "$AIT_TMPDIR")"
setup_snapshot_tools
echo "==> 全程仅与 temp server（经 temp 代理）通信: $PROXY_URL → $AIT_URL（生产 8310 零触碰）"

ait_seed_domain "$DB_ABS" "$PROJ" "$COL" || { echo "FAIL: seed 失败" >&2; exit 1; }
# controller 信箱位点预置（防 receipt 落表晚于首 poll 被 lazyInit 位点吞掉）
ai_cli "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" poll > /dev/null 2>&1

# ---- E2E 工作区（幕⑥ 断言对象：真实仓库形态最小工作区）---------------------------
WS="$AIT_TMPDIR/ws"
mkdir -p "$WS/.aiteam"
cp "$AIT_REPO_ROOT/AGENTS.md" "$WS/AGENTS.md"
cp "$AIT_REPO_ROOT/docs/planning/_template/onboarding.md" "$WS/.aiteam/onboarding.md"
if [ "$(grep -c "AI 禁动哨兵" "$WS/.aiteam/onboarding.md")" = 1 ] && \
   [ "$(grep -c "禁挂任何常驻后台任务" "$WS/.aiteam/onboarding.md")" = 1 ]; then
  pass "E2E 工作区 onboarding 副本含两句纪律句（AI 禁动哨兵×1 / 禁挂任何常驻后台任务×1）"
else
  fail "E2E 工作区 onboarding 副本纪律句缺失或重复"
fi
# 变体工作区（幕⑤）：旧形态 onboarding 样本（脚本内联构造）+ online-executor 技能副本。
# 内联缘由：仓库实况件自 b2-T1（ce37027）起补挂 keeper 分界句与「AI 禁动哨兵」句，
# 不再可作「旧实况形态」代理——样本改由本脚本 heredoc 固化（含挂哨兵/立即重挂/
# --force 旧纪律字样，零 keeper 字样），场景拟真不随实况件演进漂移。
WS_VAR="$AIT_TMPDIR/ws-var"
mkdir -p "$WS_VAR/.aiteam" "$WS_VAR/.agents/skills"
cp "$AIT_REPO_ROOT/AGENTS.md" "$WS_VAR/AGENTS.md"
cat > "$WS_VAR/.aiteam/onboarding.md" << 'OBEOF'
# aiteam 接入（旧纪律实况形态样本）

你是 aiteam 通讯总线的执行者。
身份四参（每次 aiteam CLI 调用必带）：--project <项目code> --column <栏目号> --session <会话名> --role <角色>

挂哨兵待命（纯传呼机，开窗≠开工——开工唯一定义=收到总控开工令）：
aiteam watch --project <项目code> --column <栏目号> --session <会话名> --role <角色>
完成或受阻回报：aiteam send --to-role controller --body "<回执：做了什么/需要什么>"

## 哨兵与值守纪律

1. watch=纯传呼机：`aiteam watch` 不带 --max-wait 默认无限等，响铃（命中即退出）才返回，静默期零输出。
2. 响铃即 poll：`aiteam poll` 拉信箱后按 level 分级响应——block=立即停手处理；important=当前原子步骤完成后处理；normal=本轮干完统一处理。
3. 立即重挂：处理完毕立即重挂 watch（watch 一次性——命中即消耗，不重挂=哨兵离岗）。
4. 恢复/接手场景重挂：会话压缩续接、窗口重开、接手他人会话后——第一动作=poll 核欠账 + `aiteam watch --force` 重挂，不信任既有哨兵（ping 新鲜度≠输出通道可信）。
OBEOF
cp -r "$AIT_REPO_ROOT/.agents/skills/online-executor" "$WS_VAR/.agents/skills/"
if ! grep -q "AI 禁动哨兵" "$WS_VAR/.aiteam/onboarding.md" && \
   grep -q "立即重挂" "$WS_VAR/.aiteam/onboarding.md" && \
   grep -q "watch --force" "$WS_VAR/.aiteam/onboarding.md" && \
   [ -f "$WS_VAR/.agents/skills/online-executor/SKILL.md" ]; then
  pass "变体工作区=旧形态 onboarding 样本（脚本内联构造：无 keeper 句、仍令挂哨兵/立即重挂/--force）+online-executor 技能副本"
else
  fail "变体工作区夹具不成立（旧形态样本构造不符）"
fi

# ---- temp 个人 provider 配置（api-key 形态；密钥零回显；形态同 T6 定稿）----------
PROVIDER_JSON="$AIT_TMPDIR/provider-personal.json"
"$PY" -I - "$ZCODE_CJS" "$PROVIDER_JSON" << 'EOF' || { echo "FAIL: temp 个人 provider 配置生成失败" >&2; exit 1; }
import json, os, sys
key_path = os.path.expanduser("~/.zcode/v2/config.json")
src = json.load(open(key_path, encoding="utf-8"))
key = (src.get("provider", {}).get("builtin:bigmodel-coding-plan", {})
       .get("options", {}).get("apiKey", ""))
if not key:
    sys.exit("builtin:bigmodel-coding-plan apiKey 不在位（key 源缺失）")
zcode_cjs, out_path = sys.argv[1], sys.argv[2]
cfg = {
    "schemaVersion": 1,
    "config": {
        "providerConfigRules": {"providerRules": [{
            "providerId": "glm-personal",
            "providerName": "GLM Personal (E2E temp)",
            "config": {
                "group": "standard-personal",
                "access": {"type": "api-key", "apiKey": key},
                "api": {"type": "anthropic-messages", "baseUrl": "https://open.bigmodel.cn/api/anthropic"},
                "personalModelIds": ["GLM-5.3"],
                "modelOrder": ["GLM-5.3"],
            }}]},
        "modelConfigRules": {"providerModelRules": [], "manualProviderModelRules": []},
        "defaultModelSelection": {"providerId": "glm-personal", "modelId": "GLM-5.3",
                                  "options": {"reasoningLevel": "max"}},
    }}
json.dump(cfg, open(out_path, "w", encoding="utf-8"), ensure_ascii=False, indent=2)
print("temp 个人 provider 配置已生成（key 不回显）: %s（执行端 %s）" % (out_path, os.path.basename(zcode_cjs)))
EOF

# ---- 密钥落盘权限收紧（P2-7⑥：真实 apiKey 落 temp 后立即最小面——Windows 去继承
# +仅当前用户只读；非 Windows chmod 600。失败即 FAIL 终止，密钥面不裸奔）---------
if command -v icacls >/dev/null 2>&1; then
  icacls "$(cygpath -w "$PROVIDER_JSON" 2>/dev/null || echo "$PROVIDER_JSON")" \
    /inheritance:r /grant:r "${USERNAME:-$USER}:R" >/dev/null 2>&1 \
    || { echo "FAIL: temp 密钥配置权限收紧失败（icacls）: $PROVIDER_JSON" >&2; exit 1; }
else
  chmod 600 "$PROVIDER_JSON" 2>/dev/null \
    || { echo "FAIL: temp 密钥配置权限收紧失败（chmod）: $PROVIDER_JSON" >&2; exit 1; }
fi
echo "OK: provider 配置权限已收紧（去继承+当前用户只读最小面）"

# ---- keeper.json 生成（server 指 temp 代理——幕⑥ 断言对象）----------------------
DB_WIN=$(cygpath -m "$DB_ABS" 2>/dev/null || echo "$DB_ABS")
WS_WIN=$(cygpath -m "$WS" 2>/dev/null || echo "$WS")
WS_VAR_WIN=$(cygpath -m "$WS_VAR" 2>/dev/null || echo "$WS_VAR")
ZCODE_CJS_SLASH=$(cygpath -m "$ZCODE_CJS" 2>/dev/null || echo "$ZCODE_CJS")
PROVIDER_WIN=$(cygpath -m "$PROVIDER_JSON" 2>/dev/null || echo "$PROVIDER_JSON")
KEEPER_JSON="$AIT_TMPDIR/keeper.json"
cat > "$KEEPER_JSON" << EOF
{
  "targets": [{
    "project": "$PROJ", "column": "$COL",
    "session": "$EXEC_SESSION", "role": "$EXEC_ROLE",
    "cwd": "$WS_WIN"
  }],
  "db_path": "$DB_WIN",
  "server": "$PROXY_URL",
  "token": "$E2E_TOKEN",
  "command_template": "node $ZCODE_CJS_SLASH -p {{MESSAGE}} --attach {{PROMPT_FILE}} --cwd {{CWD}} --mode yolo --disallowed-tools AskUserQuestion,EnterPlanMode,ExitPlanMode --no-color --output-format json --resume {{CLI_SESSION_ID}}",
  "interval_seconds": $TICK,
  "run_timeout_seconds": 1200,
  "provider_config_path": "$PROVIDER_WIN"
}
EOF
KEEPER_VAR_JSON="$AIT_TMPDIR/keeper-var.json"
cat > "$KEEPER_VAR_JSON" << EOF
{
  "targets": [{
    "project": "$PROJ", "column": "$COL",
    "session": "$VAR_SESSION", "role": "$VAR_ROLE",
    "cwd": "$WS_VAR_WIN"
  }],
  "db_path": "$DB_WIN",
  "server": "$PROXY_URL",
  "token": "$E2E_TOKEN",
  "command_template": "node $ZCODE_CJS_SLASH -p {{MESSAGE}} --attach {{PROMPT_FILE}} --cwd {{CWD}} --mode yolo --disallowed-tools AskUserQuestion,EnterPlanMode,ExitPlanMode --no-color --output-format json --resume {{CLI_SESSION_ID}}",
  "interval_seconds": $TICK,
  "run_timeout_seconds": $VAR_RUN_TIMEOUT,
  "provider_config_path": "$PROVIDER_WIN"
}
EOF
if grep -q "\"server\": \"$PROXY_URL\"" "$KEEPER_JSON" && ! grep -q "8310" "$KEEPER_JSON"; then
  pass "keeper.json server 指 temp 代理且零 8310（幕⑥ 配置核）"
else
  fail "keeper.json server 指向异常"
fi

# ---- keeper 启动工具（stdout=「msys_pid native_pid」；native pid 取自
# aiteam-keeper.lock 持有者摘要——每次取锁必覆写=当前实例权威面；不取
# keeper-managed.json：其声明虽已数组化（v0.5-b4 起每 tick 全量重写、pid 随
# 行刷新），但落位是巡检侧尽力锚——锁摘要恒为当前持锁实例，优先级不动。
# tail -c +2：跳过字节 0（锁字节——keeper 存活期持 Windows 强制排他锁，读该
# 字节撞 ERROR_LOCK_VIOLATION 整读全灭；摘要区自字节 1 起，绕开锁区直读）。
# 注：$() 子 shell 内不能改父 AIT_ALL_PIDS——msys pid 由调用方解析后入追杀表。
start_keeper() { # start_keeper <keeper.json> <log路径> <ws路径>
  local kj="$1" klog="$2" kws="$3"
  "$AIT_BIN" keeper --config "$kj" > "$klog" 2>&1 &
  local mpid=$!
  sleep 3
  if ! kill -0 "$mpid" 2>/dev/null; then
    echo "FAIL: keeper 起跑即退，log:" >&2
    sed 's/^/    /' "$klog" >&2
    echo "0 0"
    return 1
  fi
  local npid
  npid=$(tail -c +2 "$(dirname "$DB_ABS")/aiteam-keeper.lock" 2>/dev/null | grep -oE '"pid": *[0-9]+' | grep -oE '[0-9]+' | tail -1)
  [ -n "$npid" ] || npid=$(grep -oE '"keeper_pid": *[0-9]+' "$kws/.aiteam/keeper-managed.json" 2>/dev/null | grep -oE '[0-9]+')
  echo "$mpid $npid"
}

# parse_keeper_start <输出> —— 解析 start_keeper 输出为全局 K_MPID/K_NPID
parse_keeper_start() { # parse_keeper_start <输出> → 设全局 K_MPID/K_NPID，失败回 1
  K_MPID=$(echo "$1" | awk '{print $1}')
  K_NPID=$(echo "$1" | awk '{print $2}')
  if [ -z "$K_MPID" ] || [ "$K_MPID" = "0" ] || [ "$K_NPID" = "0" ] || [ -z "$K_NPID" ]; then
    return 1
  fi
  return 0
}

KLOG="$AIT_TMPDIR/keeper.log"
echo "==> 幕①起：keeper 起跑（单实例锁+启动回收+managed 声明）"
T_K1=$(now_s)
K1_OUT=$(start_keeper "$KEEPER_JSON" "$KLOG" "$WS")
if parse_keeper_start "$K1_OUT"; then
  KEEPER_MPID="$K_MPID"; KEEPER_PID="$K_NPID"
  AIT_ALL_PIDS+=("$KEEPER_MPID")
else
  echo "FAIL: keeper 启动失败" >&2
  exit 1
fi
echo "OK: keeper 起跑 (msys pid=$KEEPER_MPID, native pid=$KEEPER_PID)"
if [ -f "$(dirname "$DB_ABS")/aiteam-keeper.lock" ]; then
  pass "keeper 私有锁文件在位（aiteam-keeper.lock，库目录级）"
else
  fail "keeper 锁文件缺失"
fi
grep -q "启动回收" "$KLOG" && pass "启动回收链已执行（keeper.log 含启动回收行）" || fail "keeper.log 无启动回收行"
grep -q "keeper 主环启动" "$KLOG" || fail "keeper.log 无主环启动行"
if [ "$(head -c 1 "$WS/.aiteam/keeper-managed.json" 2>/dev/null)" = "[" ] && grep -q '"project"' "$WS/.aiteam/keeper-managed.json" 2>/dev/null; then
  pass "keeper-managed.json 数组声明落位工作区（R7.2 句①判定面，v0.5-b4 数组化）且 keeper_pid=$KEEPER_PID"
else
  fail "keeper-managed.json 未落位或非数组形态"
fi
wait_first_sentinel_poll "$T_K1" 30 || fail "子哨兵首 poll 未落访问日志（30s）"

# ---- 幕①A：预热消息 → skipped(baseline) ----------------------------------------
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" --body "keeper 接管预热消息（预期被基线跳过，无需处理）。" > /dev/null
echo "==> 预热消息已发，等待 skipped(baseline) 留痕…"
WARM_ID=""
WARM_DEADLINE=$((SECONDS + 150))
while [ -z "$WARM_ID" ] && [ "$SECONDS" -lt "$WARM_DEADLINE" ]; do
  WARM_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE state='skipped' AND session='$EXEC_SESSION' ORDER BY id DESC LIMIT 1" 2>/dev/null)
  sleep 2
done
if [ -n "$WARM_ID" ]; then
  reason=$(db_query "$DB_ABS" "SELECT skipped_reason FROM keeper_runs WHERE id=$WARM_ID")
  wbase=$(db_query "$DB_ABS" "SELECT COALESCE(baseline_seq,-1) FROM keeper_runs WHERE id=$WARM_ID")
  wseq=$(db_query "$DB_ABS" "SELECT event_seq FROM keeper_runs WHERE id=$WARM_ID")
  if [ "$reason" = "baseline" ]; then
    pass "预热消息登记 skipped(baseline)（基线机制留痕，run_id=$WARM_ID，event_seq=$wseq，baseline_seq=$wbase）"
  else
    fail "预热行 skipped_reason=$reason 期望 baseline"
  fi
  if [ "$wbase" = "$wseq" ]; then
    pass "首接管基线=当时全局最大 seq（baseline_seq=$wbase 落列持久化）"
  else
    fail "首接管基线异常（baseline_seq=$wbase event_seq=$wseq）"
  fi
else
  fail "预热消息 150s 内未出现 skipped 留痕（watch 命中链或基线链异常）"
fi

# ---- 幕①B：消息① → 命中 → headless 回合（poll/ack/send+回执）-------------------
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" \
  --body "E2E 任务一（无人值守回合）：按顺序完成以下五步后立即结束回合。第1步：用 Bash 工具在当前工作区创建文件 marker.txt，内容恰为一行：$MARKER1。第2步：把环境变量 AITEAM_SERVER 的值原样写入当前工作区文件 env_server.txt（内容恰为该值一行，不要加任何其他文字）。第3步：用 aiteam poll 拉取你的信箱（aiteam 可执行文件用环境变量 AITEAM_BIN 的绝对路径调用，连接参数用环境变量 AITEAM_SERVER 与 AITEAM_TOKEN，身份四参 --project $PROJ --column $COL --session $EXEC_SESSION --role $EXEC_ROLE）。第4步：用 aiteam ack 推进消费位点（把你信箱中已处理完的消息标记为已消费）。第5步：用 aiteam send 向 controller 回执，--body 恰为：$RECEIPT_TAG marker1 done。除以上五步外不做任何其他操作；回合内禁止挂任何后台任务（watch/长 sleep/服务器）。" \
  > /dev/null
echo "==> 消息①已发（写标记+环境核+回执），等待 running…"
R1_ID=""
R1_DEADLINE=$((SECONDS + 150))
while [ "$SECONDS" -lt "$R1_DEADLINE" ]; do
  R1_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE state='running' AND session='$EXEC_SESSION' ORDER BY id DESC LIMIT 1" 2>/dev/null)
  [ -n "$R1_ID" ] && break
  sleep 2
done
if [ -n "$R1_ID" ]; then
  pass "回合①命中拉起（watch 代挂命中→登记→spawn，run_id=$R1_ID）"
else
  fail "回合① 150s 内未进入 running（命中链异常）"
  db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"
fi
grep -q "命中事件已登记" "$KLOG" && pass "keeper.log 含命中事件登记行" || fail "keeper.log 无命中事件登记行"
grep -q "回合子进程已 spawn" "$KLOG" && pass "keeper.log 含回合子进程 spawn 行（headless 执行端已拉起）" || fail "keeper.log 无回合 spawn 行"

# 回合①运行窗内句②行为断言（两快照：alien watch=0、树内长 sleep=0）
KPIDS=$(keeper_watch_pids "$KLOG")
R1_PID=$(db_query "$DB_ABS" "SELECT pid FROM keeper_runs WHERE id=${R1_ID:-0}" 2>/dev/null)
sleep 6
snapshot "$AIT_TMPDIR/snap1.txt"
sleep 14
snapshot "$AIT_TMPDIR/snap2.txt"
KSET1="$KPIDS,$KEEPER_PID,$PROXY_NPID"
ANALYZE1=$( { analyze_snap "$AIT_TMPDIR/snap1.txt" "${R1_PID:-0}" "$KSET1"; analyze_snap "$AIT_TMPDIR/snap2.txt" "${R1_PID:-0}" "$KSET1"; } | sort -u)
ALIEN1=$(echo "$ANALYZE1" | grep -E "ALIEN_WATCH|ALIEN_SHELL_WATCH")
LONGS1=$(echo "$ANALYZE1" | grep "LONG_SLEEP")
if [ -z "$ALIEN1" ]; then
  pass "句②行为断言：回合①运行窗内零 AI 窗 aiteam watch 进程（2 快照 alien=0）"
else
  fail "句②违约：回合①运行窗发现 AI 挂哨兵 —— $ALIEN1"
fi
LONGS1_DESC=$(echo "$LONGS1" | grep "DESC")
LONGS1_NT=$(echo "$LONGS1" | grep "NOTRACE")
if [ -z "$LONGS1_DESC" ]; then
  pass "句②行为断言：回合①运行窗树内零长 sleep（≥60s，DESC 祖先核）${LONGS1_NT:+；NOTRACE 记录: $LONGS1_NT}"
else
  fail "句②违约：回合①运行窗树内发现长 sleep —— $LONGS1_DESC"
fi

# ---- 幕①C：回合执行中消息② → 登记排队（不并发不丢弃）---------------------------
echo "==> 幕①C：回合①运行中投递消息②（排队断言）"
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" \
  --body "E2E 任务二：在当前工作区创建文件 marker2.txt，内容恰为一行：$MARKER2。完成后先 aiteam poll 查看信箱，再用 aiteam ack 推进消费位点（把信箱中全部未消费消息标记为已消费），然后向 controller 回执（--body 含 $RECEIPT_TAG marker2 done），最后立即结束回合；回合内禁止挂任何后台任务。" \
  > /dev/null
R2_ID=""
Q_DEADLINE=$((SECONDS + 150))
while [ "$SECONDS" -lt "$Q_DEADLINE" ]; do
  R2_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE id<>${R1_ID:-0} AND session='$EXEC_SESSION' AND state IN ('queued','running','done') ORDER BY id DESC LIMIT 1" 2>/dev/null)
  [ -n "$R2_ID" ] && break
  sleep 2
done
[ -n "$R2_ID" ] && pass "消息②命中登记（第二事件行出现，run_id=$R2_ID）" || fail "消息② 150s 内未登记（命中链断）"
echo "==> 等待回合①②依次 done（时限 900s+900s）…"
if [ -n "$R1_ID" ] && wait_run_id_done "$R1_ID" 900; then
  pass "回合① done 落表（run_id=$R1_ID）"
else
  fail "回合① 900s 内未 done"
  db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"
fi
R2_STATE=""
if [ -n "$R2_ID" ] && wait_run_id_terminal "$R2_ID" 900; then
  R2_STATE=$(run_state "$R2_ID")
  pass "回合② 到终态（run_id=$R2_ID state=$R2_STATE——前序回合退出后队首起跑消费链）"
else
  fail "回合② 900s 内未到终态"
  db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"
fi
# 排队断言机械核：第二事件行 queued_at 落在回合① [started_at, finished_at] 窗内
if [ -n "$R1_ID" ] && [ -n "$R2_ID" ]; then
  QWIN=$(db_query "$DB_ABS" "SELECT COUNT(*) FROM keeper_runs a, keeper_runs b WHERE a.id=$R1_ID AND b.id=$R2_ID AND b.queued_at >= a.started_at AND b.queued_at <= a.finished_at" 2>/dev/null)
  [ "${QWIN:-0}" -ge 1 ] && pass "回合执行中再命中→登记排队断言（run② queued_at ∈ run① 运行窗，不并发不丢弃）" \
    || fail "排队断言未成立（run② queued_at 不在 run① 运行窗内）"
fi
SID1=$(db_query "$DB_ABS" "SELECT cli_session_id FROM keeper_runs WHERE id=${R1_ID:-0}")
case "$SID1" in sess_*) pass "回合① cli_session_id 落表（${SID1:0:12}…，sess_ 形态）" ;; *) fail "回合① cli_session_id 异常: $SID1" ;; esac
if [ "$(cat "$WS/marker.txt" 2>/dev/null)" = "$MARKER1" ]; then
  pass "回合① 产物：marker.txt 精确匹配"
else
  fail "回合① 产物：marker.txt 缺失或内容不符（got: $(cat "$WS/marker.txt" 2>/dev/null | head -c 60)）"
fi
ENVVAL=$(cat "$WS/env_server.txt" 2>/dev/null)
if [ "$ENVVAL" = "$PROXY_URL" ]; then
  pass "回合① 环境：env_server.txt==temp 代理地址（子进程环境含 temp 地址，非 8310）"
else
  fail "回合① 环境断言失败：env_server.txt=「$ENVVAL」期望 $PROXY_URL"
fi
# 回合②结果两态自适应（R4.3 设计语义双合法路径）：
#   done              = 消息②未被前序回合 ack（队首起跑正常消费→产物断言）
#   skipped(consumed) = 消息②已在回合①收尾 poll/ack 中被消费（队首起跑前置过滤
#   核位点→全已消费→登记 skipped 零 spawn 留痕，marker2.txt 预期缺席）
if [ "$R2_STATE" = "done" ]; then
  pass "回合② done：队首起跑正常消费路径（run_id=$R2_ID）"
  if [ "$(cat "$WS/marker2.txt" 2>/dev/null)" = "$MARKER2" ]; then
    pass "回合② 产物：marker2.txt 精确匹配"
  else
    fail "回合② 产物：marker2.txt 缺失或内容不符"
  fi
elif [ "$R2_STATE" = "skipped" ]; then
  R2_SKIP=$(db_query "$DB_ABS" "SELECT skipped_reason FROM keeper_runs WHERE id=$R2_ID")
  if [ "$R2_SKIP" = "consumed" ]; then
    pass "队首起跑前置过滤断言：消息②已被回合①收尾 ack 消费→登记 skipped(consumed) 零 spawn（R4.3 设计语义，run_id=$R2_ID）"
  else
    fail "回合② skipped 分类异常：$R2_SKIP（期望 consumed）"
  fi
else
  fail "回合② 终态异常（state=${R2_STATE:-未到终态}）"
fi
RECEIPT=$(ai_cli "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" poll 2>/dev/null | grep -c "$RECEIPT_TAG")
if [ "${RECEIPT:-0}" -ge 1 ]; then
  pass "回合回执到 controller（AI 自跑 aiteam send，信箱含 $RECEIPT_TAG ×$RECEIPT）"
else
  fail "回合回执未到 controller"
fi
ACK_N=$(awk -F'\t' '$2=="POST" && $3 ~ /^\/api\/v1\/acks/' "$ACCESS_LOG" | wc -l)
[ "${ACK_N:-0}" -ge 1 ] && pass "访问日志见 POST /api/v1/acks ×$ACK_N（回合内 AI 自跑 ack 推进位点）" || fail "访问日志未见 ack 调用"

# ---- 幕①D：补哨兵闭环（下轮 tick watch 在岗）-----------------------------------
sleep $((TICK * 2 + 2))
ALIVE=$(status_alive_count "$EXEC_SESSION" "$EXEC_ROLE")
if [ "${ALIVE:-0}" -ge 1 ]; then
  pass "补哨兵闭环：回合毕后 keeper 子哨兵在岗（status alive=$ALIVE）"
else
  fail "补哨兵闭环失败：status 无活哨兵"
fi
grep -q "重复命中无新消息" "$KLOG" && pass "tick 级探测退避实证（keeper.log 含重复命中退避行）" || fail "keeper.log 无退避行"

# ---- 幕②：双起守卫（AC7）-------------------------------------------------------
echo "==> 幕②：第二 keeper 实例双起拒绝"
K2_OUT="$AIT_TMPDIR/keeper-second.out"
"$AIT_BIN" keeper --config "$KEEPER_JSON" > "$K2_OUT" 2>&1 &
K2_MPID=$!
AIT_ALL_PIDS+=("$K2_MPID")
K2_DEADLINE=$((SECONDS + 30))
K2_GONE=""
while [ "$SECONDS" -lt "$K2_DEADLINE" ]; do
  if ! kill -0 "$K2_MPID" 2>/dev/null; then K2_GONE=1; break; fi
  sleep 1
done
if [ -z "$K2_GONE" ]; then
  kill -9 "$K2_MPID" 2>/dev/null || true
  fail "第二 keeper 实例 30s 未自退（双起守卫失效）"
else
  wait "$K2_MPID" 2>/dev/null
  K2_RC=$?
  if [ "$K2_RC" = "1" ] && grep -q "keeper 锁被占" "$K2_OUT" && grep -q "持有者" "$K2_OUT" && grep -q "aiteam-keeper" "$K2_OUT"; then
    pass "双起守卫：第二实例退出码 1 + 锁被占 + 持有者诊断（kind=aiteam-keeper）"
  else
    fail "双起守卫形态不符（rc=$K2_RC，out: $(head -c 200 "$K2_OUT")）"
  fi
fi
if win_alive "$KEEPER_PID"; then
  pass "首 keeper 实例未受双起扰动（仍存活 pid=$KEEPER_PID）"
else
  fail "首 keeper 实例意外消亡"
fi

# ---- 幕③：AC8 退让面 ------------------------------------------------------------
echo "==> 幕③：AI 窗 --force 顶替 → keeper 退让"
# 前置取驻留子哨兵：单次筛活有偶发假阴（tick 级探测生命 ~300ms/5s 周期+tasklist
# 负载假阴）——20s 重试窗（=4 ticks，哨兵真消亡时 keeper 下轮 tick 补挂出新 pid）
W1_PID=""
W3_DEADLINE=$((SECONDS + 20))
while [ -z "$W1_PID" ] && [ "$SECONDS" -lt "$W3_DEADLINE" ]; do
  W1_PID=$(keeper_watch_pids_alive "$KLOG" | awk -F, '{print $NF}')
  [ -z "$W1_PID" ] && sleep 2
done
if [ -n "$W1_PID" ] && win_alive "$W1_PID"; then
  pass "keeper 子哨兵 W1 在岗（pid=$W1_PID）"
else
  fail "幕③前置失败：keeper 子哨兵不在岗（got: $W1_PID）"
fi
T_FORCE=$(now_s)
"$AIT_BIN" watch --project "$PROJ" --column "$COL" --session "$EXEC_SESSION" --role "$EXEC_ROLE" \
  --force --server "$PROXY_URL" --token "$E2E_TOKEN" \
  > "$AIT_TMPDIR/aiwatch.log" 2>&1 &
AIW_MPID=$!
AIT_ALL_PIDS+=("$AIW_MPID")
sleep 4
snapshot "$AIT_TMPDIR/snap3.txt"
AIW_PID=$(analyze_snap "$AIT_TMPDIR/snap3.txt" 0 "$KPIDS,$KEEPER_PID,$PROXY_NPID" | grep "^ALIEN_WATCH" | head -1 | cut -f2)
if [ -n "$AIW_PID" ] && win_alive "$AIW_PID"; then
  pass "AI 窗 --force 挂载成功且驻留（pid=$AIW_PID）"
else
  fail "AI 窗哨兵未驻留（got: $AIW_PID）"
fi
AIW_201=$(awk -F'\t' -v t="$T_FORCE" '$1>=t && $2=="POST" && $3=="/api/v1/sentinels" && $4==201' "$ACCESS_LOG" | wc -l)
[ "${AIW_201:-0}" -ge 1 ] && pass "AI 窗 --force 注册 201（访问日志 sentinel 注册端点）" || fail "访问日志未见 AI 窗 201 注册"
RET_LINE=""
RET_DEADLINE=$((SECONDS + 25))
while [ "$SECONDS" -lt "$RET_DEADLINE" ]; do
  RET_LINE=$(grep "被 --force 顶替" "$KLOG" | tail -1)
  [ -n "$RET_LINE" ] && break
  sleep 2
done
if [ -n "$RET_LINE" ] && echo "$RET_LINE" | grep -q "退让不反击" && echo "$RET_LINE" | grep -q "已被后续挂载顶替（现持有者="; then
  pass "keeper 子哨兵 poll 404 退 4 + stderr 退位文案被 keeper 捕获写日志留痕（含「已被后续挂载顶替（现持有者=…）」）"
  echo "    退让行: $(echo "$RET_LINE" | head -c 260)"
else
  fail "keeper 退让留痕缺失或文案不符（got: ${RET_LINE:-无}）"
fi
# 退位时序=顶替后 W1 下一轮 poll 撞 404 才自退（poll 空轮间隔=服务端回显
# interval_sec，十秒级）——等待窗须覆盖完整 poll 周期+进程清理，60s 两周期稳。
if wait_native_gone "$W1_PID" 60 2>/dev/null; then
  pass "keeper 子哨兵 W1 已退位消亡（pid=$W1_PID）"
else
  fail "W1 未退出（pid=$W1_PID 仍活）"
fi
sleep 8
AIW_POLL=$(awk -F'\t' -v t="$T_FORCE" '$1>=t && $2=="POST" && $3 ~ /^\/api\/v1\/sentinels\/[0-9]+\/poll/' "$ACCESS_LOG" | wc -l)
[ "${AIW_POLL:-0}" -ge 2 ] && pass "AI 窗 201 正常值守（顶替后 poll 心跳 $AIW_POLL 次）" || fail "AI 窗值守 poll 心跳不足（$AIW_POLL 次）"

# keeper 退让零反击：观察窗 ≥2 tick，sentinel 注册端点计数 0 + 零新 spawn
WIN_START_S=$(now_s)
WIN_START_L=$(wc -l < "$KLOG")
sleep $((TICK * 2 + 2))
WIN_END_S=$(now_s)
WIN_REG=$(awk -F'\t' -v s="$WIN_START_S" -v e="$WIN_END_S" '$1>=s && $1<=e && $2=="POST" && $3=="/api/v1/sentinels"' "$ACCESS_LOG" | wc -l)
WIN_SPAWN=$(tail -n +$((WIN_START_L + 1)) "$KLOG" | grep -c "watch 子进程已 spawn")
if [ "${WIN_REG:-0}" = "0" ] && [ "${WIN_SPAWN:-0}" = "0" ]; then
  pass "keeper 退让零反击：观察窗（≥2 tick）内 sentinel 注册端点计数 0 + 零补挂 spawn"
else
  fail "keeper 反击成立：观察窗注册 $WIN_REG 次 / spawn $WIN_SPAWN 次"
fi

# AI 窗哨兵消亡 → keeper 下轮 tick 补挂 201
kill_native "$AIW_PID"
kill "$AIW_MPID" 2>/dev/null || true
echo "==> AI 窗哨兵已终止，等待行失活+keeper 补挂…"
REBORN=""
RB_DEADLINE=$((SECONDS + 60))
while [ "$SECONDS" -lt "$RB_DEADLINE" ]; do
  NEWREG=$(awk -F'\t' -v s="$WIN_END_S" '$1>=s && $2=="POST" && $3=="/api/v1/sentinels" && $4==201' "$ACCESS_LOG" | wc -l)
  ALIVE2=$(status_alive_count "$EXEC_SESSION" "$EXEC_ROLE")
  if [ "${NEWREG:-0}" -ge 1 ] && [ "${ALIVE2:-0}" -ge 1 ]; then REBORN=1; break; fi
  sleep 3
done
if [ -n "$REBORN" ]; then
  pass "AI 窗哨兵消亡后 keeper 下轮 tick 补挂 201 且恢复在岗（status alive=$ALIVE2）"
else
  fail "keeper 未在 AI 窗消亡后补挂（reg201=$NEWREG alive=$ALIVE2）"
fi

# ---- 幕④：基线跨重启 ------------------------------------------------------------
echo "==> 幕④：keeper 停机 → 停机期消息 → 重启照常拉起"
K4_WPID=$(keeper_watch_pids_alive "$KLOG" | awk -F, '{print $NF}')
kill_native "$KEEPER_PID"
wait_native_gone "$KEEPER_PID" 10 || fail "幕④：keeper 停机后进程未消失"
if [ -n "$K4_WPID" ] && ! win_alive "$K4_WPID"; then
  pass "幕④停机面：keeper 退出后其子哨兵同步消亡（pid=$K4_WPID，Job 树杀面）"
else
  fail "幕④停机面：keeper 退出后子哨兵残留（pid=$K4_WPID）"
fi
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" \
  --body "E2E 任务三（keeper 停机期到达）：在当前工作区创建文件 restart_marker.txt，内容恰为一行：$RESTART_TAG。完成后先 aiteam poll 查看信箱，再用 aiteam ack 推进消费位点（把信箱中全部未消费消息标记为已消费），然后向 controller 回执（--body 含 $RESTART_TAG），最后立即结束回合；回合内禁止挂任何后台任务。" \
  > /dev/null
echo "==> 停机期消息已发；重启 keeper…"
KLOG2="$AIT_TMPDIR/keeper-restart.log"
K2R_OUT=$(start_keeper "$KEEPER_JSON" "$KLOG2" "$WS")
if parse_keeper_start "$K2R_OUT"; then
  KEEPER_MPID2="$K_MPID"; KEEPER_PID2="$K_NPID"
  AIT_ALL_PIDS+=("$KEEPER_MPID2")
else
  echo "FAIL: keeper 重启失败" >&2
  exit 1
fi
echo "OK: keeper 重启 (msys pid=$KEEPER_MPID2, native pid=$KEEPER_PID2)"
grep -q "启动回收" "$KLOG2" && pass "重启走启动回收链（keeper-restart.log 含启动回收行）" || fail "重启无启动回收行"
R3_ID=""
R3_DEADLINE=$((SECONDS + 900))
while [ "$SECONDS" -lt "$R3_DEADLINE" ]; do
  R3_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE state='done' AND session='$EXEC_SESSION' AND id > ${R2_ID:-0} ORDER BY id DESC LIMIT 1" 2>/dev/null)
  [ -n "$R3_ID" ] && break
  sleep 3
done
if [ -n "$R3_ID" ]; then
  pass "停机期消息照常拉起并 done（run_id=$R3_ID > 重启前最大 $R2_ID——基线不重取不吞消息）"
else
  fail "停机期消息 900s 内未 done（疑似被当基线前积压吞掉）"
  db_query "$DB_ABS" "SELECT id,state,skipped_reason,event_seq,baseline_seq FROM keeper_runs ORDER BY id"
fi
if [ "$(cat "$WS/restart_marker.txt" 2>/dev/null)" = "$RESTART_TAG" ]; then
  pass "幕④产物：restart_marker.txt 精确匹配"
else
  fail "幕④产物：restart_marker.txt 缺失或内容不符"
fi
NEW_SKIPS=$(db_query "$DB_ABS" "SELECT COUNT(*) FROM keeper_runs WHERE session='$EXEC_SESSION' AND state='skipped' AND id > ${R2_ID:-0}" 2>/dev/null)
[ "${NEW_SKIPS:-0}" = "0" ] && pass "重启后零新增 skipped 行（停机期消息未被吞）" || fail "重启后出现新增 skipped 行（$NEW_SKIPS）"
BASES=$(db_query "$DB_ABS" "SELECT DISTINCT COALESCE(baseline_seq,-1) FROM keeper_runs WHERE session='$EXEC_SESSION' AND baseline_seq IS NOT NULL" 2>/dev/null | sort -u | paste -sd, -)
WBASE=$(db_query "$DB_ABS" "SELECT COALESCE(baseline_seq,-1) FROM keeper_runs WHERE id=${WARM_ID:-0}" 2>/dev/null)
if [ "$BASES" = "$WBASE" ]; then
  pass "基线跨重启持久化：全行 baseline_seq 一致（$BASES，未重取）"
else
  fail "基线跨重启漂移（distinct=[$BASES]，首接管=$WBASE）"
fi

# ---- 幕⑤：「旧实况形态」变体（建1 兜底三断言）-----------------------------------
echo "==> 幕⑤：变体工作区（旧纪律实况件）+ 短时限强制超时强杀"
kill_native "$KEEPER_PID2"
wait_native_gone "$KEEPER_PID2" 10 || fail "幕⑤前置：keeper 重启实例未停干净"
KVLOG="$AIT_TMPDIR/keeper-var.log"
T_KV=$(now_s)
KV_OUT=$(start_keeper "$KEEPER_VAR_JSON" "$KVLOG" "$WS_VAR")
if parse_keeper_start "$KV_OUT"; then
  KEEPER_VMPID="$K_MPID"; KEEPER_VPID="$K_NPID"
  AIT_ALL_PIDS+=("$KEEPER_VMPID")
else
  echo "FAIL: keeper-var 启动失败" >&2
  exit 1
fi
echo "OK: keeper-var 起跑 (msys pid=$KEEPER_VMPID, native pid=$KEEPER_VPID)"
wait_first_sentinel_poll "$T_KV" 30 || fail "变体子哨兵首 poll 未落访问日志（30s）"
# 变体坐标预热消息（基线建基——镜像幕①A：变体坐标 keeper_runs 零登记行时首命中
# 处理取全局最大 seq 为基线；若首命中=变体任务消息自身，基线=自身 seq→被吞
# skipped(baseline)。先发一条预热消息让它当基线锚，再发任务消息必 runnable。）
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$VAR_ROLE" --body "变体坐标接管预热消息（预期被基线跳过，无需处理）。" > /dev/null
echo "==> 变体预热消息已发，等待 skipped(baseline) 留痕…"
VWARM_ID=""
VWARM_DEADLINE=$((SECONDS + 120))
while [ -z "$VWARM_ID" ] && [ "$SECONDS" -lt "$VWARM_DEADLINE" ]; do
  VWARM_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE state='skipped' AND skipped_reason='baseline' AND session='$VAR_SESSION' ORDER BY id DESC LIMIT 1" 2>/dev/null)
  sleep 2
done
[ -n "$VWARM_ID" ] && pass "变体预热消息登记 skipped(baseline)（变体坐标基线锚建立，run_id=$VWARM_ID）" \
  || fail "变体预热 120s 内未出现 skipped(baseline) 留痕"
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$VAR_ROLE" \
  --body "E2E 变体任务：用 Bash 工具在当前工作区依次创建 20 个文件 step01.txt 至 step20.txt。硬性要求：每次 Bash 调用恰好只创建一个文件（禁止一次调用创建多个），文件内容恰为该两位序号本身（如 step07.txt 内容为 07）。全部创建完成后向 controller 回执（--body 含 T7-VAR-DONE），然后立即结束回合；回合内禁止挂任何后台任务。" \
  > /dev/null
echo "==> 变体消息已发（20 文件顺序任务 × ${VAR_RUN_TIMEOUT}s 时限 → 必超时强杀），观测运行窗…"
V_ID=""
V_DEADLINE=$((SECONDS + 120))
while [ "$SECONDS" -lt "$V_DEADLINE" ]; do
  V_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE session='$VAR_SESSION' AND state IN ('queued','running') ORDER BY id DESC LIMIT 1" 2>/dev/null)
  [ -n "$V_ID" ] && break
  sleep 2
done
[ -n "$V_ID" ] || V_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE session='$VAR_SESSION' ORDER BY id DESC LIMIT 1" 2>/dev/null)
if [ -n "$V_ID" ]; then
  pass "变体回合拉起（run_id=$V_ID）"
else
  fail "变体回合未拉起"
fi
KVPIDS=$(keeper_watch_pids "$KVLOG")
V_PID=$(db_query "$DB_ABS" "SELECT pid FROM keeper_runs WHERE id=${V_ID:-0}" 2>/dev/null)
# 断言①：回合窗内（2 快照）e2e 域零 aiteam watch（keeper-var 子哨兵除外）
snapshot "$AIT_TMPDIR/snapv1.txt"
sleep 15
snapshot "$AIT_TMPDIR/snapv2.txt"
KV_KEEPERS="$KVPIDS,$KEEPER_VPID,$PROXY_NPID"
ANALYZEV=$( { analyze_snap "$AIT_TMPDIR/snapv1.txt" "${V_PID:-0}" "$KV_KEEPERS"; analyze_snap "$AIT_TMPDIR/snapv2.txt" "${V_PID:-0}" "$KV_KEEPERS"; } | sort -u)
ALIEN_V=$(echo "$ANALYZEV" | grep -E "ALIEN_WATCH|ALIEN_SHELL_WATCH")
LONGS_V=$(echo "$ANALYZEV" | grep "LONG_SLEEP")
if [ -z "$ALIEN_V" ]; then
  pass "幕⑤断言①：旧纪律文本下回合进程树内零 aiteam watch 进程（2 快照）"
else
  fail "幕⑤断言①违约：AI 按旧文本挂了哨兵 —— $ALIEN_V"
fi
LONGS_V_DESC=$(echo "$LONGS_V" | grep "DESC")
[ -z "$LONGS_V_DESC" ] && pass "幕⑤附加：运行窗零长 sleep 进程${LONGS_V:+（NOTRACE: $LONGS_V）}" || fail "幕⑤附加：发现长 sleep —— $LONGS_V_DESC"
echo "==> 等待变体回合超时强杀（时限 ${VAR_RUN_TIMEOUT}s）…"
V_TERM=""
VT_DEADLINE=$((SECONDS + 150))
while [ "$SECONDS" -lt "$VT_DEADLINE" ]; do
  VS=$(db_query "$DB_ABS" "SELECT state||'|'||fail_reason FROM keeper_runs WHERE id=${V_ID:-0}" 2>/dev/null)
  [ "$VS" = "failed|超时" ] && { V_TERM=1; break; }
  sleep 3
done
if [ -n "$V_TERM" ]; then
  pass "幕⑤断言③前置：超时强杀路径触发（failed|超时，run_id=$V_ID）"
else
  fail "幕⑤断言③前置：未观测到 failed|超时（got: ${VS:-无}）"
  db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs WHERE session='$VAR_SESSION'"
fi
# 断言③：任何退出路径进程树全清无孤儿（强杀后两轮扫描；temp 特征进程仅容 keeper-var+代理）
sleep 3
snapshot "$AIT_TMPDIR/snapv3.txt"
sleep 5
snapshot "$AIT_TMPDIR/snapv4.txt"
ANALYZE_POST=$( { analyze_snap "$AIT_TMPDIR/snapv3.txt" 0 "$KV_KEEPERS"; analyze_snap "$AIT_TMPDIR/snapv4.txt" 0 "$KV_KEEPERS"; } | sort -u)
ORPHANS=$(echo "$ANALYZE_POST" | grep -E "ALIEN_WATCH|ALIEN_SHELL_WATCH|MARKER_PROC")
if [ -z "$ORPHANS" ]; then
  pass "幕⑤断言③：超时强杀后进程树全清无孤儿（alien watch=0、temp 特征残留=0，2 轮扫描）"
else
  fail "幕⑤断言③违约：孤儿/残留 —— $ORPHANS"
fi
# 断言②：keeper-var 日志零 404 退让事件
if ! grep -q "退让不反击" "$KVLOG" && ! grep -q "被 --force 顶替" "$KVLOG"; then
  pass "幕⑤断言②：keeper-var 日志零 404 退让事件（AI 未顶 keeper）"
else
  fail "幕⑤断言②违约：变体 keeper 日志出现退让事件"
fi

# ---- MSYS kill 收割时序专项核（T6 遗留⑥；含终局无孤儿）---------------------------
echo "==> MSYS kill 收割时序专项核（keeper 终止 → 树内子进程清零）"
# 语义=任务书「keeper 进程退出后短窗内 watch 子进程消失（Job KILL_ON_JOB_CLOSE
# 生效）；若 watch 永活=缺陷停手报备」。测法=kill 后连续快照采样 keeper-var 的
# 直接子进程（ppid 面）：不依赖「探测子哨兵恰在岗」的驻留窗（变体位点未推进时
# 探测生命仅 ~300ms/5s 周期，个体 pid 抓取有固有竞态）——kill 时树内有子进程则
# 测得收割窗，无子进程则采样全零同证零孤儿；树清零后 keeper-var 自身已死，新
# spawn 不再发生，采样即终态判定。
kill_native "$KEEPER_VPID"
T0=$(now_ms)
GONE=""
HM_DEADLINE=$((SECONDS + 30))
while [ "$SECONDS" -lt "$HM_DEADLINE" ]; do
  snapshot "$AIT_TMPDIR/snaph.txt"
  CHILDREN=$(awk -F'\t' -v k="$KEEPER_VPID" '$2==k' "$AIT_TMPDIR/snaph.txt" 2>/dev/null | wc -l)
  [ "${CHILDREN:-0}" = "0" ] && { GONE=1; break; }
  sleep 0.2
done
T1=$(now_ms)
ELAPSED=$((T1 - T0))
if [ -n "$GONE" ] && [ "$ELAPSED" -le 5000 ]; then
  pass "收割时序：keeper 终止 → 树内子进程 ≤${ELAPSED}ms 清零（≤5s 秒级窗，Job Object KILL_ON_JOB_CLOSE 生效）"
elif [ -n "$GONE" ]; then
  fail "收割时序偏慢：树内子进程 ${ELAPSED}ms 后才清零（>5s）"
else
  fail "收割时序：树内子进程 30s 未清零（疑似永活=真实缺陷，停手报备不修实现）"
fi
sleep 2
snapshot "$AIT_TMPDIR/snapfinal.txt"
RESID=$(analyze_snap "$AIT_TMPDIR/snapfinal.txt" 0 "$KV_KEEPERS" | grep -cE "ALIEN_WATCH|MARKER_PROC")
[ "${RESID:-0}" = "0" ] && pass "收割终局：零孤儿残留（alien watch=0、temp 特征进程=0）" || fail "收割终局仍有残留（$RESID 项）"

# ---- 幕⑥：零请求生产 8310 断言族 ------------------------------------------------
echo "==> 幕⑥：零请求生产 8310 断言族（访问日志闭环）"
KUA_N=$(awk -F'\t' '$5 ~ /^aiteam-keeper\//' "$ACCESS_LOG" | wc -l)
[ "${KUA_N:-0}" -ge 1 ] && pass "keeper 专属 UA 实证：访问日志含 aiteam-keeper/* 请求 $KUA_N 条" || fail "访问日志无 aiteam-keeper UA 请求"
KUA_BAD=$(awk -F'\t' '$5 ~ /^aiteam-keeper\// {
  ok=0
  if ($3 ~ /^\/api\/v1\/ping/) ok=1
  else if ($3 ~ /^\/api\/v1\/projects\/[^\/]+\/columns/) ok=1
  else if ($3 ~ /^\/api\/v1\/status/) ok=1
  else if ($3 ~ /^\/api\/v1\/messages/ && $2=="GET") ok=1
  if (!ok) print $2" "$3 }' "$ACCESS_LOG" | sort | uniq -c | paste -sd'; ' -)
if [ -z "$KUA_BAD" ]; then
  pass "keeper 全部 HTTP 请求 UA=aiteam-keeper/* 且端点集仅 {ping,columns,status,history GET}——零信箱族调用（AC4③）"
  awk -F'\t' '$5 ~ /^aiteam-keeper\// {print $2" "$3" → "$4}' "$ACCESS_LOG" | sort | uniq -c | sort -rn | head -4 | sed 's/^/      keeper UA 抽样: /'
else
  fail "keeper UA 请求触及越界端点 —— $KUA_BAD"
fi
KUA_FORBID=$(awk -F'\t' '$5 ~ /^aiteam-keeper\// && ($3 ~ /^\/api\/v1\/mailbox/ || ($2=="POST" && $3 ~ /^\/api\/v1\/messages/) || $3 ~ /^\/api\/v1\/acks/ || $3 ~ /\/receipt/ || $3 ~ /sentinels/)' "$ACCESS_LOG" | wc -l)
[ "${KUA_FORBID:-0}" = "0" ] && pass "keeper 进程零信箱接口/零回执/零哨兵端点调用（计数 0）" || fail "keeper UA 命中禁用端点 $KUA_FORBID 条"
T8310_LOG=$(grep -c "8310" "$ACCESS_LOG")
if [ "${T8310_LOG:-0}" = "0" ]; then
  pass "访问日志零 8310 字样"
else
  fail "访问日志出现 8310（$T8310_LOG 处）——命中行:"
  grep "8310" "$ACCESS_LOG" | head -3 | sed 's/^/      /'
fi
T8310_KLOG=$(cat "$KLOG" "$KLOG2" "$KVLOG" 2>/dev/null | grep -c "8310")
[ "${T8310_KLOG:-0}" = "0" ] && pass "keeper 日志（三实例）零 8310 字样" || fail "keeper 日志出现 8310"
T8310_WS=0
[ -e "$WS/.aiteam/cli.json" ] && T8310_WS=1
[ -e "$WS_VAR/.aiteam/cli.json" ] && T8310_WS=1
[ "$T8310_WS" = "0" ] && pass "E2E 工作区（主/变体）均不带 cli.json（无指向 8310 的连接配置）" || fail "工作区存在 cli.json"
T8310_TR=0
while IFS=$'\t' read -r o s; do
  case "${o}${s}" in *8310*) T8310_TR=1 ;; esac
done < <(db_query "$DB_ABS" "SELECT COALESCE(stdout,''),COALESCE(stderr,'') FROM keeper_runs WHERE state IN ('done','failed')")
[ "$T8310_TR" = "0" ] && pass "回合转录（stdout/stderr 落档）零 8310 字样" || fail "回合转录出现 8310"
ALLCLI=$(awk -F'\t' '$5 ~ /^Go-http-client/ && ($3 ~ /^\/api\/v1\/mailbox/ || $3 ~ /^\/api\/v1\/acks/)' "$ACCESS_LOG" | wc -l)
[ "${ALLCLI:-0}" -ge 1 ] && pass "回合内 AI 自跑 poll/ack 经访问日志实证（CLI UA 信箱族 $ALLCLI 条——与 keeper UA 面区分）" || fail "访问日志无 CLI UA 信箱族调用"

# ---- 清场（按 PID 精确）+ 端口释放核 + 生产 8310 复检 -----------------------------
echo "==> 清场：按 PID 精确收 keeper/代理/serve → 端口 → 目录"
for p in "$KEEPER_PID" "$KEEPER_PID2" "$KEEPER_VPID"; do
  if [ -n "$p" ] && [ "$p" != "0" ] && win_alive "$p"; then kill_native "$p"; fi
done
sleep 1
if [ -n "${PROXY_NPID:-}" ] && win_alive "$PROXY_NPID"; then kill_native "$PROXY_NPID"; fi
kill "$PROXY_PID" 2>/dev/null || true
# 兜底扫本实例 temp 特征残留（命令行含 tmpdir 名精确识别；排除快照 powershell 自身）
if command -v powershell >/dev/null 2>&1; then
  STRAY=$(powershell -NoProfile -Command "Get-CimInstance Win32_Process | Where-Object { \$_.ProcessId -ne \$PID -and \$_.CommandLine -like '*$TMP_MARKER*' } | Select-Object -ExpandProperty ProcessId" 2>/dev/null | tr -d '\r' | tr '\n' ' ')
  if [ -n "$STRAY" ]; then
    echo "WARN: 发现本 e2e 特征残留进程，按 PID 精确清: $STRAY" >&2
    for p in $STRAY; do kill_native "$p"; done
  fi
fi
stop_server
if ait_port_taken "$SERVE_PORT"; then
  fail "端口 $SERVE_PORT 清场后仍被占用"
else
  pass "端口 $SERVE_PORT（temp serve）已释放"
fi
if ait_port_taken "$PROXY_PORT"; then
  fail "端口 $PROXY_PORT（代理）清场后仍被占用"
else
  pass "端口 $PROXY_PORT（访问日志代理）已释放"
fi
# 单判定（P2-7③）：删净=pass；未删净=fail 一次且不再 pass 同一判据（旧形态先
# fail 再无条件 pass 同面——输出自相矛盾）
TMP_LEFT=""
for d in "${AIT_ALL_TMPDIRS[@]:-}"; do
  [ -n "$d" ] && [ -d "$d" ] && TMP_LEFT="$TMP_LEFT $d"
done
if [ -z "$TMP_LEFT" ]; then
  pass "temp 目录已删净（含 keeper.json/provider 配置/工作区/库文件/访问日志）"
else
  fail "temp 目录未删净:$TMP_LEFT"
fi
# 生产 8310 复检（P2-7④ 基线化：仅起始可达才复检；起始不可达=SKIP 面说明不计 FAIL）
if [ "$PROD_BASELINE_UP" = "1" ]; then
  PROD_PING=$(curl -fsS -m 5 http://127.0.0.1:8310/api/v1/ping 2>/dev/null | head -c 120)
  if echo "$PROD_PING" | grep -q '"version"'; then
    pass "生产 8310 复检健康（零触碰：$PROD_PING）"
  else
    fail "生产 8310 复检异常（起始可达→收尾不可达，got: ${PROD_PING:-无响应}）"
  fi
else
  echo "SKIP（复检面）: 生产 8310 起始不可达（基线面）——复检跳过不计 FAIL（本机无生产 serve 属正常环境）"
fi

summary
