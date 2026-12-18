package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"aiteam/internal/client"
	"aiteam/internal/store"
	"aiteam/internal/types"
)

// identity_env.go —— CLI env 窗凭据通道（M-60 Phase A，task-m60-bindings T5）：
// 五命令（send/poll/ack/status/watch）专用身份解析包装——不动 validateIdentity/
// buildClient 签名（~35 调用点共用，全命令获通道=超授权，预审 P2-3 裁定收敛）。
//
// 三态口径：
//   - 显式优先：身份四参齐全=现状形态（逐字节不变——向后兼容硬闸）；
//   - env 命中：四参全缺+ZCODE_SESSION_ID 形态合法→绑定解析态（两跳——
//     hop1 凭据头 only 读端点取 serve 绑定解析身份〔404 binding_not_found 透传
//     退 4〕；hop2 以绑定真身纯显式发业务请求——零凭据头零绑定写入零竞态；
//     serve 端 poll/ack query 与 send target 皆身份的函数，凭据头-only 单跳到
//     业务端点会 400，两跳=零 handler 改动唯一合规形态，与 MCP 态2 同构）；
//   - 双缺硬错：本地退 2 教学句（不发请求）。
//
// 「显式>env」先例对齐=AITEAM_SERVER 查找链（client firstNonEmpty）；env 按
// 键名精确读取禁转储（P3-3——宿主凭证变量在列，值只进请求头不进日志/镜像）。
// 任一显式须四参齐全否则现状退 2（不与 env 拼接）。

// envHostSession CLI env 窗凭据变量名（宿主 Bash 工具注入，探证纪要 §五 bash.ts
// :519——主会话 sess_<uuid> 41 位/子代理 sess_subagent 前缀 56 位）。
const envHostSession = "ZCODE_SESSION_ID"

// resolveIdentityEnv 五命令身份解析三态（见包注释）。返回 (ident, hostID, err)：
// 显式态 hostID=env 值（env 在且形态合法——**声明绑定面**：显式四头+凭据头同请求
// →serve 声明态成功后绑定落表，M-60 建立链「AI 首次显式传即完成绑定」的 CLI 侧
// 载体；env 缺=零凭据头现状形态）；env 态 ident=零值+hostID=env 值（调用方
// resolveBoundIdentity 两跳）；双缺/部分显式/形态拒（仅 env 态）=ErrUsage（退 2，
// fail 链路统一出口）。显式态 env 形态坏不拦请求（显式传恒可用红线——凭据头由
// serve 双闸拒写，请求本体不受扰）。
func resolveIdentityEnv(id identityFlags) (client.Identity, string, error) {
	proj := strings.TrimSpace(id.project)
	col := strings.TrimSpace(id.column)
	sess := strings.TrimSpace(id.session)
	role := strings.TrimSpace(id.role)
	count := 0
	for _, v := range []string{proj, col, sess, role} {
		if v != "" {
			count++
		}
	}
	switch {
	case count == 4:
		ident := client.Identity{Project: proj, Column: col, Session: sess, Role: role}
		if v := strings.TrimSpace(os.Getenv(envHostSession)); v != "" {
			if err := store.ValidateHostSessionID(v); err == nil {
				return ident, v, nil // 声明绑定面：显式+窗凭据同请求
			}
		}
		return ident, "", nil
	case count > 0:
		// 部分显式：现状退 2 口径（validateIdentity 同款逐参指明缺失），不与 env 拼接。
		var missing []string
		for _, f := range []struct{ name, val string }{
			{"--project", proj}, {"--column", col}, {"--session", sess}, {"--role", role},
		} {
			if f.val == "" {
				missing = append(missing, f.name)
			}
		}
		return client.Identity{}, "", fmt.Errorf("%w: 缺少必填身份参数: %s（身份四参须显式传全量，不与 %s env 自动加载拼接——M-60）",
			ErrUsage, strings.Join(missing, ", "), envHostSession)
	case os.Getenv(envHostSession) == "":
		return client.Identity{}, "", fmt.Errorf("%w: 缺少身份四参 --project/--column/--session/--role，且 env %s 未设置（宿主窗内裸跑自动加载依赖该变量；无窗凭据环境请显式传四参，或首次显式传成功一次即服务端绑定后全通道自动——M-60）",
			ErrUsage, envHostSession)
	default:
		v := strings.TrimSpace(os.Getenv(envHostSession))
		if err := store.ValidateHostSessionID(v); err != nil {
			return client.Identity{}, "", fmt.Errorf("%w: env %s 形态不合法（%v）——子代理会话/直配字面量不落绑定表，请显式传身份四参",
				ErrUsage, envHostSession, err)
		}
		// 绑定解析态：零身份（判定权归 serve 绑定表）+窗凭据（两跳 hop1 输入）。
		return client.Identity{}, v, nil
	}
}

// resolveBoundIdentity env 绑定解析态两跳 hop1（task-m60-bindings T5）：GET
// /projects（非豁免读端点，恒 2xx 零副作用）+凭据头 only（零身份头）→serve
// identityBinding 绑定解析态→命中 2xx 回显双头取身份四元组；未命中 404
// binding_not_found（含子代理/字面量形态分叉教学句）经 APIError 透传（fail 映射
// 退 4）。hop2（业务请求）由调用方以返回身份纯显式发（c.Identity=返回值，零凭据头）。
func resolveBoundIdentity(ctx context.Context, c *client.Client, hostID string) (client.Identity, error) {
	bc := *c // 浅拷贝（HTTP 底层共享）
	bc.Identity = client.Identity{}
	bc.HostSession = hostID
	var raw json.RawMessage
	hdr, err := bc.DoWithHeaders(ctx, http.MethodGet, "/api/v1/projects", nil, &raw)
	if err != nil {
		return client.Identity{}, err
	}
	if hdr == nil {
		return client.Identity{}, fmt.Errorf("绑定解析回显缺失（serve 未回显身份头）——请显式传身份四参")
	}
	identStr := hdr.Get(types.HeaderAiteamIdentity)
	parts := strings.Split(identStr, "/")
	if len(parts) != 4 || strings.TrimSpace(identStr) == "" {
		return client.Identity{}, fmt.Errorf("绑定解析回显形态异常（%q ≠ <项目>/<栏目>/<会话>/<角色>）——请显式传身份四参", identStr)
	}
	return client.Identity{
		Project: parts[0], Column: parts[1], Session: parts[2], Role: parts[3],
	}, nil
}

// identComplete 身份四参齐全判定（resolveIdentityEnv 产物分叉判定：显式态 vs
// env 绑定解析态——五命令凭据头接线共用）。
func identComplete(id client.Identity) bool {
	return id.Project != "" && id.Column != "" && id.Session != "" && id.Role != ""
}

// applyEnvBoundIdentity env 绑定解析态接线（五命令 buildClient 后统一两行）：hop1
// 取绑定真身+回写 client 身份（hop2 纯显式）。返回回显来源（"bound"——CLI 本地
// 知来源，T6 回显行标注用；显式态由调用方以 "declared" 标注）。错误经 fail 链路
// 由调用方处理（APIError→退 4 冻结口径）。
func applyEnvBoundIdentity(ctx context.Context, c *client.Client, hostID string) (client.Identity, error) {
	return resolveBoundIdentity(ctx, c, hostID)
}

// identityEchoSuffix T6 CLI 回显行（人类形态输出尾行；--json 机器面零动）：
// identity=<p>/<c>/<s>/<r> (bound|declared)。
func identityEchoSuffix(ident client.Identity, source string) string {
	return fmt.Sprintf("identity=%s/%s/%s/%s (%s)",
		ident.Project, ident.Column, ident.Session, ident.Role, source)
}
