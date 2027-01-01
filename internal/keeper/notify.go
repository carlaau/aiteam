// notify.go —— keeper 通报面（v0.6-M63 W-A T4，候裁 f 定案）：判死重建通报 +
// serve 恢复补报两路共机制（W-C 长期未回执提醒候选同挂本机制）。实现路径=进程内
// client POST（直发 serve 信箱端点 #9，零新配置面零外部依赖）；发信身份=被通报
// 坐标四参复用既有会话行（避开 M-58 声明端窗名闸——窗名闸拦截的是「错名新格」，
// 复用行=既有身份合法发信面）；落 controller 格（direct → role=controller），
// level=important（分级响应纪律：当前原子步骤完成后处理）。
//
// 通报键=坐标+时间窗计数（候裁 f：「窗内首报+窗满升级」；「零命中史 event_seq=0
// 退化」与「同 event_seq 一次性去重」两案已否——时间窗计数对 serve 不可达反复
// 抖动/同坐标反复判死两类反复面都收敛，窗内不重复刷信，窗满再报升级第 N 次）。
package keeper

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// notifyWindow 通报时间窗（同坐标窗内首报后去重；窗满再报升级计数）。
const notifyWindow = time.Hour

// notifier keeper 通报器（进程内 client POST+时间窗计数去重）。
type notifier struct {
	cfg    *KeeperConfig
	httpc  *http.Client
	logger *slog.Logger

	mu     sync.Mutex
	window map[string]*notifyState // 通报键（坐标四参）→窗态
}

// notifyState 单通报键窗态：firstAt=窗起点（首报时刻），count=窗内通报请求累计
// （首报=1；后续同窗请求只计数不发送——去重面）。
type notifyState struct {
	firstAt time.Time
	count   int
}

// newNotifier 装配通报器（NewLoop 接线；httpc 与主环共客户端——UA 横切统一）。
func newNotifier(cfg *KeeperConfig, httpc *http.Client, logger *slog.Logger) *notifier {
	if httpc == nil {
		httpc = newKeeperHTTPClient()
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &notifier{cfg: cfg, httpc: httpc, logger: logger, window: map[string]*notifyState{}}
}

// notify 通报落信箱（尽力面——失败记日志不阻塞主链，返回空串=未落/去重）：
// 同坐标时间窗内首报后去重（只计数）；窗满再报升级「第 N 次通报」文案。
// 发信身份=坐标四参复用既有会话行；target=direct → role=controller（落 controller
// 格——「判死重建 important 通报落 controller 格」任务书原文）。
func (n *notifier) notify(ctx context.Context, t KeeperTarget, body string) string {
	key := CoordinateKey(t)
	n.mu.Lock()
	st := n.window[key]
	if st == nil {
		st = &notifyState{}
		n.window[key] = st
	}
	now := time.Now()
	if st.count > 0 && now.Sub(st.firstAt) < notifyWindow {
		st.count++
		n.mu.Unlock()
		n.logger.Info("通报去重（同坐标时间窗内已首报，仅计数）",
			"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role,
			"window_count", st.count)
		return ""
	}
	nth := 1
	if st.count > 0 {
		nth = st.count + 1 // 窗满再报：累计次数升级文案
	}
	st.firstAt = now
	st.count = 1
	n.mu.Unlock()

	if nth > 1 {
		body = fmt.Sprintf("%s（第 %d 次通报）", body, nth)
	}
	if err := n.postMailbox(ctx, t, body); err != nil {
		n.logger.Warn("通报 POST 失败（尽力面不阻塞）",
			"project", t.Project, "column", t.Column, "err", err)
		return ""
	}
	return fmt.Sprintf("controller 格 important（%s/%s）", t.Project, t.Column)
}

// notifyDeadRebuild 判死重建通报（W-A T4：查岗判死 --force 接管后随发——身份=被
// 重建坐标四参复用既有会话行）。
func (n *notifier) notifyDeadRebuild(ctx context.Context, t KeeperTarget) {
	rep := n.notify(ctx, t,
		"keeper 通报：查岗判死（serve evidence=degraded，同机 pid 死/复用而 ping 残值仍活）——已以 --force 接管重建值守（残值窗内重建，同 tick 至多一发）")
	if rep != "" {
		n.logger.Info("判死重建通报已落信箱",
			"project", t.Project, "column", t.Column, "session", t.Session, "role", t.Role, "detail", rep)
	}
}

// postMailbox 信箱直投（端点 #9 POST /api/v1/messages）：请求体=direct →
// role=controller；身份四头=坐标四参（X-Aiteam-*，identityHeaders 同源）+Bearer+
// 专属 UA 横切（AC4③——doRequestHeaders 无 body 形态，POST 体请求在通报面自建，
// 头注入与 UA 逐键同型防双路径漂移）。回应读面限长（复用 readBodyCapped 防御面）。
func (n *notifier) postMailbox(ctx context.Context, t KeeperTarget, body string) error {
	payload := map[string]any{
		"target": map[string]any{
			"kind":   "direct",
			"column": t.Column,
			"role":   "controller",
		},
		"level": "important",
		"body":  body,
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("通报体序列化失败: %w", err)
	}
	endpoint := trimServerSuffix(n.cfg.Server) + "/api/v1/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("构造通报请求失败: %w", err)
	}
	req.Header.Set("User-Agent", UserAgent())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if n.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+n.cfg.Token)
	}
	for k, v := range identityHeaders(t) {
		req.Header.Set(k, v)
	}
	httpc := n.httpc
	if httpc == nil {
		httpc = newKeeperHTTPClient()
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("通报请求失败: %w", err)
	}
	respBody := readBodyCapped(resp)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("通报 HTTP %d: %s", resp.StatusCode, truncateDiag(string(respBody)))
	}
	return nil
}

// trimServerSuffix 尾斜杠剥离（loop.go 内联同型——通报面独立小助手避免跨文件耦合）。
func trimServerSuffix(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}
