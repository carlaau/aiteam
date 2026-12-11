#!/usr/bin/env bash
# =============================================================================
# keeper-resume-e2e.sh —— b1-T6 续接链实机验收（b1-spec R6/AC9，temp serve 两连回合）。
#
# 链路：temp 新库+随机高端口 serve → seed 项目/栏目 → temp 工作区（最小
# .aiteam/onboarding.md）→ keeper.json（执行端=node zcode.cjs headless，模板含
# --resume {{CLI_SESSION_ID}} 可选段；run 时限 600s、巡检 5s）→ keeper 代挂
# watch → 预热消息（基线吞掉，验证 skipped=baseline 留痕）→ 消息①（写标记文件
# 任务）→ 回合① done+cli_session_id 落表 → 消息②（读回标记任务）→ 回合②
# --resume 续接 → 上下文延续断言（同 cli_session_id+标记内容出现在 stdout 归档
# response）→ 按 PID 精确清场（keeper/serve 全收+temp 目录删净+端口释放核）。
#
# 红线自证：全程仅与 temp server（127.0.0.1 随机高端口，AIT_URL）通信——生产
# 8310 及其库文件零触碰；密钥零回显（provider key 只写 temp 个人配置文件，不进
# 日志/断言输出/本脚本回显；落盘即收紧权限——当前用户只读最小面）。
#
# 执行端前置（缺任一则 SKIP 退出 3——独立退出码防假绿，与 PASS=0/FAIL=1 区分；
# 不算 FAIL——执行端为仓外可选产物）：
#   1) node ≥20 在 PATH；
#   2) zcode.cjs：ZCODE_CLI_PATH 覆盖 > <仓根>/../other/ZCode/apps/zcode-cli/
#      packages/cli/dist/zcode.cjs（仓外 other/ 目录构建产物，research §3.1 形态）；
#   3) 桌面 OAuth key 源 ~/.zcode/v2/config.json 的
#      provider["builtin:bigmodel-coding-plan"].options.apiKey（零回显）——
#      脚本据此在 temp 生成 api-key 形态个人 provider 配置（T6 实测定稿形态：
#      group=standard-personal + access.type=api-key + api.type=anthropic-messages
#      + open.bigmodel.cn/api/anthropic + GLM-5.3 + defaultModelSelection 带
#      reasoningLevel）。
#
# 用法：bash scripts/acceptance/keeper-resume-e2e.sh（仓根或任意目录可跑；内部
# 自定位仓根）。判据 FAIL>0 退出 1；SKIP 退出 3（独立码防假绿）。
# =============================================================================
set -u

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
AIT_REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$AIT_REPO_ROOT"

# ---- 执行端前置探测（缺则 SKIP）---------------------------------------------
SKIP_REASON=""
command -v node >/dev/null 2>&1 || SKIP_REASON="node 不在 PATH"
# zcode.cjs 定位：ZCODE_CLI_PATH 覆盖 > 主仓根旁 other/（worktree 场景经 git
# common-dir 回主仓）> 仓根旁 other/（非 worktree 直开形态）。
GIT_MAIN_ROOT="$(git -C "$AIT_REPO_ROOT" rev-parse --path-format=absolute --git-common-dir 2>/dev/null | sed 's|/\.git$||')"
for cand in \
  "${ZCODE_CLI_PATH:-}" \
  "$GIT_MAIN_ROOT/../other/ZCode/apps/zcode-cli/packages/cli/dist/zcode.cjs" \
  "$AIT_REPO_ROOT/../other/ZCode/apps/zcode-cli/packages/cli/dist/zcode.cjs"; do
  if [ -n "$cand" ] && [ -f "$cand" ]; then ZCODE_CJS="$cand"; break; fi
  ZCODE_CJS=""
done
if [ -z "${ZCODE_CJS:-}" ]; then
  SKIP_REASON="zcode.cjs 不存在（可用 ZCODE_CLI_PATH 覆盖；探测位: 主仓根旁 other/ 与仓根旁 other/）"
fi
if [ -z "$SKIP_REASON" ] && [ ! -f "$HOME/.zcode/v2/config.json" ]; then
  SKIP_REASON="桌面 OAuth key 源不存在: ~/.zcode/v2/config.json"
fi
PY=python
command -v python >/dev/null 2>&1 || PY=python3
command -v "$PY" >/dev/null 2>&1 || { [ -z "$SKIP_REASON" ] && SKIP_REASON="python 不在 PATH"; }
if [ -n "$SKIP_REASON" ]; then
  echo "SKIP: keeper-resume-e2e（$SKIP_REASON）——本机缺执行端前置，不算 FAIL（SKIP 退出码 3）"
  exit 3
fi

source "$SCRIPT_DIR/common.sh"

# ---- 自起 serve（db.path 绝对路径）----------------------------------------------
# 不用 common.sh start_server：其 config 内 db.path 用相对文件名，而 serve 现行
# 语义（W1 部署拍平）相对路径按 exe 目录解析——seed/查询面与 keeper 配置需要
# db 落在脚本指定的 temp 实例目录，故此处显式绝对路径自起（其余起停/就绪/清理
# 语义照搬 common.sh：随机高端口+占用前置探测+ping/启动行双条件就绪+trap 收尾）。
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

# ---- 常量 ---------------------------------------------------------------------
PROJ="e2e-keeper"
COL="01"
EXEC_SESSION="e2e-exec"
EXEC_ROLE="executor_e2e"
CTL_SESSION="ctl"
CTL_ROLE="controller"
MARKER_TEXT="KEEPER-RESUME-E2E-MARKER"
E2E_TOKEN="e2e-local-token" # temp serve 未开 token 校验；keeper 配置面要求必填故显式给

# ---- Windows 进程工具（清场兜底残留清扫用；PowerShell 取回的是原生 pid——
# MSYS kill -9 对原生 pid 形态不可靠，统一 taskkill，对齐 keeper-e2e 形态）------
kill_native() { taskkill //F //PID "$1" >/dev/null 2>&1 || true; }

e2e_start_server || { echo "FAIL: temp serve 启动失败" >&2; exit 1; }
echo "==> 全程仅与 temp server 通信: $AIT_URL（生产 8310 零触碰）"
TMP_MARKER="$(basename "$AIT_TMPDIR")" # 本实例 temp 唯一特征名（清场兜底扫残留精确识别，防误杀他前缀进程）
export AITEAM_TOKEN="$E2E_TOKEN" # ai_send/ai_cli 封装自动追加 --token 显式传参

ait_seed_domain "$DB_ABS" "$PROJ" "$COL" || { echo "FAIL: seed 失败" >&2; exit 1; }

# ---- temp 工作区（最小形态：.aiteam/onboarding.md）-----------------------------
WS="$AIT_TMPDIR/ws"
mkdir -p "$WS/.aiteam"
cat > "$WS/.aiteam/onboarding.md" << 'EOF'
# aiteam 接入（E2E 最小件）
- 本会话由 keeper 无人值守拉起。连接参数已注入环境变量 AITEAM_SERVER /
  AITEAM_TOKEN，aiteam 可执行文件用 AITEAM_BIN 定位。
- 消费纪律：按命中消息正文执行任务；完成后直接结束回合（E2E 不要求回执）。
  无人值守回合内禁挂任何常驻后台任务——回合内工作必须可退出。
EOF

# ---- temp 个人 provider 配置（api-key 形态；密钥零回显）-------------------------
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

# ---- keeper.json ---------------------------------------------------------------
# 路径形态：cygpath -m（盘符:正斜杠混合形）——JSON 零转义、Go filepath.IsAbs
# 认可、Windows API/子进程环境全兼容；非 msys 宿主（Linux）cygpath 缺席则原样。
DB_WIN=$(cygpath -m "$DB_ABS" 2>/dev/null || echo "$DB_ABS")
WS_WIN=$(cygpath -m "$WS" 2>/dev/null || echo "$WS")
ZCODE_CJS_SLASH=$(cygpath -m "$ZCODE_CJS" 2>/dev/null || echo "$ZCODE_CJS")
PROVIDER_WIN=$(cygpath -m "$PROVIDER_JSON" 2>/dev/null || echo "$PROVIDER_JSON")
cat > "$AIT_TMPDIR/keeper.json" << EOF
{
  "targets": [{
    "project": "$PROJ", "column": "$COL",
    "session": "$EXEC_SESSION", "role": "$EXEC_ROLE",
    "cwd": "$WS_WIN"
  }],
  "db_path": "$DB_WIN",
  "server": "$AIT_URL",
  "token": "$E2E_TOKEN",
  "command_template": "node $ZCODE_CJS_SLASH -p {{MESSAGE}} --attach {{PROMPT_FILE}} --cwd {{CWD}} --mode yolo --disallowed-tools AskUserQuestion,EnterPlanMode,ExitPlanMode --no-color --output-format json --resume {{CLI_SESSION_ID}}",
  "interval_seconds": 5,
  "run_timeout_seconds": 600,
  "provider_config_path": "$PROVIDER_WIN"
}
EOF
echo "==> keeper.json 已生成（command_template 含 --resume {{CLI_SESSION_ID}} 可选段）"

# ---- 起 keeper ------------------------------------------------------------------
"$AIT_BIN" keeper --config "$AIT_TMPDIR/keeper.json" > "$AIT_TMPDIR/keeper.log" 2>&1 &
KEEPER_PID=$!
AIT_ALL_PIDS+=("$KEEPER_PID")
sleep 2
if ! kill -0 "$KEEPER_PID" 2>/dev/null; then
  echo "FAIL: keeper 起跑即退，keeper.log:" >&2
  sed 's/^/    /' "$AIT_TMPDIR/keeper.log" >&2
  exit 1
fi
echo "OK: keeper 起跑 (pid=$KEEPER_PID)"

# ---- 登记表查询工具（只读；Windows python 需 Windows 路径形）----------------------
db_query() { # db_query <db路径> <SQL> —— 单值/行集文本输出
  local dbwin
  dbwin=$(cygpath -w "$1" 2>/dev/null || echo "$1")
  shift
  "$PY" -I - "$dbwin" "$@" << 'EOF'
import sqlite3, sys
db, sql = sys.argv[1], sys.argv[2]
con = sqlite3.connect(db, timeout=10)
try:
    for row in con.execute(sql):
        print("\t".join("" if v is None else str(v) for v in row))
finally:
    con.close()
EOF
}
# wait_run_state <状态> <超时秒> —— 等登记表出现目标状态行，输出该行 id
wait_run_state() {
  local want="$1" timeout="$2"
  local db="$DB_ABS"
  local deadline=$((SECONDS + timeout))
  while [ "$SECONDS" -lt "$deadline" ]; do
    local id
    id=$(db_query "$db" "SELECT id FROM keeper_runs WHERE state='$want' ORDER BY id DESC LIMIT 1" 2>/dev/null)
    [ -n "$id" ] && { echo "$id"; return 0; }
    sleep 2
  done
  return 1
}

# ---- 预热消息：基线吞掉（首命中时取基线=当时全局最大 seq→本批 skipped=baseline）----
ai_send "$AIT_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" --body "keeper 接管预热消息（预期被基线跳过，无需处理）。" \
  > /dev/null
echo "==> 预热消息已发，等待 skipped(baseline) 留痕…"
if WARM_ID=$(wait_run_state "skipped" 120); then
  reason=$(db_query "$DB_ABS" "SELECT skipped_reason FROM keeper_runs WHERE id=$WARM_ID")
  if [ "$reason" = "baseline" ]; then
    pass "预热消息登记 skipped(baseline)（基线机制留痕，run_id=$WARM_ID）"
  else
    fail "预热行 skipped_reason=$reason 期望 baseline"
  fi
else
  fail "预热消息 120s 内未出现 skipped 留痕（watch 命中链或基线链异常）"
fi

# ---- 回合①：写标记文件 ------------------------------------------------------------
ai_send "$AIT_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" \
  --body "E2E 任务一：在当前工作区创建文件 marker.txt，内容恰为一行：$MARKER_TEXT。完成后立即结束回合（无需回执）。" \
  > /dev/null
echo "==> 消息①已发（写标记任务），等待回合① done（时限 300s）…"
R1_ID=$(wait_run_state "done" 300) || { fail "回合① 300s 内未 done"; db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"; summary; }
SID1=$(db_query "$DB_ABS" "SELECT cli_session_id FROM keeper_runs WHERE id=$R1_ID")
if [ -n "$SID1" ]; then
  pass "回合① done 且 cli_session_id 落表（run_id=$R1_ID id 形态 ${SID1:0:12}…）"
else
  fail "回合① done 行 cli_session_id 为空（run_id=$R1_ID）"
fi
case "$SID1" in sess_*) pass "cli_session_id 形态为执行端 sess_ 前缀" ;; *) fail "cli_session_id 非 sess_ 形态: $SID1" ;; esac
if [ "$(cat "$WS/marker.txt" 2>/dev/null)" = "$MARKER_TEXT" ]; then
  pass "回合① 产物断言：marker.txt 内容精确匹配"
else
  fail "回合① 产物断言：marker.txt 缺失或内容不符（got: $(cat "$WS/marker.txt" 2>/dev/null | head -c 60)）"
fi

# ---- 回合②：--resume 续接读回（AC9 核心）-------------------------------------------
ai_send "$AIT_URL" "$PROJ" "$COL" "$CTL_SESSION" "$CTL_ROLE" \
  --to-role "$EXEC_ROLE" \
  --body "E2E 任务二：读取当前工作区 marker.txt 的全部内容，并把读到的内容原样写进你的最终回复（不要任何多余文字）。完成后立即结束回合（无需回执）。" \
  > /dev/null
echo "==> 消息②已发（读回任务），等待回合② done（时限 300s）…"
R2_ID=$(wait_run_state "done" 300) || { fail "回合② 300s 内未 done"; db_query "$DB_ABS" "SELECT id,state,fail_reason,skipped_reason FROM keeper_runs ORDER BY id"; summary; }
SID2=$(db_query "$DB_ABS" "SELECT cli_session_id FROM keeper_runs WHERE id=$R2_ID")
RESP2=$(db_query "$DB_ABS" "SELECT stdout FROM keeper_runs WHERE id=$R2_ID")
if [ "$SID2" = "$SID1" ]; then
  pass "回合② 续接断言：cli_session_id 与回合①一致（${SID1:0:12}…——模板 --resume 段生效）"
else
  fail "回合② cli_session_id=${SID2:0:20}… 与回合① ${SID1:0:20}… 不一致（未续接同会话）"
fi
case "$RESP2" in *"$MARKER_TEXT"*) pass "上下文延续断言：回合② stdout 归档 response 含标记内容" ;; *) fail "回合② stdout 归档不含标记内容（续接上下文断裂）" ;; esac

# ---- 登记表终态行全字段取证（stdout/stderr 摘要截断输出，密钥不涉及）----------------
echo "==> 登记表终态行（id/状态/分类/cli_session_id/pid/truncated）："
db_query "$DB_ABS" \
  "SELECT id, state, COALESCE(skipped_reason,''), COALESCE(fail_reason,''), COALESCE(cli_session_id,''), pid, truncated FROM keeper_runs ORDER BY id"
echo "==> 回合② stdout 归档摘要（前 240 字符）："
db_query "$DB_ABS" "SELECT SUBSTR(COALESCE(stdout,''),1,240) FROM keeper_runs WHERE id=$R2_ID"
echo "==> keeper 日志尾部（脱敏层已保证 token 掩码）："
tail -n 8 "$AIT_TMPDIR/keeper.log" | sed 's/^/    /'

# ---- 清场（按 PID 精确）+ 端口释放核 ------------------------------------------------
echo "==> 清场：keeper(pid=$KEEPER_PID) → serve → 目录 → 端口"
kill "$KEEPER_PID" 2>/dev/null || true
ait_wait_gone "$KEEPER_PID" 10 || { kill -9 "$KEEPER_PID" 2>/dev/null || true; ait_wait_gone "$KEEPER_PID" 5 || echo "WARN: keeper 强杀后仍未见消失" >&2; }
# keeper 死亡→Job Object 整树灭（watch/回合子进程）；兜底扫本 e2e 特征残留（按
# 命令行含本实例唯一 $TMP_MARKER 精确识别——对齐 keeper-e2e 形态，弃 *aiteam-acc*
# 宽匹配防误杀其他验收脚本/构建缓存同前缀临时面；只杀本脚本拉起的）
if command -v powershell >/dev/null 2>&1; then
  STRAY=$(powershell -NoProfile -Command "Get-CimInstance Win32_Process | Where-Object { \$_.ProcessId -ne \$PID -and \$_.CommandLine -like '*$TMP_MARKER*' } | Select-Object -ExpandProperty ProcessId" 2>/dev/null | tr -d '\r' | tr '\n' ' ')
  if [ -n "$STRAY" ]; then
    echo "WARN: 发现本 e2e 特征残留进程，按 PID 精确清: $STRAY" >&2
    for p in $STRAY; do kill_native "$p"; done
  fi
fi
PORT="${AIT_URL##*:}"
stop_server
if ait_port_taken "$PORT"; then
  fail "端口 $PORT 清场后仍被占用（释放核失败）"
else
  pass "端口 $PORT 已释放"
fi
# 单判定（P2-7③）：删净=pass；未删净=fail 一次且不再 pass 同一判据（旧形态先
# fail 再无条件 pass 同面——输出自相矛盾）
TMP_LEFT=""
for d in "${AIT_ALL_TMPDIRS[@]:-}"; do
  [ -n "$d" ] && [ -d "$d" ] && TMP_LEFT="$TMP_LEFT $d"
done
if [ -z "$TMP_LEFT" ]; then
  pass "temp 目录已删净（含 keeper.json/provider 配置/工作区/库文件）"
else
  fail "temp 目录未删净:$TMP_LEFT"
fi

summary
