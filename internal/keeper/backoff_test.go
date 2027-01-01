package keeper

// backoff_test.go —— v0.6-M66 W-C 退避补充锚：ack 清零解除（pending 异动=清零形态）
// 与不同 event_seq 新事件解除（classify eventSeq>maxSeq 分支 clearBackoff）——
// 主三态（退避生效/pending 异动解除/新 seq 即时响应）在 TestLoopDedupBackoff 更新
// 版承载，本文件补独立断言面（候裁 e 序列值对拍+crash-loop 边界显式声明）。

import (
	"strings"
	"testing"

	"aiteam/internal/store"
)

// TestBackoffTicksSequence 退避序列对拍（候裁 e：指数 1/2/4/8/16 tick 上限 16）。
func TestBackoffTicksSequence(t *testing.T) {
	want := []int{1, 1, 2, 4, 8, 16, 16, 16} // n=0/1→1, 2→2, 3→4, 4→8, 5+→16
	for n, w := range want {
		if got := backoffTicks(n); got != w {
			t.Errorf("backoffTicks(%d) = %d，期望 %d", n, got, w)
		}
	}
}

// TestBackoffClearOnAckZero ack --receipt 后恢复即时响应锚：退避期信箱 pending
// 清零（ack 消费完 pending=0）=异动→立即解除恢复即时 spawn（W-C T2 态 3）。
func TestBackoffClearOnAckZero(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{
		mode: "hit-json",
		preRegister: []store.KeeperRunInput{{
			Project: "proj1", ColumnCode: "col1", Session: "s1", Role: "executor_x",
			EventSeq: 5,
		}},
	})
	// 预置退避态（直注——跳过首轮命中时序）：skip=2、基准 pending=0。
	key := env.coordKey
	env.loop.mu.Lock()
	env.loop.backoff[key] = &spawnBackoff{lastSeq: 5, hits: 2, skip: 2, pendingBase: 0}
	env.loop.mu.Unlock()

	// ack 清零形态：pending 从基准 0 变化?——清零形态=基准>0→0。重设基准演示:
	env.loop.mu.Lock()
	env.loop.backoff[key].pendingBase = 3
	env.loop.mu.Unlock()
	env.stub.setPending("proj1", "col1", "s1", "executor_x", 0)
	env.tick()
	waitFor(t, "ack 清零解除即时 spawn", func() bool { return env.stub.spawnCount() == 1 })
	if !strings.Contains(env.logBuf.String(), "退避解除") {
		t.Errorf("ack 清零解除应记日志（观测面）")
	}
}

// TestBackoffClearOnNewEventSeq 不同 event_seq 异动解除锚：新事件（eventSeq>
// maxSeq）经 classifyWatchExit 交 handler 且退避记账清除（新值守周期起算）。
func TestBackoffClearOnNewEventSeq(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{
		mode: "hit-json",
		preRegister: []store.KeeperRunInput{{
			Project: "proj1", ColumnCode: "col1", Session: "s1", Role: "executor_x",
			EventSeq: 5,
		}},
	})
	key := env.coordKey
	env.loop.mu.Lock()
	env.loop.backoff[key] = &spawnBackoff{lastSeq: 5, hits: 3, skip: backoffTicksMax, pendingBase: 0}
	env.loop.mu.Unlock()

	// 桩命中 seq=6（>maxSeq=5）——spawn 由退避解除或新事件触发……直接注入态下
	// skip=16>0 且 pending 无异动（pendingBase=0,桩 pending=0）→本轮跳过;
	// setPending 异动解除→spawn→命中 seq6→classify 交 handler+clearBackoff。
	env.stub.setPending("proj1", "col1", "s1", "executor_x", 1)
	t.Setenv(stubSeqEnv, "6")
	env.tick()
	waitFor(t, "解除后 spawn", func() bool { return env.stub.spawnCount() == 1 })
	waitFor(t, "新事件 handler 调用", func() bool { return len(env.hits()) == 1 })
	env.loop.mu.Lock()
	_, still := env.loop.backoff[key]
	env.loop.mu.Unlock()
	if still {
		t.Fatalf("新事件（eventSeq>maxSeq）应清除退避记账（新值守周期锚）")
	}
}
