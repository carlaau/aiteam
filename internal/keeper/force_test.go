package keeper

// force_test.go —— v0.6-M63 W-A T4 keeper 查岗判死 --force 接管重建测试（P0-1 路 B）：
// E2E 主幕=残值窗内 tick 到点重建成功（桩面：alive=true+evidence=degraded 残值形态
// →tick→spawn 报告 hasForce=true+判死重建通报落 controller 格）；三态分流
// （verified 零动作/residual 现行为）+exit5 观测+serve 不可达 ERROR 升级与恢复补报。
//
// 语义锚（任务书 W-A T4+P0-1 裁定笔）：「永不顶替」收窄为「不顶替查岗为活的哨兵」；
// force 仅限查岗判死分支且同 tick 至多一发（tickTarget 每坐标每 tick 恰一次
// spawnWatch+inFlight 单飞闸+仅 degraded 分支三重闸）；residual=跨机/pid 缺失/
// 存量行——退回 ping 残值现行为（跨机形态行为等价现状红线）。

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// buildEnvNoRun newTestEnv 同款装配但不自动起环（noRun——残值形态置位先于首 tick
// 的时序面；桩面=e.stub，测试经 env 操控防双桩实例漂移）。
func buildEnvNoRun(t *testing.T, mode string) *testEnv {
	return newTestEnv(t, testEnvOpts{mode: mode, noRun: true})
}

// tickAndWaitSpawned 手动 tick 并等待 spawn 计数达标（观测面经桩服务端同步化）。
func (e *testEnv) tickAndWaitSpawned(t *testing.T, want int) {
	t.Helper()
	e.tick()
	waitFor(t, fmt.Sprintf("spawn 计数≥%d", want), func() bool {
		return len(e.spawnReports()) >= want
	})
}

// tickAndWaitIdle 手动 tick 并等待该轮 status 查询落地（零 spawn 断言的同步点）。
func (e *testEnv) tickAndWaitIdle(t *testing.T, wantStatus int) {
	t.Helper()
	before := e.stub.statusQueries()
	e.tick()
	waitFor(t, fmt.Sprintf("status 查询数≥%d", before+wantStatus), func() bool {
		return e.stub.statusQueries() >= before+wantStatus
	})
}

// findSpawnReport 找桩 spawn 报告（观测面 helper）。
func findSpawnReport(reports []stubSpawnReport, hasForce bool) bool {
	for _, r := range reports {
		if r.HasForce == hasForce {
			return true
		}
	}
	return false
}

// TestKeeperForceRebuildPreSeeded P0 主幕（残值形态先于首 tick 置位版）：
// setEvidence 先于起环（newTestEnv 起环即首 tick——evidence 操控经 preAlive 同款
// 时序面：noRun 装配手工 Run 保证置位先于首巡检）。
func TestKeeperForceRebuildPreSeeded(t *testing.T) {
	e := buildEnvNoRun(t, "resident")
	// 残值形态先于首 tick：alive=true（ping 新鲜）+evidence=degraded（同机 pid 死）。
	e.stub.setEvidence("proj1", "col1", "s1", "executor_x", "degraded", 99999, "SELF-HOST")

	// 临时诊断块已撤（双桩实例漂移已修）。

	go func() { _ = e.loop.Run(e.ctx) }()
	e.tickAndWaitSpawned(t, 1)

	reports := e.spawnReports()
	if len(reports) == 0 {
		t.Fatal("degraded 残值形态下零 spawn——查岗判死分支未触发（P0 主幕破坏）")
	}
	last := reports[len(reports)-1]
	if !last.HasForce {
		t.Logf("keeper 日志=%s", e.logBuf.String())
		t.Fatalf("spawn 报告 has_force=false——查岗判死须 spawn --force（R3.6 契约收窄面）\nargs=%v", last.Args)
	}

	// 判死重建通报：important→controller 格；发信身份=被重建坐标（FromRole=executor_x）。
	var found bool
	for _, n := range e.stub.notifies() {
		if n.Level == "important" && n.ToRole == "controller" && n.FromRole == "executor_x" {
			found = true
			if !strings.Contains(n.Body, "查岗判死") || !strings.Contains(n.Body, "--force") {
				t.Errorf("通报体缺判死语义句: %s", n.Body)
			}
			if !n.IsKeeper {
				t.Errorf("通报 UA 横切缺 keeper 前缀（进程内 POST 面）")
			}
		}
	}
	if !found {
		t.Fatalf("判死重建 important 通报未落 controller 格：notifies=%+v", e.stub.notifies())
	}

	// 通报时间窗去重：同坐标第二次判死（inFlight 驻留闸下不重复 spawn——直接单测
	// notifier 时间窗语义，见 TestNotifierWindowDedup）。
}

// TestKeeperNoTakeoverOnVerified 查岗为活（verified）→零动作不顶替。
func TestKeeperNoTakeoverOnVerified(t *testing.T) {
	e := buildEnvNoRun(t, "resident")
	e.stub.setEvidence("proj1", "col1", "s1", "executor_x", "verified", 12345, "SELF-HOST")
	go func() { _ = e.loop.Run(e.ctx) }()
	e.tickAndWaitIdle(t, 1)
	if n := e.spawnReports(); len(n) != 0 {
		t.Fatalf("verified 行被 spawn（顶替查岗为活的哨兵=语义回归）: %+v", n)
	}
}

// TestKeeperResidualKeepsLegacyPingBehavior 查岗证据不可用（residual）→ping 残值
// 现行为：alive=true（残值窗内）→不 spawn（现行为）；alive=false→spawn 无 --force
// （跨机形态行为等价现状红线）。
func TestKeeperResidualKeepsLegacyPingBehavior(t *testing.T) {
	e := buildEnvNoRun(t, "resident")
	e.stub.setEvidence("proj1", "col1", "s1", "executor_x", "residual", 12345, "REMOTE-HOST")
	go func() { _ = e.loop.Run(e.ctx) }()
	e.tickAndWaitIdle(t, 1)
	if n := e.spawnReports(); len(n) != 0 {
		t.Fatalf("residual+ping 活行被 spawn（跨机残值应等价现状不顶替）: %+v", n)
	}

	// 残值过窗（alive 翻假）→普通 spawn（无 force——跨机无从核真身）。
	e.stub.setAlive("proj1", "col1", "s1", "executor_x", false)
	e.tickAndWaitSpawned(t, 1)
	reports := e.spawnReports()
	if len(reports) == 0 {
		t.Fatal("residual+dead 未 spawn——ping 语义现行为破坏")
	}
	if reports[len(reports)-1].HasForce {
		t.Fatalf("residual+dead spawn 带 --force（越权——force 仅限查岗判死分支）")
	}
}

// TestKeeperExit5ObservedNotRemounted exit 5 退让观测分支（M-53 零变化红线）：
// 退让退出被观测记日志（防退让静默），零即时重挂零反击——下轮 tick 前无第二次 spawn。
func TestKeeperExit5ObservedNotRemounted(t *testing.T) {
	e := buildEnvNoRun(t, "exit5")
	go func() { _ = e.loop.Run(e.ctx) }()
	e.tickAndWaitSpawned(t, 1)
	// 桩 exit5 即退（无活行）——收割观测分支：日志含退让观测句。
	waitFor(t, "exit5 观测日志", func() bool {
		return strings.Contains(e.logBuf.String(), "退让退出")
	})
	if strings.Contains(e.logBuf.String(), "--force 顶替") {
		t.Errorf("exit5 被误判为顶替退让（M-53 语义混淆）")
	}
	// 零即时补挂：收割后不立即 spawn（任何非新事件结束等下轮 tick）——
	// 等待 300ms 观测窗确认无第二次 spawn。
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if len(e.spawnReports()) > 1 {
			t.Fatalf("exit5 后即时重挂（退让→秒退→再通知死循环回归）")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// 下轮 tick 正常再挂（tick 间隔即天然退避）。
	e.tickAndWaitSpawned(t, 2)
}

// TestServeUnreachableEscalateAndRestore serve 不可达记账（缺口②收编）：连续
// 3 tick 不可达升级 ERROR（每轮 Warn 降噪为一发）→恢复 tick 补发一次性 important
// 通报（keeper 级单通报代表身份=首个管辖坐标）。
func TestServeUnreachableEscalateAndRestore(t *testing.T) {
	e := buildEnvNoRun(t, "resident")
	// 不可达形态：cfg.Server 换指向已关闭 listener 的死端口（请求地址源=cfg.Server
	// ——httpc 只换 client 不换地址；死 listener 端口=连接即拒，无黑洞超时面）。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadURL := "http://" + ln.Addr().String()
	_ = ln.Close()

	go func() { _ = e.loop.Run(e.ctx) }()
	// 首 tick 在起环时即发——等它消费完（同步点：spawn resident 桩驻留=首 tick 完成）。
	waitFor(t, "首 tick 完成（resident 桩注册）", func() bool {
		return e.stub.regCount(e.coordKey) > 0
	})
	e.cfg.Server = deadURL
	for i := 0; i < 3; i++ {
		e.tick()
	}
	waitFor(t, "ERROR 升级日志", func() bool {
		return strings.Contains(e.logBuf.String(), "serve 连续多 tick 不可达")
	})
	waitFor(t, "ERROR 升级日志", func() bool {
		return strings.Contains(e.logBuf.String(), "serve 连续多 tick 不可达")
	})
	t.Logf("不可达期日志=%s", e.logBuf.String())
	if c := e.logBuf.count("serve 连续多 tick 不可达"); c != 1 {
		t.Errorf("ERROR 升级应一发降噪，实际 %d 次", c)
	}
	if n := len(e.stub.notifies()); n != 0 {
		t.Fatalf("不可达期误发通报: %+v", e.stub.notifies())
	}

	// 恢复 tick：cfg.Server 切回桩——恢复通报（important→controller，代表身份=首坐标）。
	e.cfg.Server = e.stub.srv.URL
	e.tick()
	waitFor(t, "恢复通报", func() bool { return len(e.stub.notifies()) == 1 })
	n := e.stub.notifies()[0]
	if n.Level != "important" || n.ToRole != "controller" || n.FromRole != "executor_x" {
		t.Errorf("恢复通报形态不符: %+v", n)
	}
	if !strings.Contains(n.Body, "已恢复可达") {
		t.Errorf("恢复通报体缺恢复语义句: %s", n.Body)
	}
}

// TestNotifierWindowDedup 通报时间窗去重单测（候裁 f 通报键=坐标+时间窗计数）：
// 窗内首报后同坐标重复请求只计数不发送；窗满再报升级「第 N 次通报」。
func TestNotifierWindowDedup(t *testing.T) {
	stub := newStubServer(t)
	cfg := &KeeperConfig{Server: stub.srv.URL, Token: "t"}
	n := newNotifier(cfg, stub.srv.Client(), nil)
	tgt := KeeperTarget{Project: "p", Column: "c", Session: "s", Role: "executor_x"}

	if rep := n.notify(context.Background(), tgt, "第一报"); rep == "" {
		t.Fatal("首报应发送（返回空=未落）")
	}
	if rep := n.notify(context.Background(), tgt, "窗内第二报"); rep != "" {
		t.Fatalf("窗内重复请求应去重（返回空），实际 %q", rep)
	}
	if got := len(stub.notifies()); got != 1 {
		t.Fatalf("通报落格数 = %d，期望窗内仅首报 1 条", got)
	}
	// 窗满（窗态回拨）→再报升级计数文案。
	n.mu.Lock()
	n.window[CoordinateKey(tgt)].firstAt = time.Now().Add(-notifyWindow - time.Minute)
	n.window[CoordinateKey(tgt)].count = 2
	n.mu.Unlock()
	if rep := n.notify(context.Background(), tgt, "窗满再报"); rep == "" {
		t.Fatal("窗满再报应发送")
	}
	nots := stub.notifies()
	if len(nots) != 2 {
		t.Fatalf("通报落格数 = %d，期望 2（首报+窗满再报）", len(nots))
	}
	if !strings.Contains(nots[1].Body, "第 3 次通报") {
		t.Errorf("窗满再报文案缺升级计数: %s", nots[1].Body)
	}
}
