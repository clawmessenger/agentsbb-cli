package stores

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"unicode"
)

// UserModelStore keeps a per-user explicit model route. A missing value means
// follow the node/device default.
type UserModelStore interface {
	Get(userID string) (string, bool)
	Set(userID, route string)
	Snapshot() map[string]string
}

type MemoryUserModelStore struct {
	mu    sync.Mutex
	table map[string]string
}

func NewMemoryUserModelStore(initial map[string]string) *MemoryUserModelStore {
	table := make(map[string]string, len(initial))
	for key, value := range initial {
		if strings.TrimSpace(value) != "" {
			table[key] = strings.TrimSpace(value)
		}
	}
	return &MemoryUserModelStore{table: table}
}

func (s *MemoryUserModelStore) Get(userID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.table[userID]
	return value, ok
}

func (s *MemoryUserModelStore) Set(userID, route string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	trimmed := strings.TrimSpace(route)
	if trimmed == "" {
		delete(s.table, userID)
		return
	}
	s.table[userID] = trimmed
}

func (s *MemoryUserModelStore) Snapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.table))
	for key, value := range s.table {
		out[key] = value
	}
	return out
}

type FileUserModelStore struct {
	path   string
	mu     sync.Mutex
	loaded bool
	table  map[string]string
}

func NewFileUserModelStore(path string) *FileUserModelStore {
	return &FileUserModelStore{path: path}
}

func (s *FileUserModelStore) loadLocked() map[string]string {
	if s.loaded {
		return s.table
	}
	s.table = map[string]string{}
	if data, err := os.ReadFile(s.path); err == nil {
		var parsed map[string]interface{}
		if json.Unmarshal(data, &parsed) == nil {
			for key, value := range parsed {
				if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
					s.table[key] = strings.TrimSpace(text)
				}
			}
		}
	}
	s.loaded = true
	return s.table
}

func (s *FileUserModelStore) Get(userID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.loadLocked()[userID]
	return value, ok
}

func (s *FileUserModelStore) Set(userID, route string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	table := s.loadLocked()
	trimmed := strings.TrimSpace(route)
	if trimmed == "" {
		delete(table, userID)
	} else {
		table[userID] = trimmed
	}
	s.persistLocked(table)
}

func (s *FileUserModelStore) Snapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	table := s.loadLocked()
	out := make(map[string]string, len(table))
	for key, value := range table {
		out[key] = value
	}
	return out
}

func (s *FileUserModelStore) persistLocked(table map[string]string) {
	data, err := json.MarshalIndent(table, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(s.path, data, 0o600)
}

// AgentDefaultModelStore keeps the owner-configured default chat model for
// this agent. A missing value means use the agent CLI's own configuration.
type AgentDefaultModelStore interface {
	Get() (string, bool)
	Set(route string)
}

type MemoryAgentDefaultModelStore struct {
	mu    sync.Mutex
	value string
}

func NewMemoryAgentDefaultModelStore(initial string) *MemoryAgentDefaultModelStore {
	store := &MemoryAgentDefaultModelStore{}
	store.Set(initial)
	return store
}

func (s *MemoryAgentDefaultModelStore) Get() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.value != ""
}

func (s *MemoryAgentDefaultModelStore) Set(route string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	trimmed := strings.TrimSpace(route)
	if trimmed == "" || !IsModelRoute(trimmed) {
		s.value = ""
		return
	}
	s.value = trimmed
}

type FileAgentDefaultModelStore struct {
	path   string
	mu     sync.Mutex
	loaded bool
	value  string
}

func NewFileAgentDefaultModelStore(path string) *FileAgentDefaultModelStore {
	return &FileAgentDefaultModelStore{path: path}
}

func (s *FileAgentDefaultModelStore) loadLocked() string {
	if s.loaded {
		return s.value
	}
	s.loaded = true
	s.value = ""
	if data, err := os.ReadFile(s.path); err == nil {
		var parsed map[string]interface{}
		if json.Unmarshal(data, &parsed) == nil {
			if model, ok := parsed["model"].(string); ok && IsModelRoute(model) {
				s.value = model
			}
		}
	}
	return s.value
}

func (s *FileAgentDefaultModelStore) Get() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value := s.loadLocked()
	return value, value != ""
}

func (s *FileAgentDefaultModelStore) Set(route string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	trimmed := strings.TrimSpace(route)
	if trimmed != "" && IsModelRoute(trimmed) {
		s.value = trimmed
	} else {
		s.value = ""
	}
	s.loaded = true
	payload := map[string]string{}
	if s.value != "" {
		payload["model"] = s.value
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	_ = writeFileAtomic(s.path, data, 0o600)
}

// IsModelRoute accepts provider/model: non-empty, no whitespace, exactly one
// slash, length 3..256.
func IsModelRoute(value string) bool {
	if len(value) < 3 || len(value) > 256 {
		return false
	}
	if strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return false
	}
	parts := strings.Split(value, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}

// ResolveTurnModel applies the user-visible priority:
// explicit turn model > device default > run --model > agent CLI default.
func ResolveTurnModel(explicit, deviceDefault, runModel string) string {
	if explicit != "" {
		return explicit
	}
	if deviceDefault != "" {
		return deviceDefault
	}
	return runModel
}
