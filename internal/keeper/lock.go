// lock.go —— keeper 私有单实例进程锁（b1-spec R3.3/AC7，M-44）。
//
// 同库目录起第二个 aiteam keeper 时启动即拒并给出持有者诊断——「双起=双挂互顶
// （四类根因之「互顶退位」的进程层复刻）拒绝」。机制=库目录级 OS 独占锁文件
// （平台原语见 lock_windows.go / lock_unix.go，形态照 cli 包 servelock 同型自建
// ——spec R3.3 裁定：不 import 不抽公共包不改 servelock，keeper 专属语义零复用
// 面）：持有者死亡=锁由内核自动释放，零陈旧态零误判，「能锁上=没有活实例」是
// OS 保证的真值，不做 PID 存活探测。锁文件留壳不删（删文件有并发竞态窗口，
// servelock.go serveLockFile 注同款论证）。锁粒度=库文件所在目录——E2E keeper
// 与生产 keeper 同机互斥的边界由不同库目录天然隔离。

package keeper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// KeeperLockFile keeper 单例锁文件名：落 db 文件同目录（锁粒度=db 目录级）。
// 锁文件不删只留壳（理由见文件头注）。
const KeeperLockFile = "aiteam-keeper.lock"

// keeperLockSummaryOffset 持有者摘要区起始偏移：字节 0 是锁字节——windows 强制锁
// 锁 [0,1)，锁区对所有其他句柄的读写必拒，摘要后置一字节、读写均绕开锁字节，
// windows/unix 两侧同构（servelock.go serveLockSummaryOffset 同款形态）。
const keeperLockSummaryOffset = 1

// keeperLockSummaryMaxRead 摘要读取上限：锁文件可能被外部污染成超大文件，诊断
// 读取按前缀封顶防巨量分配（单行 JSON 摘要远小于此，前缀足够诊断）。
const keeperLockSummaryMaxRead = 4 << 10

// ErrKeeperLocked 「锁被占」类错误哨兵：取锁失败两类区分的关键——被占时
// errors.Is(err, ErrKeeperLocked) 成立且 holder 带持有者诊断；锁文件创建失败等
// 系统拒绝不落入此类、不附持有者诊断（创建失败≠被占）。
var ErrKeeperLocked = errors.New("keeper 锁被占")

// errKeeperLockRegionHeld 平台原语层内部哨兵：LockFileEx/flock 返回「锁区已被占」
// 类 errno 时映射到它，编排层据此归入 ErrKeeperLocked 类，不外泄。
var errKeeperLockRegionHeld = errors.New("锁区已被其他持有者占用")

// keeperLockHeldError 锁被占错误：携带锁文件路径与持有者摘要（可空=信息不可读），
// Unwrap 归到 ErrKeeperLocked 供调用方分类。
type keeperLockHeldError struct {
	path   string
	holder string
}

func (e *keeperLockHeldError) Error() string {
	if e.holder == "" {
		return fmt.Sprintf("keeper 锁被占（%s），另一 keeper 实例可能正在运行（持有者信息不可读）", e.path)
	}
	return fmt.Sprintf("keeper 锁被占（%s），另一 keeper 实例可能正在运行；持有者: %s", e.path, e.holder)
}

func (e *keeperLockHeldError) Unwrap() error { return ErrKeeperLocked }

// keeperLockInfo 锁文件持有者摘要（单行 JSON）。Kind=keeper 专属字样（诊断锚——
// 持有者摘要文案 keeper 专属，R3.3）；pid/start_at 在取锁时点写入。
type keeperLockInfo struct {
	Kind    string `json:"kind"` // 恒 "aiteam-keeper"
	PID     int    `json:"pid"`
	DBDir   string `json:"db_dir"`
	StartAt string `json:"start_at"`
}

// AcquireKeeperLock 取库目录级 keeper 单实例进程锁（spec R3.3）。
//
// 返回值语义：成功时 err=nil、release 幂等可多次调（sync.Once）、holder 空串；
// 被占时 err 属 ErrKeeperLocked 类、holder=锁文件读到的持有者摘要文本（可空串，
// 含 keeper 专属字样与 pid）；创建/取锁的系统性失败为普通错误（非 ErrLocked 类）、
// holder 空、release nil。
func AcquireKeeperLock(dbDir string) (release func(), holder string, err error) {
	path := filepath.Join(dbDir, KeeperLockFile)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, "", fmt.Errorf("创建 keeper 锁文件失败（%s）: %w", path, err)
	}
	rel, err := lockKeeperExclusive(f)
	if err != nil {
		_ = f.Close()
		if errors.Is(err, errKeeperLockRegionHeld) {
			diag := readKeeperLockSummary(path)
			return nil, diag, &keeperLockHeldError{path: path, holder: diag}
		}
		return nil, "", fmt.Errorf("取 keeper 锁失败（%s）: %w", path, err)
	}
	writeKeeperLockSummary(f, dbDir)
	var once sync.Once
	return func() {
		once.Do(func() {
			rel()
			_ = f.Close() // 进程退出/句柄关闭亦由系统兜底释放，此处是正常路径收尾
		})
	}, "", nil
}

// writeKeeperLockSummary 写持有者摘要（单行 JSON，尽力而为）：经锁句柄本身在锁
// 字节之后写入（windows 强制锁下同句柄持有者可写）；写前截断到锁字节之后——
// 崩溃重启留下的旧摘要可能比新摘要长，不截断会残尾致 JSON 不可解析。失败只
// Warn 不影响锁的取得——排他性由 OS 锁保证，被占方读不到摘要自然降级为「不可读」。
func writeKeeperLockSummary(f *os.File, dbDir string) {
	b, err := json.Marshal(keeperLockInfo{
		Kind:    "aiteam-keeper",
		PID:     os.Getpid(),
		DBDir:   dbDir,
		StartAt: time.Now().Format(time.RFC3339),
	})
	if err != nil {
		// 理论不可达：字段全是可序列化标量；对冲未来加字段引入序列化失败。
		slog.Warn("keeper 锁摘要序列化失败（不影响锁的持有）", "err", err)
		return
	}
	if err := f.Truncate(keeperLockSummaryOffset); err != nil {
		slog.Warn("keeper 锁摘要截断失败（不影响锁的持有）", "lock", f.Name(), "err", err)
		return
	}
	if _, err := f.WriteAt(b, keeperLockSummaryOffset); err != nil {
		slog.Warn("keeper 锁摘要写入失败（不影响锁的持有）", "lock", f.Name(), "err", err)
	}
}

// readKeeperLockSummary 读持有者摘要（锁字节之后起读，绕开强制锁）：任何失败/
// 为空一律返回空串——诊断降级为「持有者信息不可读」，不影响错误归类。
func readKeeperLockSummary(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || st.Size() <= keeperLockSummaryOffset {
		return ""
	}
	b := make([]byte, min(st.Size()-keeperLockSummaryOffset, keeperLockSummaryMaxRead))
	if _, err := f.ReadAt(b, keeperLockSummaryOffset); err != nil {
		return ""
	}
	return string(bytes.Trim(b, "\x00 \t\r\n"))
}
