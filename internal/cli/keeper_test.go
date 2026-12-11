package cli

// keeper_test.go —— `aiteam keeper` 命令入口用法面测试（b1-spec R3.1/AC1，M-44）。
//
// T3 范围=启动前置的用法/配置拒起路径（函数级调用断言退出码，不起主环）：
//   - --config 显式路径必填（缺省拒起退 2 用法错——spec R1.1 裁量④）；
//   - 配置文件不存在退 2（绝不静默回落缺省路径）；
//   - 配置内容非法（JSON 破损）退 2。
// T4 增量=装配接线核（assembleKeeperLoop：Handler 非 nil 注入形态）。
// 主环全链归 internal/keeper 桩化单测（loop_test.go）与 T7 E2E，此处不重复。

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"aiteam/internal/keeper"
	"aiteam/internal/store"
)

// TestRunKeeperRequiresConfigFlag --config 缺省=拒起退 2（用法错）。
func TestRunKeeperRequiresConfigFlag(t *testing.T) {
	if code := RunKeeper(nil); code != 2 {
		t.Fatalf("无参数启动应退 2（--config 显式路径必填），got %d", code)
	}
	if code := RunKeeper([]string{"--server", "http://127.0.0.1:1"}); code != 2 {
		t.Fatalf("缺 --config 启动应退 2，got %d", code)
	}
}

// TestRunKeeperConfigFileNotExist 配置文件不存在=拒起退 2（绝不静默回落）。
func TestRunKeeperConfigFileNotExist(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent-keeper.json")
	if code := RunKeeper([]string{"--config", absent}); code != 2 {
		t.Fatalf("配置文件不存在应退 2，got %d", code)
	}
}

// TestRunKeeperConfigBadJSON 配置内容非法=拒起退 2（快失败不静默纠偏）。
func TestRunKeeperConfigBadJSON(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(p, []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("写破损配置失败: %v", err)
	}
	if code := RunKeeper([]string{"--config", p}); code != 2 {
		t.Fatalf("配置 JSON 破损应退 2，got %d", code)
	}
}

// TestAssembleKeeperLoopWiring T4 装配接线核（主会话授权越界面）：RunKeeper 经
// assembleKeeperLoop 构造命中 spawn 执行链并注入主环——loop/hh 非 nil，且
// HandleHit 方法值恰为 HitHandlerFunc 签名（编译期形态核：nil Handler 时主环
// 命中只记日志不拉起，即 T3 装配面为空的旧形态）。装配为纯构造零 HTTP 零
// spawn，不起主环不锁进程（与 RunKeeper 拒起路径测试同层，主环全链仍归
// internal/keeper 桩化单测）。
func TestAssembleKeeperLoopWiring(t *testing.T) {
	dir := t.TempDir()
	cwd := filepath.Join(dir, "ws")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatalf("建工作区失败: %v", err)
	}
	dbPath := filepath.Join(dir, "aiteam.db")
	if f, err := os.Create(dbPath); err != nil {
		t.Fatalf("预建库文件失败: %v", err)
	} else {
		_ = f.Close()
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("打开 temp 库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := &keeper.KeeperConfig{
		Targets: []keeper.KeeperTarget{{
			Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x", Cwd: cwd,
		}},
		DBPath:            dbPath,
		Server:            "http://127.0.0.1:1",
		Token:             "wiring-token",
		CommandTemplate:   "exec -p {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}",
		IntervalSeconds:   keeper.DefaultIntervalSeconds,
		RunTimeoutSeconds: keeper.DefaultRunTimeoutSeconds,
		MaxConcurrent:     keeper.DefaultMaxConcurrent,
		MaxRunsPerHour:    keeper.DefaultMaxRunsPerHour,
		EnvAllowlist:      keeper.DefaultEnvAllowlist(),
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	loop, hh := assembleKeeperLoop(cfg, st, ctx)

	if loop == nil || hh == nil {
		t.Fatalf("装配应返回主环与命中执行链非 nil 实例: loop=%v hh=%v", loop, hh)
	}
	var handler keeper.HitHandlerFunc = hh.HandleHit // 编译期签名形态核
	if handler == nil {
		t.Fatal("HandleHit 方法值不应为 nil")
	}
}
