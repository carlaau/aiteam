// loop_wg_test.go —— P2-2 树收同步面测试（v0.6.1 任务书一 T4）：Run 在 ctx 取消
// 后等 watch 收割 goroutine 完成 KillTree→Wait→Release 才返回——「树收净」升格
// 同步面（M-47 P3-5 Unix 孤儿面根治锚：Run 返回=收割毕=子进程已 Wait 收齐）。
package keeper

import (
	"testing"
	"time"
)

// TestLoopRunWaitsTreeReap Run 返回=树收净：驻留桩 spawn 在途→cancel→Run 返回
// （wg.Wait 齐平收割 goroutine）→桩进程必已被 Wait 收齐（进程死）。前台停机等
// 树收再返回=红线 5 显式声明的有意行为变化（非回归）——本测试即该行为变化的锚。
func TestLoopRunWaitsTreeReap(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{mode: "resident", noRun: true})
	runReturned := make(chan struct{})
	go func() {
		_ = env.loop.Run(env.ctx)
		close(runReturned)
	}()
	env.tick() // Run 已消费 loop——手动 tick 触发首轮巡检（无活哨兵→spawn 驻留桩）
	waitFor(t, "桩子进程 spawn 上报", func() bool {
		return len(env.stub.spawnReports()) > 0
	})
	pid := env.stub.spawnReports()[0].PID

	env.cancel()
	select {
	case <-runReturned:
	case <-time.After(30 * time.Second):
		t.Fatal("Run 未在树收同步面收敛后返回（wg.Wait 卡死或超时）")
	}
	// Run 返回=wg 归零=收割 goroutine 的 KillTree→Wait→Release 全毕——桩进程必死
	// （Unix 面：Wait 返回即子进程收齐——孤儿面根治的直接证据）。
	waitFor(t, "桩子进程已被收割（进程死）", func() bool {
		_, alive := queryProcInfo(pid)
		return !alive
	})
}
