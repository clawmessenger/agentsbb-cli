package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// RedisKfAdminLoginTicketStore：多节点部署用（LUA GET+DEL 原子保证一次性；
// 不用 GetDel——该命令要求 Redis 6.2+，老版本部署会报 unknown command）。
type RedisKfAdminLoginTicketStore struct {
	rdb redis.UniversalClient
}

// consumeTicketScript：原子取走并删除（一次性）。Redis 单线程执行 LUA，
// GET+DEL 不可被打断；key 不存在时返回 nil（redis.Nil）。
var consumeTicketScript = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if v then redis.call('DEL', KEYS[1]) end
return v
`)

func NewRedisKfAdminLoginTicketStore(rdb redis.UniversalClient) *RedisKfAdminLoginTicketStore {
	return &RedisKfAdminLoginTicketStore{rdb: rdb}
}

func (s *RedisKfAdminLoginTicketStore) Issue(ctx context.Context, userID string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate ticket: %w", err)
	}
	ticket := hex.EncodeToString(b)
	if err := s.rdb.Set(ctx, "kf_admin_ticket:"+ticket, userID, KfAdminTicketTTL).Err(); err != nil {
		return "", fmt.Errorf("store ticket: %w", err)
	}
	return ticket, nil
}

func (s *RedisKfAdminLoginTicketStore) Consume(ctx context.Context, ticket string) (string, error) {
	userID, err := consumeTicketScript.Run(ctx, s.rdb, []string{"kf_admin_ticket:" + ticket}).Text()
	if err != nil {
		return "", fmt.Errorf("invalid or expired ticket")
	}
	return userID, nil
}
