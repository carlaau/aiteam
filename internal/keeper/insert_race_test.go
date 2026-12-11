// insert_race_test.go —— keeper 回合登记 UNIQUE 硬闸竞争路径钉子（v0.5-b3 审查
// 裁定笔 P2-8 附带用例；落 keeper 侧用 store 真实例——store 包零触碰）：两
// goroutine 并发 InsertKeeperRun 同幂等键（坐标四参+event_seq），断言恰一行成功、
// 失败方错误非 nil+末态幂等键面恰单行（「不产生两行」不变量）。错误形态两可皆
// 合法：失败方走查重先命中（ErrKeeperRunDuplicate）或撞 UNIQUE 硬闸兜底（普通
// 约束冲突错误）——错误归类映射登记 maintenance 不做，本测只钉不变量不钉错误类。
//
// 并发形（b1 T4 教训：MaxOpenConns=1 单连接池下 rows 迭代期嵌套查询自死锁）：
// 两 goroutine 各自完整调用 InsertKeeperRun 零嵌套查询，gate 通道同步起跑最大化
// SELECT→INSERT 窗口交错机会；无论交错落「查重先命中」还是「UNIQUE 硬闸兜底」，
// 断言面在全部交错序下等价成立（确定性钉子，非竞窗赌注）。
package keeper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"aiteam/internal/store"
)

func TestInsertKeeperRunConcurrentUniqueGate(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "aiteam.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatalf("建库目录失败: %v", err)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("打开 temp 库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	in := store.KeeperRunInput{
		Project: "proj-race", ColumnCode: "05", Session: "executor-B", Role: "executor_B",
		EventSeq: 7,
	}

	type insertResult struct {
		row store.KeeperRun
		err error
	}
	gate := make(chan struct{})
	results := make(chan insertResult, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-gate
			row, err := st.InsertKeeperRun(in)
			results <- insertResult{row: row, err: err}
		}()
	}
	close(gate)

	okCount, failCount := 0, 0
	var failErr error
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err == nil {
			okCount++
		} else {
			failCount++
			failErr = r.err
		}
	}
	if okCount != 1 || failCount != 1 {
		t.Fatalf("同幂等键并发登记应恰一行成功一行失败: ok=%d fail=%d failErr=%v", okCount, failCount, failErr)
	}
	if failErr == nil {
		t.Fatal("失败方错误应为非 nil")
	}
	// 错误形态两可皆合法（查重先命中=ErrKeeperRunDuplicate / UNIQUE 硬闸兜底=
	// 普通约束冲突错误）——只留痕定性，不钉错误类。
	if errors.Is(failErr, store.ErrKeeperRunDuplicate) {
		t.Logf("失败方走查重幂等错误（ErrKeeperRunDuplicate）: %v", failErr)
	} else {
		t.Logf("失败方走 UNIQUE 硬闸兜底错误: %v", failErr)
	}

	// 末态单行：幂等键面上不产生第二行（UNIQUE 硬闸失守=本测主害形态）。
	var n int
	err = st.DB.QueryRow(`SELECT COUNT(*) FROM keeper_runs
	 WHERE project = ? AND column_code = ? AND session = ? AND role = ? AND event_seq = ?`,
		in.Project, in.ColumnCode, in.Session, in.Role, in.EventSeq).Scan(&n)
	if err != nil {
		t.Fatalf("末态行数查询失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("末态应恰单行，got %d 行（UNIQUE 硬闸失守）", n)
	}
}
