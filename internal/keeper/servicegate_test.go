// servicegate_test.go —— 服务形态启动闸测试（v0.6.1 任务书一 T4）：相对路径拒闸
// 锚（服务形态拒+前台同值零变化回归锚双面）+启动重试窗三态（不可达超窗退配置错/
// 恢复即过/HTTP 层应答不重试）。
package keeper

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tempValidConfig 合法最小配置（绝对路径——拒闸绿面底座）。
func tempValidConfig(t *testing.T) *KeeperConfig {
	t.Helper()
	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "db.sqlite")
	if err := os.WriteFile(db, []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	return &KeeperConfig{
		Targets:         []KeeperTarget{{Project: "p", Column: "05", Session: "s", Role: "executor_x", Cwd: ws}},
		DBPath:          db,
		Server:          "http://127.0.0.1:1",
		Token:           "tok",
		CommandTemplate: "ping {{MESSAGE}} {{CWD}} {{PROMPT_FILE}}",
		// 数值字段全合法值（前台 ValidateConfig 全项校验面用——服务闸测试不消费但不碍）。
		IntervalSeconds:   30,
		RunTimeoutSeconds: 7200,
		MaxConcurrent:     2,
		MaxRunsPerHour:    12,
		EnvAllowlist:      []string{"PATH"},
	}
}

// relativeBaseSetup 换相对基准（相对路径语义=进程 cwd 的测试形态）：Chdir 到
// relDir 并在其下建 db 文件与 ws 目录，返回 (相对 db 路径, 相对 ws 路径)。
func relativeBaseSetup(t *testing.T) (string, string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relDir := t.TempDir()
	if err := os.Chdir(relDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.WriteFile(filepath.Join(relDir, "db.sqlite"), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(relDir, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(relDir, "db.sqlite"), filepath.Join(relDir, "ws")
}

// TestServiceFormRejectsRelativePaths 相对路径拒闸锚（P1-2）：服务形态 db_path/
// targets[].cwd 相对值→拒起+诊断句点名 System32；绝对值→过。
func TestServiceFormRejectsRelativePaths(t *testing.T) {
	cfg := tempValidConfig(t)
	if err := ValidateServiceFormConfig(cfg); err != nil {
		t.Fatalf("全绝对配置应过闸: %v", err)
	}

	relDb, relWs := relativeBaseSetup(t)
	cfg2 := tempValidConfig(t)
	dbAbs, err := filepath.Abs(relDb)
	if err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relWsPath, err := filepath.Rel(wd, relWs)
	if err != nil {
		t.Fatal(err)
	}
	relDbPath, err := filepath.Rel(wd, dbAbs)
	if err != nil {
		t.Fatal(err)
	}
	cfg2.DBPath = relDbPath
	cfg2.Targets[0].Cwd = relWsPath
	err = ValidateServiceFormConfig(cfg2)
	if err == nil {
		t.Fatal("相对 db_path/cwd 服务形态应拒起")
	}
	if !strings.Contains(err.Error(), "System32") {
		t.Errorf("诊断句应点名 System32（服务进程工作目录）: %v", err)
	}
	if strings.Count(err.Error(), "相对路径") != 2 {
		t.Errorf("db_path 与 cwd 两项都应逐条指认: %v", err)
	}
}

// TestForegroundZeroChangeOnRelativePaths 前台回归锚（红线 5）：同值相对配置前台
// 链（ValidateConfig，无服务闸）零变化——相对 cwd 目录实存即过本地校验段（相对
// 闸只挂服务形态）。db_path 相对值在前台仍走既有「文件存在预检」语义（实存即过）。
func TestForegroundZeroChangeOnRelativePaths(t *testing.T) {
	relDb, relWs := relativeBaseSetup(t)
	dbAbs, err := filepath.Abs(relDb)
	if err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cfg := tempValidConfig(t)
	cfg.Targets[0].Cwd, err = filepath.Rel(wd, relWs)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBPath, err = filepath.Rel(wd, dbAbs)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("前台链同值相对配置应零变化照常过本地校验段: %v", err)
	}
	if err := ValidateServiceFormConfig(cfg); err == nil {
		t.Fatal("服务形态同值应拒（对照面）")
	}
}

// stubServerValidate 桩 serve 校验端点（ping+栏目两响应；mode 控不可达/404/健康）。
func stubServerValidate(t *testing.T, mode string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/v1/ping"):
			if mode == "ping503" {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"code":"unhealthy","message":"x"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"version":"stub","now":"2027-01-02T00:00:00Z"}}`))
		case strings.Contains(r.URL.Path, "/api/v1/projects/"):
			_, _ = w.Write([]byte(`{"data":{"columns":[{"code":"05"}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// validCfgForServer 指向给定 server 的合法配置（坐标栏 05 与桩对齐）。
func validCfgForServer(server string) *KeeperConfig {
	return &KeeperConfig{
		Targets:         []KeeperTarget{{Project: "p", Column: "05", Session: "s", Role: "executor_x", Cwd: "."}},
		DBPath:          "x.db",
		Server:          server,
		Token:           "tok",
		CommandTemplate: "ping {{MESSAGE}} {{CWD}} {{PROMPT_FILE}}",
	}
}

// TestRetryWindowUnreachableExhaustsWindow 重试窗超窗（候裁 e）：不可达地址反复退
// 避至窗耗尽→返回超窗错误（判配置错拒起退 2 的调用面输入）。注入小窗（120ms）
// 快速收敛，不真等 15s。
func TestRetryWindowUnreachableExhaustsWindow(t *testing.T) {
	cfg := validCfgForServer("http://127.0.0.1:1") // 关闭端口=连接拒绝（不可达类）
	start := time.Now()
	err := ValidateAgainstServerWithRetry(context.Background(), cfg, nil, 120*time.Millisecond)
	if err == nil {
		t.Fatal("不可达超窗应返回错误")
	}
	if !strings.Contains(err.Error(), "启动重试窗") {
		t.Errorf("错误应声明重试窗耗尽形态: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("120ms 窗不应真等: %s", elapsed)
	}
}

// TestRetryWindowRecoversWhenServeReady 窗内恢复即过：前两次探活连接中断（handler
// panic 断连=网络层不可达类）第三次起恢复→nil。
func TestRetryWindowRecoversWhenServeReady(t *testing.T) {
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	tries := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-mu
		tries++
		down := tries <= 2
		mu <- struct{}{}
		if down {
			// panic 断连=客户端连接重置（网络层不可达类——httptest 无断连开关的
			// 等价形态；http.Server recover 后关闭连接不回 HTTP 应答）。
			panic("连接中断")
		}
		if strings.HasSuffix(r.URL.Path, "/api/v1/ping") {
			_, _ = w.Write([]byte(`{"data":{}}`))
			return
		}
		if strings.Contains(r.URL.Path, "/api/v1/projects/") {
			_, _ = w.Write([]byte(`{"data":{"columns":[{"code":"05"}]}}`))
		}
	}))
	defer srv.Close()
	cfg := validCfgForServer(srv.URL)
	if err := ValidateAgainstServerWithRetry(context.Background(), cfg, nil, 3*time.Second); err != nil {
		t.Fatalf("窗内恢复应过: %v", err)
	}
}

// TestRetryWindowHTTPErrNoRetry HTTP 层明确应答不重试（配置错类立即返回）：ping503
// 一次即返回，零重试（窗 3s 若有重试必然超时档可见）。
func TestRetryWindowHTTPErrNoRetry(t *testing.T) {
	srv := stubServerValidate(t, "ping503")
	cfg := validCfgForServer(srv.URL)
	start := time.Now()
	err := ValidateAgainstServerWithRetry(context.Background(), cfg, nil, 3*time.Second)
	if err == nil {
		t.Fatal("HTTP 503 应返回错误（配置错类）")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("HTTP 层应答应立即返回零重试（实测 %s）", elapsed)
	}
}

// TestForegroundValidateAgainstServerUnchanged 前台单次语义回归锚：不可达地址前台
// ValidateAgainstServer 单次即返回（不进重试窗——窗 15s 若生效必然可见耗时）。
func TestForegroundValidateAgainstServerUnchanged(t *testing.T) {
	cfg := validCfgForServer("http://127.0.0.1:1")
	start := time.Now()
	err := ValidateAgainstServer(cfg, nil)
	if err == nil {
		t.Fatal("不可达应报错")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("前台单次语义不应有重试窗（实测 %s）", elapsed)
	}
}
