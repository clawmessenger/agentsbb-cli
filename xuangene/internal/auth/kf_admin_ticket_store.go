package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// KfAdminLoginTicketStore：双因子登录中继票据（spec §4.1.3）。
// Issue 后 5 分钟内可 Consume 一次；第二次 Consume 失败（一次性）。
type KfAdminLoginTicketStore interface {
	Issue(ctx context.Context, userID string) (string, error)
	Consume(ctx context.Context, ticket string) (string, error)
}

type memoryKfAdminTicket struct {
	userID    string
	expiresAt time.Time
}

type MemoryKfAdminLoginTicketStore struct {
	mu      sync.Mutex
	tickets map[string]memoryKfAdminTicket
}

func NewMemoryKfAdminLoginTicketStore() *MemoryKfAdminLoginTicketStore {
	return &MemoryKfAdminLoginTicketStore{tickets: map[string]memoryKfAdminTicket{}}
}

func (s *MemoryKfAdminLoginTicketStore) Issue(ctx context.Context, userID string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate ticket: %w", err)
	}
	ticket := hex.EncodeToString(b)
	s.mu.Lock()
	now := time.Now()
	for k, t := range s.tickets {
		if now.After(t.expiresAt) {
			delete(s.tickets, k)
		}
	}
	s.tickets[ticket] = memoryKfAdminTicket{userID: userID, expiresAt: now.Add(KfAdminTicketTTL)}
	s.mu.Unlock()
	return ticket, nil
}

func (s *MemoryKfAdminLoginTicketStore) Consume(ctx context.Context, ticket string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[ticket]
	if !ok || time.Now().After(t.expiresAt) {
		delete(s.tickets, ticket)
		return "", fmt.Errorf("invalid or expired ticket")
	}
	delete(s.tickets, ticket) // 一次性
	return t.userID, nil
}
