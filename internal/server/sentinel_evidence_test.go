package server

// sentinel_evidence_test.go —— v0.6-M63 W-A T2/T3 server 层证据分级测试：
// 三重核对分类矩阵（verified/degraded/residual）+ status 装配 augment + 信箱行
// 合并最强证据 + #27 透传 + hostname 注入 seam（候裁 g）。
//
// 锚：pid 复用防误判（同机+活+创建时刻晚于 started_at → degraded，不误 verified
// ——「误 verified=把会自愈的错变成不自愈的错」）；跨机/pid 缺失/核验异常 → residual
// （仅 ping 证据，现行为等价——红线 5 跨机兼容）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aiteam/internal/store"
)

// nowUTC 测试实时时刻(哨兵注册 last_ping_at——status 端点按 types.NowUTC 判活,
// 固定夹具时刻会被 15s 失活阈值判 dead,证据分级测试须贴真实钟)。
func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// evidenceFixture evidence 装配测试夹具（newSentinelTestServer 复用+projID 便捷面）。
type evidenceFixture struct {
	h  http.Handler
	st *store.Store
}

func (fx *evidenceFixture) projID() int64 {
	p, err := fx.st.GetProjectByCode("proj-a")
	if err != nil {
		panic(err)
	}
	return p.ID
}

// newStatusTestServer evidence 装配测试服务（newSentinelTestServer 同源封装）。
func newStatusTestServer(t *testing.T) *evidenceFixture {
	t.Helper()
	h, st := newSentinelTestServer(t)
	return &evidenceFixture{h: h, st: st}
}

// withTestHostname hostname seam 测试替换（候裁 g：包级函数变量注入，禁临场加 flag）。
func withTestHostname(t *testing.T, host string) {
	t.Helper()
	old := osHostname
	osHostname = func() (string, error) { return host, nil }
	t.Cleanup(func() { osHostname = old })
}

// withTestProbe 查岗桩注入：pid→(创建时刻, 存活)。
func withTestProbe(t *testing.T, probe func(pid int) (time.Time, bool)) {
	t.Helper()
	old := probeProcInfo
	probeProcInfo = probe
	t.Cleanup(func() { probeProcInfo = old })
}

// TestClassifySentinelEvidence 三重核对分类矩阵（单源分类器逐格）。
func TestClassifySentinelEvidence(t *testing.T) {
	started := "2027-01-01T00:00:00Z"
	const serveHost = "THIS-HOST"
	startedT := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	withTestHostname(t, "THIS-HOST")
	// 桩：pid 100=活且创建早于 started_at（真身相符）；pid 200=活但创建晚于 started_at
	//（pid 复用形态）；pid 300=已死；pid 400=活但创建时刻不可读（核验异常）。
	withTestProbe(t, func(pid int) (time.Time, bool) {
		switch pid {
		case 100:
			return startedT.Add(-time.Minute), true
		case 200:
			return startedT.Add(time.Minute), true
		case 300:
			return time.Time{}, false
		case 400:
			return time.Time{}, true
		}
		return time.Time{}, false
	})

	cases := []struct {
		name      string
		pid       int64
		hostname  string
		startedAt string
		want      string
	}{
		{"三重全过=verified", 100, "this-host", started, "verified"},
		{"同机大小写不敏感=verified(EqualFold 防御)", 100, "This-Host", started, "verified"},
		{"同机真身已死=degraded", 300, "this-host", started, "degraded"},
		{"同机 pid 复用(创建晚于 started_at)=degraded", 200, "this-host", started, "degraded"},
		{"跨机=residual", 100, "other-host", started, "residual"},
		{"pid 缺失(存量行)=residual", 0, "this-host", started, "residual"},
		{"hostname 缺失=residual", 100, "", started, "residual"},
		{"创建时刻不可读(活)=residual", 400, "this-host", started, "residual"},
		{"started_at 不可解析=核验异常 residual", 100, "this-host", "not-a-time", "residual"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifySentinelEvidence(tc.pid, tc.hostname, tc.startedAt, serveHost)
			if got != tc.want {
				t.Errorf("classify(%d, %q, %q) = %q，期望 %q", tc.pid, tc.hostname, tc.startedAt, got, tc.want)
			}
		})
	}
}

// TestClassifySentinelEvidenceSameSecondRace v0.6.0 生产校准异常复现（总控哨兵
// 实证：pid 活+hostname 同机+ping 新鲜恒 degraded）——同秒竞态形态：NowUTC
// 秒级截断（timeLayoutISO8601Z）vs createdAt 纳秒精度（Windows Filetime），keeper
// spawn 的 watch 起跑到注册亚秒窗内，started_at=T0（截断）而 createdAt=T0.8——
// createdAt.After(started) 把亚秒序倒挂误判成 pid 复用形态（degraded）。
func TestClassifySentinelEvidenceSameSecondRace(t *testing.T) {
	withTestHostname(t, "SELF-HOST")
	// 桩：进程活，创建时刻=T0.8（纳秒精度——真实 Filetime 形态）。
	withTestProbe(t, func(pid int) (time.Time, bool) {
		return time.Date(2027, 1, 2, 12, 0, 0, 800_000_000, time.UTC), true
	})
	const startedAt = "2027-01-02T12:00:00Z" // NowUTC 秒级截断形态（同秒）
	got := classifySentinelEvidence(100, "SELF-HOST", startedAt, "SELF-HOST")
	if got != "verified" {
		t.Fatalf("同秒竞态形态 evidence = %q，期望 verified（亚秒倒挂≠pid 复用——生产校准异常复现）", got)
	}
}

// TestClassifySentinelEvidenceSecondGranularity 秒粒度对齐边界三态：
// ①跨秒正常窗（创建 00.9、注册截断 01）=verified（创建先于注册——Truncate 不误伤）；
// ②复用形态（创建晚于 started_at 达分钟级）=degraded 保持（对齐不回退拦截）；
// ③恰同秒整点（createdAt=started 同秒 0 纳秒）=verified。
func TestClassifySentinelEvidenceSecondGranularity(t *testing.T) {
	withTestHostname(t, "SELF-HOST")
	withTestProbe(t, func(pid int) (time.Time, bool) {
		switch pid {
		case 100: // 跨秒正常窗：创建 12:00:00.9，注册截断 12:00:01
			return time.Date(2027, 1, 2, 12, 0, 0, 900_000_000, time.UTC), true
		case 200: // pid 复用：创建 12:05（晚 5 分钟——跨秒以上量级）
			return time.Date(2027, 1, 2, 12, 5, 0, 0, time.UTC), true
		case 300: // 恰同秒整点：创建=started 同刻
			return time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC), true
		}
		return time.Time{}, false
	})
	cases := []struct {
		name    string
		pid     int64
		started string
		want    string
	}{
		{"跨秒正常窗=verified", 100, "2027-01-02T12:00:01Z", "verified"},
		{"复用跨秒以上=degraded 保持", 200, "2027-01-02T12:00:00Z", "degraded"},
		{"恰同秒整点=verified", 300, "2027-01-02T12:00:00Z", "verified"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifySentinelEvidence(tc.pid, "SELF-HOST", tc.started, "SELF-HOST"); got != tc.want {
				t.Errorf("classify(%d, started=%s) = %q，期望 %q", tc.pid, tc.started, got, tc.want)
			}
		})
	}
}

// TestEvidenceRankStrongest 合并最强证据排序（verified>degraded>residual）。
func TestEvidenceRankStrongest(t *testing.T) {
	if evidenceRank("verified") <= evidenceRank("degraded") || evidenceRank("degraded") <= evidenceRank("residual") {
		t.Fatalf("证据强度序破坏：verified=%d degraded=%d residual=%d",
			evidenceRank("verified"), evidenceRank("degraded"), evidenceRank("residual"))
	}
	if evidenceRank("unknown") != 0 {
		t.Errorf("未知证据串应落最低档 0（保守），实际 %d", evidenceRank("unknown"))
	}
}

// fixtureEvidenceDomain status evidence 装配测试夹具：项目/栏目/会话+带身份哨兵行
// （hostname=测试 serve 桩主机名、pid 走真桩）。复用 fixtureSentinelDomain 直插形态
// （proj-a / 05 / watch-a executor）。
func fixtureEvidenceDomain(t *testing.T, st *store.Store) (columnID int64) {
	t.Helper()
	projectID, columnID, _ := fixtureSentinelDomain(t, st)
	// 直信箱一条 direct（信箱累加器装配自 direct/bus/位点三路——无统计行则
	// mailboxes 无该信箱条目，detail 合并无从挂靠）。
	if _, err := st.DB.Exec(`INSERT INTO messages
		(project_id, column_id, kind, target_role, level, body, sender_label, created_at)
		VALUES (?, ?, 'direct', 'executor', 'important', '唤醒', '总控@05', ?)`,
		projectID, columnID, sentinelT0); err != nil {
		t.Fatalf("直插信箱消息失败: %v", err)
	}
	return columnID
}

// evLoc 夹具坐标定位（LookupSessionID/LookupColumnID 双探针合一）。
func evLoc(t *testing.T, st *store.Store) (sessionID, columnID int64) {
	t.Helper()
	loc, err := st.LookupSessionID("proj-a", "05", "watch-a")
	if err != nil {
		t.Fatalf("定位会话失败: %v", err)
	}
	colID, err := st.LookupColumnID("proj-a", "05")
	if err != nil {
		t.Fatalf("定位栏目失败: %v", err)
	}
	return loc.SessionID, colID
}

// TestStatusEvidenceAugment 端到端装配面：注册哨兵带 pid+hostname（本机）→ status
// 面五键在位且 evidence=verified（真身活）；信箱行 sentinel_detail 合并在位且三态
// sentinel 字符串键零变化。
func TestStatusEvidenceAugment(t *testing.T) {
	fx := newStatusTestServer(t)
	withTestHostname(t, "SELF-HOST")
	selfPID := int64(100)
	withTestProbe(t, func(pid int) (time.Time, bool) {
		if int64(pid) == selfPID {
			return time.Now().Add(-time.Hour), true // 活且创建远早于 started_at
		}
		return time.Time{}, false
	})

	// 域+哨兵行（直插 store——注册端点链在 handler_sentinels_test 已覆盖）。
	fixtureEvidenceDomain(t, fx.st)
	sessionID, colID := evLoc(t, fx.st)
	sid, err := fx.st.RegisterSentinel(sessionID, colID, "executor", nowUTC(), selfPID, "SELF-HOST")
	if err != nil {
		t.Fatal(err)
	}
	_ = sid

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/status?mode=column&project=proj-a&column=05", nil)
	fx.h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()

	// sessions[].sentinels[] additive 五键在位（JSON alive 键保留锚）。
	for _, key := range []string{`"pid":100`, `"hostname":"SELF-HOST"`, `"last_ping_at"`, `"age_sec"`, `"evidence":"verified"`, `"alive":true`} {
		if !strings.Contains(body, key) {
			t.Errorf("status 响应缺键 %s\nbody: %s", key, body)
		}
	}
	// 信箱行 sentinel 三态字符串键零变化 + sentinel_detail 合并（本行=verified 代表）。
	if !strings.Contains(body, `"sentinel":"alive"`) {
		t.Errorf("信箱行 sentinel 三态键缺 \"alive\"\nbody: %s", body)
	}
	if !strings.Contains(body, `"sentinel_detail"`) {
		t.Errorf("信箱行缺 sentinel_detail 合并键\nbody: %s", body)
	}
	var env struct {
		Data struct {
			Projects []struct {
				Columns []struct {
					Mailboxes []struct {
						Role     string `json:"role"`
						Sentinel string `json:"sentinel"`
						Detail   *struct {
							Pid        int64  `json:"pid"`
							Hostname   string `json:"hostname"`
							LastPingAt string `json:"last_ping_at"`
							AgeSec     int64  `json:"age_sec"`
							Evidence   string `json:"evidence"`
						} `json:"sentinel_detail"`
					} `json:"mailboxes"`
				} `json:"columns"`
			} `json:"projects"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	var detail *struct {
		Pid        int64  `json:"pid"`
		Hostname   string `json:"hostname"`
		LastPingAt string `json:"last_ping_at"`
		AgeSec     int64  `json:"age_sec"`
		Evidence   string `json:"evidence"`
	}
	for _, p := range env.Data.Projects {
		for _, c := range p.Columns {
			for _, m := range c.Mailboxes {
				if m.Role == "executor" {
					detail = m.Detail
				}
			}
		}
	}
	if detail == nil {
		t.Fatal("executor 信箱行 sentinel_detail = nil，期望合并视图")
	}
	if detail.Evidence != "verified" || detail.Pid != selfPID || detail.Hostname != "SELF-HOST" {
		t.Errorf("detail = %+v，期望 verified 代表行", detail)
	}
}

// TestStatusEvidenceMergeStrongest 信箱行多哨兵合并=最强证据优先（residual 旧行+
// verified 新行并存→detail 取 verified 代表行；同强度取 id 最小稳定锚）。
func TestStatusEvidenceMergeStrongest(t *testing.T) {
	fx := newStatusTestServer(t)
	withTestHostname(t, "SELF-HOST")
	withTestProbe(t, func(pid int) (time.Time, bool) {
		if pid == 200 {
			return time.Now().Add(-time.Hour), true // verified 行
		}
		return time.Time{}, false
	})
	fixtureEvidenceDomain(t, fx.st)
	sessionID, colID := evLoc(t, fx.st)
	// 行 1：本机+死 pid（degraded，id 小在前）。
	if _, err := fx.st.RegisterSentinel(sessionID, colID, "executor", nowUTC(), 100, "SELF-HOST"); err != nil {
		t.Fatal(err)
	}
	// 行 2：同坐标第二会话的 verified 行（最强证据代表）。
	sess2, err := fx.st.UpsertSession(fx.projID(), colID, "watch-b", "executor")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.RegisterSentinel(sess2.Session.ID, colID, "executor", nowUTC(), 200, "SELF-HOST"); err != nil {
		t.Fatal(err)
	}

	rr := httptest.NewRecorder()
	fx.h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/status?mode=column&project=proj-a&column=05", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), `"evidence":"verified"`) {
		t.Errorf("合并后信箱 detail 应取最强 verified（代表行 pid=200）\n%s", rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), `"sentinel_detail":{"pid":100`) {
		t.Errorf("信箱 detail 不应取弱证据行 pid=100（最强证据优先）")
	}
}

// TestSessionListEvidenceAugment #27 端点 additive 透传（sessions[].sentinels[] 五键）。
func TestSessionListEvidenceAugment(t *testing.T) {
	fx := newStatusTestServer(t)
	withTestHostname(t, "SELF-HOST")
	withTestProbe(t, func(pid int) (time.Time, bool) { return time.Time{}, false }) // pid 死
	fixtureEvidenceDomain(t, fx.st)
	loc, err := fx.st.LookupSessionID("proj-a", "05", "watch-a")
	if err != nil {
		t.Fatal(err)
	}
	colID, err := fx.st.LookupColumnID("proj-a", "05")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.RegisterSentinel(loc.SessionID, colID, "executor", nowUTC(), 77, "SELF-HOST"); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	fx.h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("sessions = %d", rr.Code)
	}
	body := rr.Body.String()
	for _, key := range []string{`"pid":77`, `"hostname":"SELF-HOST"`, `"evidence":"degraded"`} {
		if !strings.Contains(body, key) {
			t.Errorf("#27 响应缺键 %s（同机+pid 死=degraded）\n%s", key, body)
		}
	}
}

// TestStatusEvidenceCrossHostResidual 跨机回落 residual 端到端（红线 5 跨机兼容形态
// 显式声明锚）。
func TestStatusEvidenceCrossHostResidual(t *testing.T) {
	fx := newStatusTestServer(t)
	withTestHostname(t, "SELF-HOST")
	withTestProbe(t, func(pid int) (time.Time, bool) { return time.Now().Add(-time.Hour), true })
	fixtureEvidenceDomain(t, fx.st)
	loc, err := fx.st.LookupSessionID("proj-a", "05", "watch-a")
	if err != nil {
		t.Fatal(err)
	}
	colID, err := fx.st.LookupColumnID("proj-a", "05")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.RegisterSentinel(loc.SessionID, colID, "executor", nowUTC(), 100, "REMOTE-HOST"); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	fx.h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/status?mode=column&project=proj-a&column=05", nil))
	if !strings.Contains(rr.Body.String(), `"evidence":"residual"`) {
		t.Errorf("跨机行应 residual（hostname 不等）\n%s", rr.Body.String())
	}
}
