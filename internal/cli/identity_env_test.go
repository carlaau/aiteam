package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aiteam/internal/client"
	"aiteam/internal/types"
)

// M-60 Phase A（task-m60-bindings T5）：CLI env 通道五命令专用身份解析。
// 三态=显式优先（四参齐全，现状形态）/env 命中（四参全缺+ZCODE_SESSION_ID 形态
// 合法→绑定解析态两跳）/双缺硬错（本地退 2 教学句）；任一显式须四参齐全否则
// 现状退 2（不与 env 拼接）。「显式>env」先例对齐=AITEAM_SERVER firstNonEmpty
// 查找链；按键名精确读取禁转储（P3-3——宿主凭证变量在列）。CLI 收服务端拒绝
// （404 binding_not_found 等）退 4（integration_b6_test.go:412 冻结口径——
// APIError→mapExitCode 既有映射，本批测试锚定）。

// stripIdentityEcho 剥 T6 回显行（M-60 起人类形态 OK 行后带 identity=…）——
// 既有输出契约断言聚焦业务面（回显行存在性归本文件 TestSendEnvBoundEndToEnd 专测）。
func stripIdentityEcho(stdout string) string {
	const nl = "\n"
	var kept []string
	for _, ln := range strings.Split(stdout, nl) {
		if strings.HasPrefix(ln, "identity=") {
			continue
		}
		kept = append(kept, ln)
	}
	return strings.Join(kept, nl)
}

// TestResolveIdentityEnvThreeStates 三态各一：显式四参齐=（ident,"",nil）现状；
// 四参全缺+env 形态合法=（零值,env 值,nil）绑定解析态；四参全缺+env 缺=ErrUsage。
func TestResolveIdentityEnvThreeStates(t *testing.T) {
	// 态1 显式齐全（env 显式置空——宿主窗内跑测试进程会继承真实 ZCODE_SESSION_ID，
	// 显式态 env 在时=声明绑定面返回 hostID，须隔离出「env 缺」形态）。
	t.Setenv("ZCODE_SESSION_ID", "")
	id := identityFlags{project: "p-a", column: "05", session: "s", role: "executor"}
	ident, hostID, err := resolveIdentityEnv(id)
	if err != nil || hostID != "" {
		t.Fatalf("显式态 = (%+v, %q, %v)，期望 (ident, \"\", nil)", ident, hostID, err)
	}
	if ident.Project != "p-a" || ident.Session != "s" {
		t.Errorf("显式态 ident = %+v，期望清洗后四参", ident)
	}

	// 态2 env 命中（四参全缺）。
	t.Setenv("ZCODE_SESSION_ID", "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e")
	ident, hostID, err = resolveIdentityEnv(identityFlags{})
	if err != nil {
		t.Fatalf("env 态报错: %v", err)
	}
	if hostID != "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e" {
		t.Errorf("env 态 hostID = %q，期望 env 值", hostID)
	}
	if ident != (client.Identity{}) {
		t.Errorf("env 态 ident = %+v，期望零值（身份判定权归 serve 绑定表）", ident)
	}

	// 态3 双缺硬错。
	os.Unsetenv("ZCODE_SESSION_ID")
	_, _, err = resolveIdentityEnv(identityFlags{})
	if err == nil {
		t.Fatal("双缺态无错，期望 ErrUsage")
	}
}

// TestResolveIdentityEnvPartialExplicit 部分显式（含 env 在场）退 2：不与 env
// 拼接（现状口径——任一显式须四参齐全）。
func TestResolveIdentityEnvPartialExplicit(t *testing.T) {
	t.Setenv("ZCODE_SESSION_ID", "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e")
	id := identityFlags{project: "p-a", column: "05"} // 2/4 参
	_, _, err := resolveIdentityEnv(id)
	if err == nil {
		t.Fatal("部分显式+env 无错，期望退 2（不拼接）")
	}
	if !strings.Contains(err.Error(), "--session") {
		t.Errorf("部分显式教学句缺缺失参名: %v", err)
	}
}

// TestResolveIdentityEnvBadForm env 形态拒：${ 字面量（直配形态漏字面量）与
// 子代理 id——ErrUsage 退 2（本地校验缺漏不发请求）。
func TestResolveIdentityEnvBadForm(t *testing.T) {
	for _, bad := range []string{"${ZCODE_SESSION_ID}", "sess_subagent_0123456789abcdef0123456789abcdef01234567", "nope"} {
		t.Setenv("ZCODE_SESSION_ID", bad)
		_, _, err := resolveIdentityEnv(identityFlags{})
		if err == nil {
			t.Fatalf("env 形态 %q 无错，期望退 2", bad)
		}
	}
}

// TestResolveIdentityEnvTeaching 双缺教学句：指明 env 变量名与显式传/绑定机制
// 指引（教育面）。
func TestResolveIdentityEnvTeaching(t *testing.T) {
	os.Unsetenv("ZCODE_SESSION_ID")
	_, _, err := resolveIdentityEnv(identityFlags{})
	if err == nil {
		t.Fatal("双缺无错")
	}
	for _, want := range []string{"ZCODE_SESSION_ID", "--project"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("教学句缺 %q: %v", want, err)
		}
	}
}

// TestResolveBoundIdentityTwoHop env 绑定解析两跳：hop1 凭据头 only（零身份头）
// →serve 回显身份；返回绑定真身。hop2 由调用方发（此处断言 hop1 请求形态）。
func TestResolveBoundIdentityTwoHop(t *testing.T) {
	hop := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hop++
		if hop == 1 {
			if got := r.Header.Get(types.HeaderAiteamHostSession); got != "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e" {
				t.Errorf("hop1 凭据头 = %q", got)
			}
			for _, k := range []string{types.HeaderAiteamProject, types.HeaderAiteamColumn, types.HeaderAiteamSession, types.HeaderAiteamRole} {
				if r.Header.Get(k) != "" {
					t.Errorf("hop1 竟带 %s（期望零身份头）", k)
				}
			}
		}
		w.Header().Set(types.HeaderAiteamIdentity, "p-a/05/bound-s/executor")
		w.Header().Set(types.HeaderAiteamIdentitySource, "bound")
		w.Write([]byte(`{"data":{"projects":[]}}`))
	}))
	defer ts.Close()

	c := client.NewClient(ts.URL, "", client.Identity{})
	ident, err := resolveBoundIdentity(context.Background(), c, "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e")
	if err != nil {
		t.Fatalf("两跳解析失败: %v", err)
	}
	if ident.Project != "p-a" || ident.Session != "bound-s" || ident.Role != "executor" {
		t.Errorf("绑定真身 = %+v，期望回显四元组", ident)
	}
}

// TestSendEnvBoundEndToEnd send env 态全链：零四参+env 在→两跳→send OK+回显行
// (bound)——hop2 请求带绑定身份头+零凭据头（sender 记真身前置）。
func TestSendEnvBoundEndToEnd(t *testing.T) {
	hop := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hop++
		w.Header().Set(types.HeaderAiteamIdentity, "p-a/05/bound-s/executor")
		w.Header().Set(types.HeaderAiteamIdentitySource, "bound")
		if hop == 1 {
			w.Write([]byte(`{"data":{"projects":[]}}`))
			return
		}
		// hop2：send 业务请求——绑定身份头+零凭据头。
		if got := r.Header.Get(types.HeaderAiteamHostSession); got != "" {
			t.Errorf("hop2 竟带凭据头 %q（期望零——纯显式零绑定写入）", got)
		}
		if r.Header.Get(types.HeaderAiteamSession) != "bound-s" {
			t.Errorf("hop2 身份头 session = %q，期望绑定真身", r.Header.Get(types.HeaderAiteamSession))
		}
		w.Write([]byte(`{"data":{"seq":7,"created_at":"2026-01-01T00:00:00Z","level":"normal","kind":"direct"}}`))
	}))
	defer ts.Close()
	t.Setenv("ZCODE_SESSION_ID", "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e")

	var code int
	stdout, _ := captureStdoutStderr(t, func() {
		code = runSend(context.Background(),
			[]string{"--to-role", "controller", "--body", "hi", "--no-mirror"}, ts.URL)
	})
	if code != 0 {
		t.Fatalf("send env 态退出码 = %d，期望 0（stderr 见运行输出）", code)
	}
	if !strings.Contains(stdout, "OK seq=7") {
		t.Errorf("stdout 缺 OK 行: %q", stdout)
	}
	if !strings.Contains(stdout, "identity=p-a/05/bound-s/executor (bound)") {
		t.Errorf("stdout 缺 bound 回显行: %q", stdout)
	}
}

// TestExit4BindingNotFound env 态 hop1 404 binding_not_found→退 4（APIError→
// mapExitCode 既有映射锚定；教学句透传 stderr）。
func TestExit4BindingNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"binding_not_found","message":"窗凭据尚无身份绑定——首次调用请显式带身份四参"}}`))
	}))
	defer ts.Close()
	t.Setenv("ZCODE_SESSION_ID", "sess_8e806c81-6ba3-4c23-95e2-46000971dd2e")

	var code int
	captureStdoutStderr(t, func() {
		code = runSend(context.Background(),
			[]string{"--to-role", "controller", "--body", "hi", "--no-mirror"}, ts.URL)
	})
	if code != 4 {
		t.Fatalf("binding_not_found 退出码 = %d，期望 4（APIError 冻结口径）", code)
	}
}
