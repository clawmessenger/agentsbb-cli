package auth

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// KfDisabledUserStore：kf_user_disabled 的进程内快照（三期·用户停用）。
// 被 auth.Auth 中间件每请求调用（硬约束2）：email lookup 需要 JOIN "user"，
// 禁止每请求查 DB——一次性全量 SELECT 成 byID/byEmail 双 map，refresh 重建。
// 60s TTL 兜底 + disable/enable/delete 写操作即时 Invalidate（硬约束1：
// store 单例同时注入 KfAdminAuth 中间件、kf-admin handler 与
// SetDisabledUserLookups，写后失效对产品站拦截即时生效）。
//
// shortcut: 多副本部署时其他副本最多滞后 TTL——当前自托管为单副本形态，
// 待多副本部署时改为 LISTEN/NOTIFY 或缩短 TTL。
type KfDisabledUserStore struct {
	pool *pgxpool.Pool
	ttl  time.Duration

	mu       sync.RWMutex
	byID     map[string]struct{}
	byEmail  map[string]struct{}
	loadedAt time.Time

	loads atomic.Int64 // 测试观测：快照加载次数（硬约束2 断言用）
}

func NewKfDisabledUserStore(pool *pgxpool.Pool) *KfDisabledUserStore {
	return &KfDisabledUserStore{pool: pool, ttl: 60 * time.Second}
}

// Loads 返回快照自创建以来的加载次数（仅测试断言用）。
func (s *KfDisabledUserStore) Loads() int64 { return s.loads.Load() }

// Invalidate 写操作后调用：清快照+时间戳，下一次查询强制重载。
// （只清 loadedAt 不够——读路径 `ok || fresh` 会短路命中残留旧 map，
// 失效后仍返回旧判定，恰好违背硬约束1。）
func (s *KfDisabledUserStore) Invalidate() {
	s.mu.Lock()
	s.byID = map[string]struct{}{}
	s.byEmail = map[string]struct{}{}
	s.loadedAt = time.Time{}
	s.mu.Unlock()
}

func (s *KfDisabledUserStore) IsDisabledID(userID string) bool {
	userID = strings.ToLower(strings.TrimSpace(userID))
	if userID == "" {
		return false
	}
	s.mu.RLock()
	_, ok := s.byID[userID]
	fresh := time.Since(s.loadedAt) < s.ttl
	s.mu.RUnlock()
	if ok || fresh {
		return ok
	}
	s.refresh(context.Background())
	s.mu.RLock()
	_, ok = s.byID[userID]
	s.mu.RUnlock()
	return ok
}

func (s *KfDisabledUserStore) IsDisabledEmail(email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false
	}
	s.mu.RLock()
	_, ok := s.byEmail[email]
	fresh := time.Since(s.loadedAt) < s.ttl
	s.mu.RUnlock()
	if ok || fresh {
		return ok
	}
	s.refresh(context.Background())
	s.mu.RLock()
	_, ok = s.byEmail[email]
	s.mu.RUnlock()
	return ok
}

// refresh 全量重建双 map（量级=停用用户数，预期极小）。
// DB 失败时保留旧快照（fail-open 到上一次已知状态），下次调用重试。
func (s *KfDisabledUserStore) refresh(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.loadedAt) < s.ttl {
		return // 双检：并发调用只放一个进 DB
	}
	rows, err := s.pool.Query(ctx,
		`SELECT d.user_id::text, lower(u.email) FROM kf_user_disabled d JOIN "user" u ON u.id = d.user_id`)
	if err != nil {
		return // 保留旧快照
	}
	defer rows.Close()
	byID := make(map[string]struct{})
	byEmail := make(map[string]struct{})
	for rows.Next() {
		var id, email string
		if err := rows.Scan(&id, &email); err != nil {
			return
		}
		byID[strings.ToLower(id)] = struct{}{}
		byEmail[email] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return
	}
	s.byID, s.byEmail, s.loadedAt = byID, byEmail, time.Now()
	s.loads.Add(1)
}
