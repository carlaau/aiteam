package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPluginHooksAlignment M-59 ③/M-60 Phase B T3（task-m60-phaseb）：插件 hooks
// 约定加载面结构对拍——hooks.json 固定路径 hooks/hooks.json（宿主 listPluginHook-
// Sources 加载链，hook-sources.ts:13 已核实）+事件键严格 7 全集（contracts/src/
// hooks/index.ts HookEventName——写错整份失效红线）+wrapper 单文件跨平台双段活例
// （官方 design-plugin run-hook.cmd 同款）+命令面零敏感值（hooks.json 命令字符串
// 纪律）。plugins/ 为 git 分发面（非 embed），本测试以仓库根相对路径直读。
func TestPluginHooksAlignment(t *testing.T) {
	// 仓库根定位：本测试文件位于 <root>/internal/cli/——三级上行即根。
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("仓库根解析失败: %v", err)
	}
	hooksJSONPath := filepath.Join(root, "plugins", "aiteam", "hooks", "hooks.json")
	wrapperPath := filepath.Join(root, "plugins", "aiteam", "hooks", "run-hook.cmd")

	data, err := os.ReadFile(hooksJSONPath)
	if err != nil {
		t.Fatalf("读 hooks.json 失败（%s）: %v", hooksJSONPath, err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("hooks.json 非 JSON: %v", err)
	}

	// 事件键 ∈ 7 全集（contracts HookEventName 实锤：SessionStart/UserPromptSubmit/
	// PreToolUse/PermissionRequest/PostToolUse/PostToolUseFailure/Stop）。
	seven := map[string]bool{
		"SessionStart": true, "UserPromptSubmit": true, "PreToolUse": true,
		"PermissionRequest": true, "PostToolUse": true, "PostToolUseFailure": true,
		"Stop": true,
	}
	if len(doc.Hooks) == 0 {
		t.Fatal("hooks.json 无任何事件条目")
	}
	for ev := range doc.Hooks {
		if !seven[ev] {
			t.Errorf("事件键 %q ∈ 7 全集外（写错整份失效红线）", ev)
		}
	}

	// Stop→hook heartbeat / PostToolUse(matcher Write|Edit|Bash)→hook action。
	stopConds := doc.Hooks["Stop"]
	if len(stopConds) != 1 || len(stopConds[0].Hooks) != 1 {
		t.Fatalf("Stop 条目形态 = %v，期望恰一组一 hook", stopConds)
	}
	if !strings.Contains(stopConds[0].Hooks[0].Command, "hook heartbeat") {
		t.Errorf("Stop 命令缺 hook heartbeat: %q", stopConds[0].Hooks[0].Command)
	}
	ptConds := doc.Hooks["PostToolUse"]
	if len(ptConds) != 1 || ptConds[0].Matcher != "Write|Edit|Bash" {
		t.Fatalf("PostToolUse matcher = %v，期望 Write|Edit|Bash", ptConds)
	}
	if !strings.Contains(ptConds[0].Hooks[0].Command, "hook action") {
		t.Errorf("PostToolUse 命令缺 hook action: %q", ptConds[0].Hooks[0].Command)
	}

	// 命令面零敏感值纪律：命令字符串不得含 token/密钥形参（wrapper 探测链自取）。
	for _, ev := range []string{"Stop", "PostToolUse"} {
		for _, c := range doc.Hooks[ev] {
			for _, h := range c.Hooks {
				low := strings.ToLower(h.Command)
				for _, banned := range []string{"token", "secret", "password"} {
					if strings.Contains(low, banned) {
						t.Errorf("%s 命令含敏感值形参 %q: %q", ev, banned, h.Command)
					}
				}
			}
		}
	}

	// wrapper 件在包内+双段活例形态（batch 段 CMDBLOCK+sh 段 exec）。
	wdata, err := os.ReadFile(wrapperPath)
	if err != nil {
		t.Fatalf("wrapper 件缺失（%s）: %v", wrapperPath, err)
	}
	ws := string(wdata)
	for _, want := range []string{"CMDBLOCK", "AITEAM_BIN", ".aiteam", "exec \"$BIN\" \"$@\""} {
		if !strings.Contains(ws, want) {
			t.Errorf("wrapper 缺要素 %q", want)
		}
	}
}
