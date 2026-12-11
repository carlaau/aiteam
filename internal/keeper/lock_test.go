package keeper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lock_test.go —— keeper 私有单实例进程锁测试（b1-spec R3.3/AC7，M-44）。
//
// 锁形态与 cli 包 servelock 同型（LockFileEx/flock 平台原语非阻塞独占，进程死即
// 内核释放，零陈旧态），但 keeper 包内自建不 import servelock（spec R3.3 裁定：
// keeper 专属语义零复用面）。同进程另一句柄取锁同样被拒（windows 强制锁实测
// ERROR_LOCK_VIOLATION / flock 视不同 fd 为独立竞争者），进程内互斥测试即真锁实测。

// TestAcquireKeeperLockFirstInstance 首实例取锁成功：锁文件在位、holder 空、
// release 幂等可多次调。
func TestAcquireKeeperLockFirstInstance(t *testing.T) {
	dir := t.TempDir()
	release, holder, err := AcquireKeeperLock(dir)
	if err != nil {
		t.Fatalf("首实例取锁失败: %v", err)
	}
	if holder != "" {
		t.Fatalf("首实例取锁成功时 holder 应为空串，got %q", holder)
	}
	if release == nil {
		t.Fatal("取锁成功时 release 不得为 nil")
	}
	if _, err := os.Stat(filepath.Join(dir, KeeperLockFile)); err != nil {
		t.Fatalf("锁文件未落位: %v", err)
	}
	release()
	release() // 幂等：二次调用不得 panic
}

// TestAcquireKeeperLockSecondInstanceRejected AC7 主断言：同库目录第二实例拒起，
// 错误属 ErrKeeperLocked 类、持有者诊断含 keeper 专属字样与 pid。
func TestAcquireKeeperLockSecondInstanceRejected(t *testing.T) {
	dir := t.TempDir()
	release1, _, err := AcquireKeeperLock(dir)
	if err != nil {
		t.Fatalf("首实例取锁失败: %v", err)
	}
	defer release1()

	_, holder, err := AcquireKeeperLock(dir)
	if err == nil {
		t.Fatal("第二实例取锁应被拒绝，got nil")
	}
	if !errors.Is(err, ErrKeeperLocked) {
		t.Fatalf("拒起错误应属 ErrKeeperLocked 类，got %v", err)
	}
	if !strings.Contains(err.Error(), "aiteam-keeper") {
		t.Fatalf("拒起诊断应含锁文件路径（aiteam-keeper.lock），got: %v", err)
	}
	if !strings.Contains(holder, "aiteam-keeper") {
		t.Fatalf("持有者诊断应含 keeper 专属字样，got %q", holder)
	}
	if !strings.Contains(holder, fmt.Sprintf(`"pid":%d`, os.Getpid())) {
		t.Fatalf("持有者诊断应含持有者 pid=%d，got %q", os.Getpid(), holder)
	}
}

// TestAcquireKeeperLockReleaseAllowsReacquire 释放后同目录可再取（正常停机让位）。
func TestAcquireKeeperLockReleaseAllowsReacquire(t *testing.T) {
	dir := t.TempDir()
	release1, _, err := AcquireKeeperLock(dir)
	if err != nil {
		t.Fatalf("首实例取锁失败: %v", err)
	}
	release1()

	release2, holder2, err := AcquireKeeperLock(dir)
	if err != nil {
		t.Fatalf("释放后再取锁失败: %v", err)
	}
	defer release2()
	if holder2 != "" {
		t.Fatalf("再取成功时 holder 应为空串，got %q", holder2)
	}
}

// TestAcquireKeeperLockDifferentDirsIndependent 锁粒度=库目录级：不同库目录互不
// 影响（E2E keeper 与生产 keeper 同机并存的隔离边界，spec R3.3）。
func TestAcquireKeeperLockDifferentDirsIndependent(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	releaseA, _, err := AcquireKeeperLock(dirA)
	if err != nil {
		t.Fatalf("A 目录取锁失败: %v", err)
	}
	defer releaseA()

	releaseB, _, err := AcquireKeeperLock(dirB)
	if err != nil {
		t.Fatalf("B 目录取锁应独立于 A（粒度=库目录级），got: %v", err)
	}
	defer releaseB()
}
