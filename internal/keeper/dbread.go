// dbread.go —— keeper 经 db_path 只读直查面（b1-spec R4.2/R4.3，M-44）：
//   - 坐标→库内 ID 解析（projects/columns/sessions code/name→id，位点键组织
//     维度所需——ack_positions 以 (column_id, consumer) 为键、对话位点以
//     chat:session:<session_id> 为 consumer）；
//   - recalled_messages 墓碑批量查询（撤回识别，R4.2）；
//   - 消费位点只读探测（经 store.ConsumerPosition——缺行=0 纯读零写口径）。
//
// 红线锚：R4.3「位点来源=keeper 经 db_path 只读直查 ack_positions（零 HTTP、
// 零写）」——禁走 store.GetPositions（其信箱行缺失走 lazyInitMailbox 惰性
// upsert 落行=写副作用，且取值为当时 MAX(seq) 会把未消费面误判为已消费）；
// 禁走信箱接口 poll（同 R4.1——惰性位点初始化陷阱）。全部 SELECT 经
// Store.DB 直查（Store 结构注释明示外部可直查、勿 Close/勿改池参数）。
package keeper

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"aiteam/internal/store"
)

// tombstoneChunk 墓碑 IN 查询分块大小（SQLite 变量上限防御——命中批次可达
// 全量积压规模）。
const tombstoneChunk = 500

// coordIDs 坐标库内 ID（位点键组织维度）。
type coordIDs struct {
	projectID int64
	columnID  int64
	sessionID int64 // 0=会话行缺失（未注册坐标——对话位点按 0 处理，R4.2）
}

// resolveCoordIDs 坐标四参→库内 ID 解析（只读）。项目/栏目缺失=错误（配置
// 校验链已在启动时挡，此处为防御面兜底）；会话行缺失=合法（sessionID=0——
// 对话位点 consumer=chat:session:<id> 查不到行，readPositions 按 0 处理）。
func (h *HitHandler) resolveCoordIDs(coord KeeperTarget) (coordIDs, error) {
	var ids coordIDs
	err := h.st.DB.QueryRow(`SELECT id FROM projects WHERE code = ?`, coord.Project).Scan(&ids.projectID)
	if err != nil {
		return ids, fmt.Errorf("项目 code=%q 定位失败: %w", coord.Project, err)
	}
	err = h.st.DB.QueryRow(
		`SELECT id FROM columns WHERE project_id = ? AND code = ?`, ids.projectID, coord.Column,
	).Scan(&ids.columnID)
	if err != nil {
		return ids, fmt.Errorf("栏目 code=%q 定位失败: %w", coord.Column, err)
	}
	err = h.st.DB.QueryRow(
		`SELECT id FROM sessions WHERE project_id = ? AND column_id = ? AND name = ?`,
		ids.projectID, ids.columnID, coord.Session,
	).Scan(&ids.sessionID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		ids.sessionID = 0 // 未注册会话：对话位点缺行按 0（R4.2 读路径不落行）
	case err != nil:
		return ids, fmt.Errorf("会话 name=%q 定位失败: %w", coord.Session, err)
	}
	return ids, nil
}

// readPositions 双维度消费位点只读探测（R4.3 前置过滤）：信箱位点=consumer
// 角色（栏目+角色记账）、对话位点=chat:session:<id>（会话粒度隔离）；缺行=0
// （ConsumerPosition 纯读 COALESCE 口径）。解析/查询失败 fail-open 返回 0
// （位点过滤是防重复消费面——fail-open 只损失去重，不误吞新消息；基线机制
// 是积压主防面）。
func (h *HitHandler) readPositions(coord KeeperTarget) (mailbox, dialog int64) {
	ids, err := h.resolveCoordIDs(coord)
	if err != nil {
		h.logger.Warn("坐标 ID 解析失败——位点按 0 处理（fail-open）",
			"project", coord.Project, "column", coord.Column, "session", coord.Session, "err", err)
		return 0, 0
	}
	mailbox, err = h.st.ConsumerPosition(ids.columnID, coord.Role)
	if err != nil {
		h.logger.Warn("信箱位点探测失败——按 0 处理", "consumer", coord.Role, "err", err)
		mailbox = 0
	}
	dialog, err = h.st.ConsumerPosition(ids.columnID, store.DialogConsumer(ids.sessionID))
	if err != nil {
		h.logger.Warn("对话位点探测失败——按 0 处理",
			"consumer", store.DialogConsumer(ids.sessionID), "err", err)
		dialog = 0
	}
	return mailbox, dialog
}

// tombstonedSeqs 批量查撤回墓碑（R4.2 撤回识别：命中消息 seq 在
// recalled_messages 有墓碑=撤回命中）。IN 分块查询防变量上限。
func (h *HitHandler) tombstonedSeqs(seqs []int64) (map[int64]bool, error) {
	out := make(map[int64]bool)
	for start := 0; start < len(seqs); start += tombstoneChunk {
		end := start + tombstoneChunk
		if end > len(seqs) {
			end = len(seqs)
		}
		part := seqs[start:end]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, len(part))
		for i, s := range part {
			args[i] = s
		}
		rows, err := h.st.DB.Query(
			`SELECT message_seq FROM recalled_messages WHERE message_seq IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("墓碑查询失败: %w", err)
		}
		for rows.Next() {
			var seq int64
			if err := rows.Scan(&seq); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("墓碑行扫描失败: %w", err)
			}
			out[seq] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("墓碑行遍历失败: %w", err)
		}
		_ = rows.Close()
	}
	return out, nil
}
