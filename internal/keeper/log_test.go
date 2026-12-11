package keeper

// log_test.go —— keeper 日志脱敏层测试（b1-spec R5.7/AC6，M-44，T5）：--token
// 参数值/Authorization 头/显式密钥串三类掩码形态；watch 子进程 spawn 真实路径
// 的命令行落日志掩码实证（token 值零出现+掩码形态在）。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aiteam/internal/store"
)

// TestRedactText 掩码函数单元表：三类形态逐项+正常文本零误伤。
func TestRedactText(t *testing.T) {
	secret := "sekret-token-v1"
	cases := []struct {
		name     string
		in       string
		wantIn   []string // 掩码后必须出现的形态
		wantGone []string // 掩码后必须不出现（真实值）
	}{
		{
			name:     "--token分立值",
			in:       `aiteam watch --project p1 --token sekret-token-v1 --server http://x`,
			wantIn:   []string{"--token ***"},
			wantGone: []string{secret},
		},
		{
			name:     "--token等号值",
			in:       `run --token=sekret-token-v1 --mode yolo`,
			wantIn:   []string{"--token=***"},
			wantGone: []string{secret},
		},
		{
			name:     "Authorization头",
			in:       `Authorization: Bearer sekret-token-v1; GET /api/v1/ping`,
			wantIn:   []string{"***"},
			wantGone: []string{secret, "Bearer sekret-token-v1"},
		},
		{
			name:     "slog属性内嵌命令行",
			in:       `msg="watch 子进程已 spawn" cmd="aiteam watch --json --token sekret-token-v1 --server http://127.0.0.1:1" pid=42`,
			wantIn:   []string{"--token ***", `pid=42`},
			wantGone: []string{secret},
		},
		{
			name:     "密钥串裸值兜底",
			in:       `token 校验失败值=sekret-token-v1 来源未知`,
			wantIn:   []string{"值=***"},
			wantGone: []string{secret},
		},
		{
			name:     "正常文本零误伤",
			in:       `keeper 主环启动 interval=30s targets=2 project=proj1`,
			wantIn:   []string{"interval=30s", "targets=2"},
			wantGone: []string{"***"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := redactText(tc.in, []string{secret})
			for _, want := range tc.wantIn {
				if !strings.Contains(out, want) {
					t.Fatalf("掩码输出应含 %q，got: %s", want, out)
				}
			}
			for _, gone := range tc.wantGone {
				if strings.Contains(out, gone) {
					t.Fatalf("掩码输出不得含 %q，got: %s", gone, out)
				}
			}
		})
	}
}

// TestKeeperLoggerMasksSecrets 脱敏层实证：NewKeeperLogger 产出的 logger 落盘
// 内容 token 值零出现+掩码形态在（消息与属性两路）。
func TestKeeperLoggerMasksSecrets(t *testing.T) {
	buf := &syncBuffer{}
	logger := NewKeeperLogger(buf, "log-secret-9q8w7e")
	logger.Info("watch 子进程已 spawn（同坐标代挂）", "pid", 7,
		"cmd", `aiteam watch --project p1 --token log-secret-9q8w7e --server http://127.0.0.1:1`)
	logger.Warn("探活失败", "err", `Post "http://127.0.0.1:1/api/v1/ping": status=401 Authorization: Bearer log-secret-9q8w7e`)

	out := buf.String()
	if strings.Contains(out, "log-secret-9q8w7e") {
		t.Fatalf("脱敏层输出不得含 token 原值，日志:\n%s", out)
	}
	if strings.Count(out, "--token ***") != 1 {
		t.Fatalf("命令行 token 应掩码恰 1 处，日志:\n%s", out)
	}
	if strings.Count(out, "***") < 2 {
		t.Fatalf("Authorization 头应掩码，日志:\n%s", out)
	}
}

// TestWatchSpawnLogMasked 脱敏真实路径实证（R5.7）：watch 子进程 spawn 的命令行
// 落 keeper 日志（R3.6 命令行含 --token）——经脱敏层后 token 原值零出现、掩码
// 形态在。桩 watch（banner 模式秒退）+桩服务端 spawn 上报为同步点。
func TestWatchSpawnLogMasked(t *testing.T) {
	t.Setenv(stubEnv, "banner") // watch 桩：200 横幅秒退（spawn 日志已先落）
	srv := newStubServer(t)
	t.Setenv(stubSrvEnv, srv.srv.URL)

	dir := t.TempDir()
	cwd := mkDir(t, dir, "ws")
	dbPath := filepath.Join(dir, "data", "aiteam.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatalf("建库目录失败: %v", err)
	}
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

	cfg := &KeeperConfig{
		Targets:         []KeeperTarget{{Project: "proj1", Column: "col1", Session: "s1", Role: "executor_x", Cwd: cwd}},
		DBPath:          dbPath,
		Server:          srv.srv.URL,
		Token:           "watch-log-token-5t6y",
		CommandTemplate: "exec --message {{MESSAGE}} --cwd {{CWD}} --prompt-file {{PROMPT_FILE}}",
		IntervalSeconds: DefaultIntervalSeconds, RunTimeoutSeconds: DefaultRunTimeoutSeconds,
		MaxConcurrent: DefaultMaxConcurrent, MaxRunsPerHour: DefaultMaxRunsPerHour,
		EnvAllowlist: DefaultEnvAllowlist(),
	}
	buf := &syncBuffer{}
	loop := NewLoop(cfg, st, LoopOpts{
		Logger:   NewKeeperLogger(buf, cfg.Token), // 生产装配形态（cli/keeper.go 同款）
		SpawnBin: mustTestBin(),
		Interval: time.Hour, // ticker 灭自转——手动 tick 驱动
		TickNow:  make(chan struct{}, 4),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { _ = loop.Run(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("主环停机超时")
		}
	}()

	// 同步点：桩子进程上报 spawn（spawn 日志先于其退出落盘；窗口 30s 抗全仓
	// 并发下其他包测试抢核拖慢桩子进程起跑）。
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if len(srv.spawnReports()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(srv.spawnReports()) == 0 {
		t.Fatal("watch 桩未上报 spawn")
	}

	out := buf.String()
	if strings.Contains(out, cfg.Token) {
		t.Fatalf("watch spawn 日志不得含 token 原值，日志:\n%s", out)
	}
	if !strings.Contains(out, "--token ***") {
		t.Fatalf("watch spawn 日志应含掩码形态 --token ***，日志:\n%s", out)
	}
}
