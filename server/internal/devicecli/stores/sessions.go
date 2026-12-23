package stores

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"sync"
)

// AgentSessionStore maps a conversation-shape key to the agent's native
// resumable session id.
type AgentSessionStore interface {
	Get(sessionKey string) (string, bool)
	Set(sessionKey, sessionID string)
	Clear(sessionKey string)
	Snapshot() map[string]string
}

func IsSessionID(value string) bool {
	if len(value) < 8 || len(value) > 200 {
		return false
	}
	first := value[0]
	if !((first >= 'A' && first <= 'Z') || (first >= 'a' && first <= 'z') || (first >= '0' && first <= '9')) {
		return false
	}
	for i := 1; i < len(value); i++ {
		b := value[i]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
			b == '.' || b == '_' || b == ':' || b == '-' {
			continue
		}
		return false
	}
	return true
}

// Codex CLI's `exec resume` reports stale or incompatible threads through the
// app-server RPC name (e.g. "thread/resume failed: paginated_threads is not
// supported yet (code -32601)"). Only resume failures that mean the saved
// thread cannot be reused qualify — transport errors must still surface so the
// user can retry without silently losing the conversation.
var staleSessionPattern = regexp.MustCompile("(?i)no rollout found|no conversation found|no saved session|no saved copy of session|session (id )?(.* )?not found|not found.*session id|unknown session|invalid session|session .* (does not exist|has expired)|thread/resume failed.*(not supported|unsupported|not found|no rollout|no conversation|no saved|unknown|invalid|does not exist|has expired)|paginated_threads")

func StaleSessionMessage(message string) bool {
	if message == "" {
		return false
	}
	return staleSessionPattern.MatchString(message)
}

func IsStaleSessionError(err error) bool {
	if err == nil {
		return false
	}
	return StaleSessionMessage(err.Error())
}

type MemoryAgentSessionStore struct {
	mu    sync.Mutex
	table map[string]string
}

func NewMemoryAgentSessionStore(initial map[string]string) *MemoryAgentSessionStore {
	table := map[string]string{}
	for key, value := range initial {
		if key != "" && IsSessionID(value) {
			table[key] = value
		}
	}
	return &MemoryAgentSessionStore{table: table}
}

func (s *MemoryAgentSessionStore) Get(sessionKey string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.table[sessionKey]
	return value, ok
}

func (s *MemoryAgentSessionStore) Set(sessionKey, sessionID string) {
	if sessionKey == "" || !IsSessionID(sessionID) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.table[sessionKey] = sessionID
}

func (s *MemoryAgentSessionStore) Clear(sessionKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.table, sessionKey)
}

func (s *MemoryAgentSessionStore) Snapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.table))
	for key, value := range s.table {
		out[key] = value
	}
	return out
}

type FileAgentSessionStore struct {
	path   string
	mu     sync.Mutex
	loaded bool
	table  map[string]string
}

func NewFileAgentSessionStore(path string) *FileAgentSessionStore {
	return &FileAgentSessionStore{path: path}
}

func (s *FileAgentSessionStore) loadLocked() map[string]string {
	if s.loaded {
		return s.table
	}
	s.table = map[string]string{}
	if data, err := os.ReadFile(s.path); err == nil {
		var parsed map[string]interface{}
		if json.Unmarshal(data, &parsed) == nil {
			for key, value := range parsed {
				if text, ok := value.(string); ok && IsSessionID(text) {
					s.table[key] = text
				}
			}
		}
	}
	s.loaded = true
	return s.table
}

func (s *FileAgentSessionStore) Get(sessionKey string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.loadLocked()[sessionKey]
	return value, ok
}

func (s *FileAgentSessionStore) Set(sessionKey, sessionID string) {
	if sessionKey == "" || !IsSessionID(sessionID) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	table := s.loadLocked()
	if table[sessionKey] == sessionID {
		return
	}
	table[sessionKey] = sessionID
	s.persistLocked(table)
}

func (s *FileAgentSessionStore) Clear(sessionKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	table := s.loadLocked()
	if _, ok := table[sessionKey]; !ok {
		return
	}
	delete(table, sessionKey)
	s.persistLocked(table)
}

func (s *FileAgentSessionStore) Snapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	table := s.loadLocked()
	out := make(map[string]string, len(table))
	for key, value := range table {
		out[key] = value
	}
	return out
}

func (s *FileAgentSessionStore) persistLocked(table map[string]string) {
	data, err := json.MarshalIndent(table, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(s.path, data, 0o600)
}

// ClearSessionsForConversation clears all venue keys ending with
// "-<conversationID>" (chatroom relay + formal discussion shapes together).
func ClearSessionsForConversation(store AgentSessionStore, conversationID string) int {
	suffix := "-" + conversationID
	cleared := 0
	for key := range store.Snapshot() {
		if strings.HasSuffix(key, suffix) {
			store.Clear(key)
			cleared++
		}
	}
	return cleared
}
