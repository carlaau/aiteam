#!/usr/bin/env bash
# =============================================================================
# keeper-deploy-e2e.sh —— b2-T6 E2E 实战部署演练（b2-spec R6/AC6：temp 库全链
# +自愈幕+隔离断言三件+双面 cmp）。
#
# 五幕：
#   幕0 三绑定（R6.1）：temp serve（随机高端口+temp 目录）+访问日志转发代理
#        （serve 无访问日志，E2E 侧 python 转发代理承载断言面）+keeper.json 全份
#        演练配置（server/db_path/坐标清单一律指 temp）+演练专用身份（demo-p/
#        controller_demo、demo-01/executor_demo——禁用本仓真实身份）+演练工作区
#        =temp 目录带独立 .aiteam/cli.json（指 temp，零 8310）。
#   幕1 演练链（R6.2 前半）：前台 keeper 进程起跑（非服务形态——NSSM 实装=批后
#        用户在环项）→坐标清单代挂→send 模拟命中→spawn 执行端 headless 回合
#        （node+zcode.cjs 产物=other/ZCode 仓外路径，provider temp 生成）→回合
#        内 AI 自跑 poll/ack/send→DONE 退出→哨兵自动补挂（spawn 后立即补挂→
#        tick 维持）。
#   幕2 自愈幕（R6.2 核心）：长任务回合在途（running 行在证+回合进程树在证）→
#        前台进程 taskkill 强杀（非优雅路径——正对「断电自愈」架构主张）→重启→
#        启动回收三步序断言（清扫身份核验〔pid 消亡形态〕→running→queued〔50ms
#        状态机实拍迁移观测〕→进巡检续跑完成——该 running 行同 id 回 queued 续
#        跑至 done+产物补齐+回执到 controller+哨兵恢复在岗）。NSSM 服务级断电
#        自愈（服务崩溃自拉）=批后用户在环项——本脚本零动作。
#   幕3 隔离断言三件（R6.3）：①temp serve 访问日志 User-Agent 闭环（aiteam-
#        keeper/<版本> 全量落代理日志且端点集干净零信箱族）；②演练进程树按 PID
#        核 TCP 连接表零生产端口连接（netstat -ano 按演练 PID 过滤——零 :8310，
#        回合运行窗两轮施测）；③总控验收面预演=生产 status 端点看板豁免 GET
#        （不带身份四头——middleware.go 看板可选四头豁免面，零心跳 upsert 零写）
#        零 demo 坐标痕迹（演练身份零生产侧登记）。附带：keeper
#        配置 server 指 temp+子进程命令行与环境含 temp 地址+全量日志/转录/工作区
#        配置零 8310。
#   幕4 双面 cmp 终核（R6.4）：技能三件改写后 .agents/skills/ 与
#        internal/assets/skills/ 逐字节零差异（cmp 三对）。
#
# 生产接管边界（R6.5 红线声明）：生产 8310 侧 keeper 服务正式启用与撤 AI 窗哨兵
# =批后动作候用户令——本脚本零动作；演练全程生产侧零写动作（唯一生产触点=
# 幕3③ 生产 status 端点看板豁免 GET——不带身份四头，不触发心跳 upsert，零会话
# 行写动作〔P2-7⑤：旧 CLI status --global 带真实身份四头会经心跳中间件 upsert
# 生产会话行=写副作用，已退役〕+清场终核 ping 复检（基线化），均只读 GET）。
#
# 红线自证：演练链路仅与 temp server（127.0.0.1 随机高端口，经 temp 代理）通信
# ——生产 8310 及其库文件零触碰（只读观测面除外）；演练身份零本仓真实身份；
# 密钥零回显（provider key 只写 temp 个人配置文件——落盘即收紧权限〔当前用户
# 只读〕，不进日志/断言输出/本脚本回显）；清场=PID 精确+端口释放核+temp 目录
# 删净。
#
# 执行端前置（缺任一则 SKIP 退出 3——独立退出码防假绿，与 PASS=0/FAIL=1 区分；
# 不算 FAIL——执行端为仓外可选产物）：
#   1) node ≥20 在 PATH；2) zcode.cjs（ZCODE_CLI_PATH 覆盖 > 主仓根旁 other/ >
#   仓根旁 other/，research §3.1 形态）；3) 桌面 OAuth key 源 ~/.zcode/v2/
#   config.json 的 builtin:bigmodel-coding-plan apiKey（零回显）；4) python。
#   注：幕3③ 生产侧观测不可达按 FAIL 如实呈报（隔离断言面，环境事实）；
#   清场终核 8310 复检基线化——仅起始可达才复检，起始不可达跳过复检不计 FAIL
#   （P2-7④，无生产 serve 机器不再产出与被测对象无关的红）。
#
# 用法：bash scripts/acceptance/keeper-deploy-e2e.sh（仓根或任意目录可跑；判据
# FAIL>0 退出 1；SKIP 退出 3〔独立码防假绿〕）。单轮约 8~20 分钟（真实
# headless 回合×3：预热 skipped+主回合+自愈续跑回合）。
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
  echo "SKIP: keeper-deploy-e2e（$SKIP_REASON）——本机缺执行端前置，不算 FAIL（SKIP 退出码 3）"
  exit 3
fi

source "$SCRIPT_DIR/common.sh"

# ---- 常量（R6.1② 演练专用身份——禁用本仓真实身份 aiteam/05/executor-B 等）------
PROJ="demo-proj"; COL="demo-c1"
EXEC_SESSION="demo-01"; EXEC_ROLE="executor_demo"   # 演练执行端坐标（keeper 管辖）
CTL_SESSION="demo-p";   CTL_ROLE="controller"       # 演练总控坐标（role=controller 为
# 服务端合法形态三形态之一，非本仓专属身份；隔离面=project demo-proj+session demo-p）
MARKER1="B2-E2E-MARKER-ONE"
HEAL_A="B2-E2E-HEAL-STEP-A"; HEAL_B="B2-E2E-HEAL-STEP-B"
RECEIPT_TAG="B2-E2E-RECEIPT"; HEAL_RECEIPT="B2-E2E-HEAL-DONE"
E2E_TOKEN="b2-e2e-local-token" # temp serve 未开 token 校验；keeper 配置面要求必填故显式给
TICK=5                         # keeper 巡检间隔（时序断言基准）
HEAL_SLEEP=20                  # 自愈幕在途任务的中段 sleep 秒数（强杀时点窗口保障）
# 幕3③ 生产侧观测=看板豁免 GET（P2-7⑤）——不带任何身份四头（零心跳 upsert 零写），
# 演练身份与本仓真实身份都不出现在生产请求面（旧「真实身份四头观测」形态已退役：
# 心跳中间件会 upsert 生产会话行=写副作用，违背「生产侧零写动作」头注红线）。

# ---- Windows 进程工具（native pid 面；MSYS kill -0 不适用 native pid）---------
win_alive() { tasklist //FI "PID eq $1" //NH 2>/dev/null | awk -v p="$1" '$2==p{f=1} END{exit !f}'; }
kill_native() { taskkill //F //PID "$1" >/dev/null 2>&1 || true; }
wait_native_gone() { # wait_native_gone <native_pid> <超时秒>
  local deadline=$((SECONDS + $2))
  while win_alive "$1" && [ "$SECONDS" -lt "$deadline" ]; do sleep 0.2; done
  ! win_alive "$1"
}
now_s() { "$PY" -I -c "import time;print(int(time.time()))"; }

# ---- temp serve（db.path 绝对路径形态，同 b1 keeper-e2e.sh）--------------------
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

# ---- 访问日志转发代理（隔离断言① UA 闭环断言基座，形态同 b1 keeper-e2e.sh）------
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
wait_run_id_done() { # wait_run_id_done <run_id> <超时秒>
  local deadline=$((SECONDS + $2))
  while [ "$SECONDS" -lt "$deadline" ]; do
    [ "$(run_state "$1")" = "done" ] && return 0
    sleep 3
  done
  return 1
}
wait_first_sentinel_poll() { # wait_first_sentinel_poll <起点epoch> <超时秒> —— 等
  # watch 子哨兵首 poll 落访问日志（信箱位点惰性初始化防呆：确认子哨兵已开始
  # poll 再投递消息，杜绝首消息被 lazyInit 位点吞掉的竞态）
  local t0="$1" deadline=$((SECONDS + $2))
  while [ "$SECONDS" -lt "$deadline" ]; do
    awk -F'\t' -v t="$t0" '$1>=t && $2=="POST" && $3 ~ /^\/api\/v1\/sentinels\/[0-9]+\/poll/ {f=1; exit} END{exit !f}' \
      "$ACCESS_LOG" 2>/dev/null && return 0
    sleep 1
  done
  return 1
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

# ---- keeper 子哨兵/进程树 pid 面 ------------------------------------------------
keeper_watch_pids() { # keeper.log spawn 行 pid= 提取（数值排序——时序最新在尾）
  grep 'watch 子进程已 spawn' "$1" 2>/dev/null | grep -oE 'pid=[0-9]+' | cut -d= -f2 | sort -un | paste -sd, -
}
keeper_watch_pids_alive() { # spawn 清单筛当前仍活（数值降序=最新优先）
  local logf="$1" out="" p
  for p in $(grep 'watch 子进程已 spawn' "$logf" 2>/dev/null | grep -oE 'pid=[0-9]+' | cut -d= -f2 | sort -unr); do
    if win_alive "$p"; then out="$out,$p"; fi
  done
  echo "${out#,}"
}

# ---- 隔离断言② 工具：演练进程树 PID 集 + TCP 连接表零生产端口核 -----------------
# 演练进程树 PID 集=命令行含 temp 实例特征（TMP_MARKER）的全部进程 + keeper 本体
# native pid + keeper.log spawn 出的 watch 子哨兵 pid（watch 命令行不含 temp 特征，
# 从 keeper 日志补齐——树清点零遗漏）。
drill_pids() {
  local ps_pids
  ps_pids=$(powershell -NoProfile -Command "Get-CimInstance Win32_Process | Where-Object { \$_.ProcessId -ne \$PID -and \$_.CommandLine -like '*$TMP_MARKER*' } | Select-Object -ExpandProperty ProcessId" 2>/dev/null | tr -d '\r' | tr '\n' ' ')
  echo "$(echo "$ps_pids ${KEEPER_PID:-} $(keeper_watch_pids "${KLOG:-/dev/null}" | tr ',' ' ') $(keeper_watch_pids "${KLOG2:-/dev/null}" | tr ',' ' ')" | tr ' ' '\n' | grep -E '^[0-9]+$' | sort -un | tr '\n' ' ')"
}
tcp_no_8310() { # tcp_no_8310 <标签> —— netstat -ano 按演练 PID 过滤，零 :8310 连接
  local label="$1" pids bad npid pids_show
  pids=$(drill_pids)
  npid=$(echo "$pids" | wc -w)
  pids_show=$(echo "$pids" | tr -s ' ' | sed 's/^ //;s/ $//')
  if [ "$(echo "$pids_show" | wc -w)" -gt 12 ]; then
    pids_show="$(echo "$pids_show" | cut -d' ' -f1-12) …"
  fi
  bad=$(netstat -ano -p TCP 2>/dev/null | awk -v pids="$pids" '
    BEGIN { n=split(pids, a, /[ \t]+/); for (i=1;i<=n;i++) if (a[i] ~ /^[0-9]+$/) p[a[i]]=1 }
    $1=="TCP" && ($NF in p) && $0 ~ /:8310/ { print }')
  if [ -z "$bad" ]; then
    pass "隔离断言②〔$label〕：演练进程树 $npid 个 PID 全量核 TCP 连接表——零 :8310 生产端口连接（PID 集: $pids_show）"
  else
    fail "隔离断言②〔$label〕违约：演练进程树存在 :8310 连接 —— $bad"
  fi
}

# ---- keeper 启动工具（形态同 b1：stdout=「msys_pid native_pid」；native pid 取自
# aiteam-keeper.lock 持有者摘要——每次取锁必覆写=当前实例权威面。tail -c +2 跳过
# 锁字节——keeper 存活期持 Windows 强制排他锁，读该字节撞 ERROR_LOCK_VIOLATION）。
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
parse_keeper_start() { # parse_keeper_start <输出> → 设全局 K_MPID/K_NPID
  K_MPID=$(echo "$1" | awk '{print $1}')
  K_NPID=$(echo "$1" | awk '{print $2}')
  if [ -z "$K_MPID" ] || [ "$K_MPID" = "0" ] || [ "$K_NPID" = "0" ] || [ -z "$K_NPID" ]; then
    return 1
  fi
  return 0
}

# ---- 幕2 状态机实拍器：10ms 紧轮询指定登记行 state 迁移序（running→queued 迁移
# 观测——首轮实测迁移窗宽仅 48ms〔42.414 重排队→42.462 重起跑〕，且 python 冷启
# 动耗掉窗口头部，故 READY 门控：连接+首查预热完成后才放行主流程起 keeper，热环
# 10ms 粒度采样）。
setup_state_watcher() {
  cat > "$AIT_TMPDIR/state_watch.py" << 'PYEOF'
import sqlite3, sys, time
db, rid, timeout, outpath, readyfile = \
    sys.argv[1], int(sys.argv[2]), float(sys.argv[3]), sys.argv[4], sys.argv[5]
con = sqlite3.connect(db, timeout=10)
# 预热首查：连接与读路径就绪后落 READY——主流程见 READY 才起 keeper（消冷启动盲区）
pre = con.execute("SELECT state FROM keeper_runs WHERE id=?", (rid,)).fetchone()
with open(readyfile, "w") as f:
    f.write("ready %s" % (pre[0] if pre else "?"))
out = open(outpath, "w", encoding="utf-8")
t0 = time.time()
seen = []
last = None
while time.time() - t0 < timeout:
    row = con.execute("SELECT state, pid FROM keeper_runs WHERE id=?", (rid,)).fetchone()
    st = row[0] if row else "missing"
    if st != last:
        seen.append(st)
        out.write("%s\t%.2f\tpid=%s\n" % (st, time.time() - t0, row[1] if row else -1))
        out.flush()
        last = st
        if st == "done":
            break
    time.sleep(0.01)
out.write("SEQ\t%s\n" % ">".join(seen))
out.close()
PYEOF
}

# ---- 生产 8310 基线探测（P2-7④ 清场终核基线化：起始可达才复检零触碰；起始
# 不可达=终核复检跳过不计 FAIL——无生产 serve 机器不再产出与被测对象无关的红；
# 幕3③ 隔离断言面不受此影响，不可达仍按 FAIL 如实呈报）--------------------------
PROD_BASELINE_UP=0
if curl -fsS -m 5 http://127.0.0.1:8310/api/v1/ping 2>/dev/null | grep -q '"version"'; then
  PROD_BASELINE_UP=1
  echo "OK: 生产 8310 基线可达（清场终核将复检零触碰）"
else
  echo "SKIP（复检面）: 生产 8310 起始不可达（基线面）——清场终核复检跳过，不计 FAIL"
fi

# ==== harness 起（temp serve+代理+seed）=========================================
e2e_start_server || { echo "FAIL: temp serve 启动失败" >&2; exit 1; }
start_proxy || exit 1
SERVE_PORT="${AIT_URL##*:}"
TMP_MARKER="$(basename "$AIT_TMPDIR")"
echo "==> 全程仅与 temp server（经 temp 代理）通信: $PROXY_URL → $AIT_URL（生产 8310 零触碰）"

ait_seed_domain "$DB_ABS" "$PROJ" "$COL" || { echo "FAIL: seed 失败" >&2; exit 1; }
# controller 信箱位点预置（防 receipt 落表晚于首 poll 被 lazyInit 位点吞掉）
ai_cli "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" poll > /dev/null 2>&1

# ==== 幕0：三绑定（R6.1）=========================================================
echo "==> 幕0：三绑定（keeper 配置全份指 temp+演练专用身份+独立 cli.json 工作区）"

# 绑定③ 演练工作区：temp 目录+独立 .aiteam/cli.json（指 temp）+真实仓库形态最小件
WS="$AIT_TMPDIR/ws"
mkdir -p "$WS/.aiteam"
cp "$AIT_REPO_ROOT/AGENTS.md" "$WS/AGENTS.md"
cp "$AIT_REPO_ROOT/docs/planning/_template/onboarding.md" "$WS/.aiteam/onboarding.md"
printf '{"_doc":"b2-E2E 演练专用连接配置（仅指 temp 演练 serve）","server":"%s","token":"%s"}\n' \
  "$PROXY_URL" "$E2E_TOKEN" > "$WS/.aiteam/cli.json"
if [ "$(grep -c "AI 禁动哨兵" "$WS/.aiteam/onboarding.md")" = 1 ] && \
   [ "$(grep -c "禁挂任何常驻后台任务" "$WS/.aiteam/onboarding.md")" = 1 ]; then
  pass "绑定③ 演练工作区 onboarding 副本=b2 改写模板（AI 禁动哨兵×1 / 禁挂任何常驻后台任务×1）"
else
  fail "绑定③ 演练工作区 onboarding 副本纪律句缺失或重复"
fi
if grep -q "\"server\":\"$PROXY_URL\"" "$WS/.aiteam/cli.json" && \
   ! grep -q "8310" "$WS/.aiteam/cli.json"; then
  pass "绑定③ 工作区独立 cli.json 指 temp 代理且零 8310（无任何指向生产 8310 的配置）"
else
  fail "绑定③ 工作区 cli.json 指向异常"
fi

# temp 个人 provider 配置（api-key 形态；密钥零回显；复用 b1 keeper-e2e 形态）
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

# 绑定①+② keeper.json：全份演练配置（server/db_path/坐标清单一律指 temp）+演练
# 专用身份（demo-01/executor_demo——禁用本仓真实身份 aiteam/05/executor-B 等）
DB_WIN=$(cygpath -m "$DB_ABS" 2>/dev/null || echo "$DB_ABS")
WS_WIN=$(cygpath -m "$WS" 2>/dev/null || echo "$WS")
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
if grep -q "\"server\": \"$PROXY_URL\"" "$KEEPER_JSON" && \
   grep -q "\"db_path\": \"$DB_WIN\"" "$KEEPER_JSON" && \
   grep -q "\"cwd\": \"$WS_WIN\"" "$KEEPER_JSON" && \
   ! grep -q "8310" "$KEEPER_JSON"; then
  pass "绑定① keeper.json 三一律指 temp（server/db_path/坐标 cwd 全 temp，零 8310）"
else
  fail "绑定① keeper.json 指向异常（server/db_path/cwd 应全指 temp 且零 8310）"
fi
if grep -q '"session": "demo-01"' "$KEEPER_JSON" && grep -q '"role": "executor_demo"' "$KEEPER_JSON" && \
   ! grep -Eq '"(aiteam|05|executor-B|executor_B|ctl|controller|e2e-exec|executor_e2e)"' "$KEEPER_JSON"; then
  pass "绑定② 坐标=演练专用身份（demo-01/executor_demo，零本仓真实身份与 b1 E2E 身份）"
else
  fail "绑定② 坐标身份异常（应全演练专用且零真实身份）"
fi

# ==== 幕1：演练链（R6.2 前半）====================================================
KLOG="$AIT_TMPDIR/keeper.log"
echo "==> 幕1：前台 keeper 进程起跑（单实例锁+启动回收+managed 声明）"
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
if [ -f "$AIT_TMPDIR/aiteam-keeper.lock" ]; then
  pass "keeper 私有锁文件在位（aiteam-keeper.lock，库目录级）"
else
  fail "keeper 锁文件缺失"
fi
grep -q "keeper 主环启动" "$KLOG" || fail "keeper.log 无主环启动行"
if [ "$(head -c 1 "$WS/.aiteam/keeper-managed.json" 2>/dev/null)" = "[" ] && grep -q '"project"' "$WS/.aiteam/keeper-managed.json" 2>/dev/null; then
  pass "keeper-managed.json 数组声明落位演练工作区（管辖声明面，v0.5-b4 数组化）且 keeper_pid=$KEEPER_PID"
else
  fail "keeper-managed.json 未落位或非数组形态"
fi
wait_first_sentinel_poll "$T_K1" 30 || fail "子哨兵首 poll 未落访问日志（30s）"

# 幕1A：预热消息 → skipped(baseline)（基线锚建立，b1 同款）
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" --body "b2 部署演练预热消息（预期被基线跳过，无需处理）。" > /dev/null
echo "==> 预热消息已发，等待 skipped(baseline) 留痕…"
WARM_ID=""
WARM_DEADLINE=$((SECONDS + 150))
while [ -z "$WARM_ID" ] && [ "$SECONDS" -lt "$WARM_DEADLINE" ]; do
  WARM_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE state='skipped' AND skipped_reason='baseline' AND session='$EXEC_SESSION' ORDER BY id DESC LIMIT 1" 2>/dev/null)
  sleep 2
done
[ -n "$WARM_ID" ] && pass "预热消息登记 skipped(baseline)（基线锚建立，run_id=$WARM_ID）" \
  || fail "预热消息 150s 内未出现 skipped(baseline) 留痕"

# 幕1B：任务消息 → 命中 → headless 回合（AI 自跑 poll/ack/send+回执）→ done
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" \
  --body "b2 演练任务一（无人值守回合）：按顺序完成以下五步后立即结束回合。第1步：用 Bash 工具在当前工作区创建文件 marker.txt，内容恰为一行：$MARKER1。第2步：把环境变量 AITEAM_SERVER 的值原样写入当前工作区文件 env_server.txt（内容恰为该值一行，不要加任何其他文字）。第3步：用 aiteam poll 拉取你的信箱（aiteam 可执行文件用环境变量 AITEAM_BIN 的绝对路径调用，连接参数用环境变量 AITEAM_SERVER 与 AITEAM_TOKEN，身份四参 --project $PROJ --column $COL --session $EXEC_SESSION --role $EXEC_ROLE）。第4步：用 aiteam ack 推进消费位点（把你信箱中已处理完的消息标记为已消费）。第5步：用 aiteam send 向 controller 回执（--to-role $CTL_ROLE），--body 恰为：$RECEIPT_TAG marker1 done。除以上五步外不做任何其他操作；回合内禁止挂任何后台任务（watch/长 sleep/服务器）。" \
  > /dev/null
echo "==> 任务消息已发（写标记+环境核+回执），等待 running…"
R1_ID=""
R1_DEADLINE=$((SECONDS + 150))
while [ "$SECONDS" -lt "$R1_DEADLINE" ]; do
  R1_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE state='running' AND session='$EXEC_SESSION' ORDER BY id DESC LIMIT 1" 2>/dev/null)
  [ -n "$R1_ID" ] && break
  sleep 2
done
if [ -n "$R1_ID" ]; then
  pass "回合命中拉起（代挂 watch 命中→登记→spawn，run_id=$R1_ID）"
else
  fail "回合 150s 内未进入 running（命中链异常）"
  db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"
fi
grep -q "命中事件已登记" "$KLOG" && pass "keeper.log 含命中事件登记行" || fail "keeper.log 无命中事件登记行"
grep -q "回合子进程已 spawn" "$KLOG" && pass "keeper.log 含回合子进程 spawn 行（headless 执行端已拉起）" || fail "keeper.log 无回合 spawn 行"

# 回合运行窗内：子进程命令行含 temp 工作区（R6.3 附带断言——子进程命令行含 temp
# 地址/路径）+ 隔离断言② 第一轮施测（全树在窗）
if [ -n "${R1_ID:-}" ]; then
  sleep 4
  R1_PID=$(db_query "$DB_ABS" "SELECT pid FROM keeper_runs WHERE id=$R1_ID" 2>/dev/null)
  R1_CMDLINE=$(powershell -NoProfile -Command "(Get-CimInstance Win32_Process -Filter 'ProcessId=$R1_PID').CommandLine" 2>/dev/null | tr -d '\r')
  case "$R1_CMDLINE" in
    *"$WS_WIN"*)
      pass "回合子进程命令行含 temp 工作区路径（--cwd $WS_WIN——子进程命令行含 temp 断言）" ;;
    *)
      fail "回合子进程命令行未含 temp 工作区路径（got: ${R1_CMDLINE:0:160}）" ;;
  esac
  tcp_no_8310 "回合①运行窗"
fi

echo "==> 等待回合 done（时限 900s）…"
if [ -n "${R1_ID:-}" ] && wait_run_id_done "$R1_ID" 900; then
  pass "回合 done 落表（run_id=$R1_ID）"
else
  fail "回合 900s 内未 done"
  db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"
fi
if [ "$(cat "$WS/marker.txt" 2>/dev/null)" = "$MARKER1" ]; then
  pass "回合产物：marker.txt 精确匹配"
else
  fail "回合产物：marker.txt 缺失或内容不符（got: $(cat "$WS/marker.txt" 2>/dev/null | head -c 60)）"
fi
ENVVAL=$(cat "$WS/env_server.txt" 2>/dev/null)
if [ "$ENVVAL" = "$PROXY_URL" ]; then
  pass "回合环境：env_server.txt==temp 代理地址（子进程环境 AITEAM_SERVER 含 temp 地址，非 8310）"
else
  fail "回合环境断言失败：env_server.txt=「${ENVVAL:0:80}」期望 $PROXY_URL"
fi
RECEIPT=$(ai_cli "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" poll 2>/dev/null | grep -c "$RECEIPT_TAG")
if [ "${RECEIPT:-0}" -ge 1 ]; then
  pass "回合回执到 controller（AI 自跑 aiteam send，信箱含 $RECEIPT_TAG ×$RECEIPT）"
else
  fail "回合回执未到 controller"
fi
ACK_N=$(awk -F'\t' '$2=="POST" && $3 ~ /^\/api\/v1\/acks/' "$ACCESS_LOG" | wc -l)
[ "${ACK_N:-0}" -ge 1 ] && pass "访问日志见 POST /api/v1/acks ×$ACK_N（回合内 AI 自跑 ack 推进位点）" || fail "访问日志未见 ack 调用"

# 幕1C：哨兵自动补挂（spawn 后立即补挂→tick 维持）
sleep $((TICK * 2 + 2))
ALIVE=$(status_alive_count "$EXEC_SESSION" "$EXEC_ROLE")
if [ "${ALIVE:-0}" -ge 1 ]; then
  pass "哨兵自动补挂：回合毕后 keeper 子哨兵在岗（status alive=$ALIVE——tick 维持）"
else
  fail "哨兵自动补挂失败：status 无活哨兵"
fi
SPAWN_N=$(grep -c "watch 子进程已 spawn" "$KLOG" 2>/dev/null)
SPAWN_N=${SPAWN_N:-0}
[ "$SPAWN_N" -ge 2 ] && pass "keeper.log 代挂 spawn ×$SPAWN_N（≥2——回合拉起耗用一次+补挂新一次）" \
  || fail "keeper.log 代挂 spawn 仅 $SPAWN_N 次（补挂链未实证）"

# ==== 幕2：自愈幕（R6.2 核心）====================================================
echo "==> 幕2：长任务回合在途 → taskkill 强杀 → 重启 → 启动回收三步序"
ai_send "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" \
  --body "b2 演练任务二（自愈幕载体）：按顺序完成以下六步后立即结束回合。第1步：用 Bash 工具在当前工作区创建文件 heal_a.txt，内容恰为一行：$HEAL_A。第2步：用 Bash 工具执行 sleep $HEAL_SLEEP（恰一次调用，等待 $HEAL_SLEEP 秒后再继续）。第3步：用 Bash 工具在当前工作区创建文件 heal_b.txt，内容恰为一行：$HEAL_B。第4步：用 aiteam poll 拉取你的信箱（aiteam 可执行文件用环境变量 AITEAM_BIN 的绝对路径调用，连接参数用环境变量 AITEAM_SERVER 与 AITEAM_TOKEN，身份四参 --project $PROJ --column $COL --session $EXEC_SESSION --role $EXEC_ROLE）。第5步：用 aiteam ack 推进消费位点（把信箱中已处理完的消息标记为已消费）。第6步：用 aiteam send 向 controller 回执（--to-role $CTL_ROLE），--body 恰为：$HEAL_RECEIPT。除以上六步外不做任何其他操作；回合内禁止挂任何后台任务（watch/服务器）。" \
  > /dev/null
echo "==> 自愈载体消息已发（中段 sleep $HEAL_SLEEP 保障强杀窗），等待 running…"
KILL_ID=""
KILL_DEADLINE=$((SECONDS + 150))
while [ "$SECONDS" -lt "$KILL_DEADLINE" ]; do
  KILL_ID=$(db_query "$DB_ABS" "SELECT id FROM keeper_runs WHERE state='running' AND session='$EXEC_SESSION' ORDER BY id DESC LIMIT 1" 2>/dev/null)
  [ -n "$KILL_ID" ] && break
  sleep 2
done
if [ -n "$KILL_ID" ]; then
  pass "自愈载体回合拉起（run_id=$KILL_ID）"
else
  fail "自愈载体回合 150s 内未进入 running——自愈幕前置不成立，终止演练"
  db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"
  exit 1
fi
sleep 4
KILL_PID=$(db_query "$DB_ABS" "SELECT pid FROM keeper_runs WHERE id=$KILL_ID" 2>/dev/null)
KILL_STARTED=$(db_query "$DB_ABS" "SELECT started_at FROM keeper_runs WHERE id=$KILL_ID" 2>/dev/null)
if [ -n "$KILL_PID" ] && win_alive "$KILL_PID"; then
  pass "强杀时点在证：running 行在证（run_id=$KILL_ID pid=$KILL_PID started_at=$KILL_STARTED）+回合进程树根进程在证（win_alive）"
else
  fail "强杀时点在证失败：running 行 pid=「$KILL_PID」进程不在（回合提前消亡，自愈幕前置不成立）"
  db_query "$DB_ABS" "SELECT id,state,fail_reason FROM keeper_runs WHERE id=${KILL_ID:-0}"
  exit 1
fi
tcp_no_8310 "自愈幕强杀前运行窗"
echo "==> taskkill 强杀前台 keeper（非优雅路径）…"
kill_native "$KEEPER_PID"
wait_native_gone "$KEEPER_PID" 10 || fail "强杀后 keeper 进程未消失（pid=$KEEPER_PID）"
pass "前台 keeper 已 taskkill 强杀消亡（native pid=$KEEPER_PID，非优雅路径——零信号零收尾窗）"
if wait_native_gone "$KILL_PID" 10; then
  pass "强杀连带面：在途回合进程树同步消亡（Job KILL_ON_JOB_CLOSE 兜底，pid=$KILL_PID）"
else
  fail "强杀后在途回合进程残留（pid=$KILL_PID）"
fi
sleep 2
ORPHAN_STATE=$(run_state "$KILL_ID")
if [ "$ORPHAN_STATE" = "running" ]; then
  pass "崩溃孤儿态留证：强杀后登记行仍为 running（重启前态——回收迁移的输入面）"
else
  fail "强杀后登记行状态异常（期望 running 崩溃孤儿态，got: ${ORPHAN_STATE:-无}）"
fi

# 重启：状态机实拍器先起（READY 门控预热完成）→ keeper 再起
setup_state_watcher
TRANS_FILE="$AIT_TMPDIR/transitions.txt"
READY_FILE="$AIT_TMPDIR/watcher.ready"
rm -f "$TRANS_FILE" "$READY_FILE"
KLOG2="$AIT_TMPDIR/keeper-restart.log"
echo "==> 重启 keeper（状态机实拍预热中）…"
"$PY" -I "$AIT_TMPDIR/state_watch.py" \
  "$(cygpath -w "$DB_ABS" 2>/dev/null || echo "$DB_ABS")" "$KILL_ID" 40 \
  "$(cygpath -w "$TRANS_FILE" 2>/dev/null || echo "$TRANS_FILE")" \
  "$(cygpath -w "$READY_FILE" 2>/dev/null || echo "$READY_FILE")" &
WATCH_MPID=$!
AIT_ALL_PIDS+=("$WATCH_MPID")
READY_DEADLINE=$((SECONDS + 15))
while [ ! -f "$READY_FILE" ] && [ "$SECONDS" -lt "$READY_DEADLINE" ]; do sleep 0.2; done
if [ -f "$READY_FILE" ]; then
  pass "状态机实拍器就绪（READY 门控：连接+首查预热完成，重启前态=$(cat "$READY_FILE" | awk '{print $2}')）"
else
  fail "状态机实拍器 15s 未就绪（READY 门控超时）"
fi
KR_OUT=$(start_keeper "$KEEPER_JSON" "$KLOG2" "$WS")
if parse_keeper_start "$KR_OUT"; then
  KEEPER_MPID2="$K_MPID"; KEEPER_PID2="$K_NPID"
  AIT_ALL_PIDS+=("$KEEPER_MPID2")
else
  echo "FAIL: keeper 重启失败" >&2
  exit 1
fi
echo "OK: keeper 重启 (msys pid=$KEEPER_MPID2, native pid=$KEEPER_PID2)"
grep -q "keeper 主环启动" "$KLOG2" || fail "重启 keeper.log 无主环启动行"

# 启动回收三步序断言（R5.4：①清扫身份核验 ②running→queued ③进巡检）
REC_LINE=$(grep "启动回收完成" "$KLOG2" | head -1)
if [ -n "$REC_LINE" ] && echo "$REC_LINE" | grep -q "running=1"; then
  pass "启动回收② running→queued 迁移执行（汇总行: $(echo "$REC_LINE" | head -c 200)）"
else
  fail "启动回收汇总行缺失或 running 计数非 1（got: ${REC_LINE:-无}）"
fi
if grep -q "登记 pid 进程已消亡" "$KLOG2"; then
  pass "启动回收① 清扫身份核验执行（强杀致回合 pid 已消亡形态——核验后零误杀零清扫动作）"
else
  fail "启动回收清扫身份核验行缺失（got: $(grep '启动回收' "$KLOG2" | head -3 | tr '\n' '｜'))"
fi

# 启动回收迁移·日志链硬证明（确定性）：回收汇总 running=1（重启时该行在 running）
# +重启日志「回合起跑（队首出队）run_id=<同 id>」（dispatch 只消费 queued 行——出
# 队即该行已回 queued 的机械直证）+同 id 续跑 done（下方 wait 断言）。
DISPATCH_LINE=$(grep "回合起跑（队首出队）" "$KLOG2" 2>/dev/null | grep "run_id=$KILL_ID" | head -1)
if [ -n "$DISPATCH_LINE" ]; then
  pass "启动回收迁移·日志链：run_id=$KILL_ID 出队重起跑（队首出队仅消费 queued 行——该 running 行回 queued 机械直证）"
else
  fail "启动回收迁移·日志链缺失（重启日志无 run_id=$KILL_ID 队首出队行）"
fi
# 迁移实拍直证（补充观测：迁移窗宽亚秒级〔首轮实测 48ms〕，10ms 预热实拍器捕获
# 概率高；未捕获时迁移证明由上方日志链+续跑完成断言承担，不重复计 FAIL）
wait "$WATCH_MPID" 2>/dev/null || true
SEQ_LINE=$(grep '^SEQ' "$TRANS_FILE" 2>/dev/null | cut -f2)
case "$SEQ_LINE" in
  'running>queued>running'*|'queued>running'*)
    QUEUED_AT=$(awk -F'\t' '$1=="queued"{print $2}' "$TRANS_FILE" 2>/dev/null | head -1)
    pass "启动回收迁移·实拍直证：状态机 SEQ=$SEQ_LINE（10ms 预热实拍拍到 queued 停留，于实拍起点后 ${QUEUED_AT:-?}s）" ;;
  *)
    pass "启动回收迁移·实拍窗未捕获（SEQ=${SEQ_LINE:-空}——窗宽低于实拍粒度；迁移证明由日志链断言+续跑完成断言承担）" ;;
esac

echo "==> 等待续跑完成（时限 900s）…"
if wait_run_id_done "$KILL_ID" 900; then
  HEAL_PID=$(db_query "$DB_ABS" "SELECT pid FROM keeper_runs WHERE id=$KILL_ID" 2>/dev/null)
  HEAL_FINISHED=$(db_query "$DB_ABS" "SELECT finished_at FROM keeper_runs WHERE id=$KILL_ID" 2>/dev/null)
  if [ -n "$HEAL_PID" ] && [ "$HEAL_PID" != "$KILL_PID" ]; then
    pass "续跑完成：同 run_id=$KILL_ID 重执行 done 落表（pid $KILL_PID→$HEAL_PID 换树重跑，finished_at=$HEAL_FINISHED）"
  else
    pass "续跑完成：同 run_id=$KILL_ID done 落表（pid=${HEAL_PID:-0}，finished_at=$HEAL_FINISHED）"
  fi
else
  fail "续跑 900s 内未 done"
  db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"
fi
if [ "$(cat "$WS/heal_a.txt" 2>/dev/null)" = "$HEAL_A" ] && [ "$(cat "$WS/heal_b.txt" 2>/dev/null)" = "$HEAL_B" ]; then
  pass "续跑产物补齐：heal_a.txt/heal_b.txt 双标记精确匹配（强杀中断后重执行补齐全量产物）"
else
  fail "续跑产物缺失或不符（heal_a=$(cat "$WS/heal_a.txt" 2>/dev/null | head -c 40) heal_b=$(cat "$WS/heal_b.txt" 2>/dev/null | head -c 40)）"
fi
HEAL_RCPT=$(ai_cli "$PROXY_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" poll 2>/dev/null | grep -c "$HEAL_RECEIPT")
if [ "${HEAL_RCPT:-0}" -ge 1 ]; then
  pass "续跑回执到 controller（$HEAL_RECEIPT ×$HEAL_RCPT）"
else
  fail "续跑回执未到 controller"
fi
ROW_N=$(db_query "$DB_ABS" "SELECT COUNT(*) FROM keeper_runs WHERE session='$EXEC_SESSION'" 2>/dev/null)
[ "${ROW_N:-0}" -eq 3 ] && pass "命中幂等：重启后 watch 对未消费消息重命中零新增登记行（session 行数=3：预热 skipped+回合①+自愈回合）" \
  || fail "session 行数异常（got ${ROW_N:-0} 期望 3——疑似重复登记）"
sleep $((TICK * 2 + 2))
ALIVE2=$(status_alive_count "$EXEC_SESSION" "$EXEC_ROLE")
if [ "${ALIVE2:-0}" -ge 1 ]; then
  pass "启动回收③ 进巡检：重启后子哨兵恢复在岗（status alive=$ALIVE2）"
else
  fail "重启后子哨兵未恢复在岗"
fi

# ==== 幕3：隔离断言三件（R6.3）===================================================
echo "==> 幕3：隔离断言三件（UA 闭环 / TCP 零生产连接 / 生产 status 看板豁免 GET 零 demo 痕迹）"

# ① UA 闭环（temp serve 访问日志经代理承载）
KUA_N=$(awk -F'\t' '$5 ~ /^aiteam-keeper\//' "$ACCESS_LOG" | wc -l)
[ "${KUA_N:-0}" -ge 1 ] && pass "隔离断言① keeper 专属 UA 实证：访问日志含 aiteam-keeper/* 请求 $KUA_N 条" || fail "访问日志无 aiteam-keeper UA 请求"
KUA_BAD=$(awk -F'\t' '$5 ~ /^aiteam-keeper\// {
  ok=0
  if ($3 ~ /^\/api\/v1\/ping/) ok=1
  else if ($3 ~ /^\/api\/v1\/projects\/[^\/]+\/columns/) ok=1
  else if ($3 ~ /^\/api\/v1\/status/) ok=1
  else if ($3 ~ /^\/api\/v1\/messages/ && $2=="GET") ok=1
  if (!ok) print $2" "$3 }' "$ACCESS_LOG" | sort | uniq -c | paste -sd'; ' -)
if [ -z "$KUA_BAD" ]; then
  pass "隔离断言① keeper 全部 HTTP 请求 UA=aiteam-keeper/* 且端点集仅 {ping,columns,status,history GET}——零信箱族调用"
else
  fail "隔离断言① keeper UA 请求触及越界端点 —— $KUA_BAD"
fi
KUA_FORBID=$(awk -F'\t' '$5 ~ /^aiteam-keeper\// && ($3 ~ /^\/api\/v1\/mailbox/ || ($2=="POST" && $3 ~ /^\/api\/v1\/messages/) || $3 ~ /^\/api\/v1\/acks/ || $3 ~ /\/receipt/ || $3 ~ /sentinels/)' "$ACCESS_LOG" | wc -l)
[ "${KUA_FORBID:-0}" = "0" ] && pass "隔离断言① keeper 进程零信箱接口/零回执/零哨兵端点调用（计数 0）" || fail "keeper UA 命中禁用端点 $KUA_FORBID 条"

# ③ 总控验收面预演：生产 status 端点看板豁免 GET（P2-7⑤——不带身份四头，
# middleware.go 看板可选四头豁免面：不触发心跳 upsert，生产侧零写动作；
# 端点形态=CLI status --global 同源数据口 GET /api/v1/status?mode=overview）
# 零 demo 坐标痕迹
PROD_OUT="$AIT_TMPDIR/prod-status-global.txt"
PROD_HTTP=$(curl -sS -m 10 -o "$PROD_OUT" -w '%{http_code}' \
  "http://127.0.0.1:8310/api/v1/status?mode=overview" 2>/dev/null)
if [ "$PROD_HTTP" = "200" ]; then
  pass "隔离断言③ 前置：生产侧 status 看板豁免 GET 可达（HTTP 200——无身份四头，零心跳 upsert 零写）"
else
  fail "隔离断言③ 前置失败：生产 status GET HTTP=${PROD_HTTP:-000}（不可达/服务端异常；401=token 鉴权开态）——$(head -c 160 "$PROD_OUT" 2>/dev/null)"
fi
DEMO_HIT=$(grep -cE "demo-proj|demo-c1|demo-01|executor_demo|demo-p|controller_demo" "$PROD_OUT" 2>/dev/null || true)
if [ "${DEMO_HIT:-0}" = "0" ]; then
  pass "隔离断言③ 生产侧 status 零 demo 坐标痕迹（demo-proj/demo-c1/demo-01/executor_demo/demo-p/controller_demo 全零命中——演练身份零生产侧登记）"
else
  fail "隔离断言③ 违约：生产侧 status 输出发现演练身份痕迹 $DEMO_HIT 处"
  grep -nE "demo-proj|demo-c1|demo-01|executor_demo|demo-p|controller_demo" "$PROD_OUT" | head -3 | sed 's/^/      /'
fi
echo "    生产 status 抽样（前 240 字符）："
head -c 240 "$PROD_OUT" 2>/dev/null | tr '\n' ' ' | sed 's/^/      /'
echo

# ② 第二轮施测（重启后稳态窗——keeper+子哨兵全树在岗时刻）
tcp_no_8310 "重启后稳态窗"

# 全量零 8310 断言族（配置/日志/转录/工作区——库文件零触碰的配置与数据面佐证）
T8310_LOG=$(grep -c "8310" "$ACCESS_LOG")
if [ "${T8310_LOG:-0}" = "0" ]; then
  pass "访问日志零 8310 字样"
else
  fail "访问日志出现 8310（$T8310_LOG 处）——命中行:"
  grep "8310" "$ACCESS_LOG" | head -3 | sed 's/^/      /'
fi
T8310_KLOG=$(cat "$KLOG" "$KLOG2" 2>/dev/null | grep -c "8310")
[ "${T8310_KLOG:-0}" = "0" ] && pass "keeper 日志（两实例）零 8310 字样" || fail "keeper 日志出现 8310"
T8310_TR=0
while IFS=$'\t' read -r o s; do
  case "${o}${s}" in *8310*) T8310_TR=1 ;; esac
done < <(db_query "$DB_ABS" "SELECT COALESCE(stdout,''),COALESCE(stderr,'') FROM keeper_runs WHERE state IN ('done','failed')")
[ "$T8310_TR" = "0" ] && pass "回合转录（stdout/stderr 落档）零 8310 字样" || fail "回合转录出现 8310"
ALLCLI=$(awk -F'\t' '$5 ~ /^Go-http-client/ && ($3 ~ /^\/api\/v1\/mailbox/ || $3 ~ /^\/api\/v1\/acks/)' "$ACCESS_LOG" | wc -l)
[ "${ALLCLI:-0}" -ge 1 ] && pass "回合内 AI 自跑 poll/ack 经访问日志实证（CLI UA 信箱族 $ALLCLI 条——与 keeper UA 面区分）" || fail "访问日志无 CLI UA 信箱族调用"

# ==== 幕4：双面 cmp 终核（R6.4）==================================================
echo "==> 幕4：技能三件双面 cmp 终核"
CMP_FAIL=0
for s in idle-controller idle-executor online-executor; do
  if cmp -s "$AIT_REPO_ROOT/.agents/skills/$s/SKILL.md" "$AIT_REPO_ROOT/internal/assets/skills/$s/SKILL.md"; then
    pass "cmp 零差异：skills/$s/SKILL.md 双面逐字节一致（.agents/ ↔ internal/assets/）"
  else
    fail "cmp 出差异：skills/$s/SKILL.md 双面不一致"
    CMP_FAIL=1
  fi
done

# ==== 清场（PID 精确）+ 端口释放核 + temp 删净 + 生产 8310 复检 ====================
echo "==> 清场：按 PID 精确收 keeper/子哨兵/代理/serve → 端口 → 目录"
for p in "$KEEPER_PID" "$KEEPER_PID2"; do
  if [ -n "${p:-}" ] && [ "$p" != "0" ] && win_alive "$p"; then kill_native "$p"; fi
done
sleep 1
for wp in $(keeper_watch_pids "$KLOG" | tr ',' ' ') $(keeper_watch_pids "$KLOG2" | tr ',' ' '); do
  if [ -n "$wp" ] && win_alive "$wp"; then kill_native "$wp"; fi
done
if [ -n "${PROXY_NPID:-}" ] && win_alive "$PROXY_NPID"; then kill_native "$PROXY_NPID"; fi
kill "$PROXY_PID" 2>/dev/null || true
# 兜底扫本实例 temp 特征残留（命令行含 tmpdir 名精确识别）
if command -v powershell >/dev/null 2>&1; then
  STRAY=$(powershell -NoProfile -Command "Get-CimInstance Win32_Process | Where-Object { \$_.ProcessId -ne \$PID -and \$_.CommandLine -like '*$TMP_MARKER*' } | Select-Object -ExpandProperty ProcessId" 2>/dev/null | tr -d '\r' | tr '\n' ' ')
  if [ -n "$STRAY" ]; then
    echo "WARN: 发现本演练特征残留进程，按 PID 精确清: $STRAY" >&2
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
# 单判定（P2-7③ 同型增量：删净=pass；未删净=fail 一次且不再 pass 同一判据——
# 旧形态先 fail 再无条件 pass 同面输出自相矛盾，与 keeper-e2e/resume 同步修正）
TMP_LEFT=""
for d in "${AIT_ALL_TMPDIRS[@]:-}"; do
  [ -n "$d" ] && [ -d "$d" ] && TMP_LEFT="$TMP_LEFT $d"
done
if [ -z "$TMP_LEFT" ]; then
  pass "temp 目录已删净（含 keeper.json/provider 配置/工作区/库文件/访问日志/状态机实拍件）"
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
