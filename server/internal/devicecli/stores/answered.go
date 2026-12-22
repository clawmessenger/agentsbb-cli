package stores

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

const (
	AnsweredTurnMaxEntries   = 50
	AnsweredTurnMaxTextChars = 20000
)

// AnsweredTurn is the replayable artifact of one successfully completed turn.
type AnsweredTurn struct {
	At               int64  `json:"at"`
	StreamID         string `json:"streamId"`
	Seq              int    `json:"seq"`
	Text             string `json:"text"`
	RequesterID      string `json:"requesterId"`
	ConversationType int    `json:"conversationType"`
	ConversationID   string `json:"conversationId"`
}

type AnsweredTurnStoreOpts struct {
	Path         string
	MaxEntries   int
	FlushDelayMs int
}

type AnsweredTurnStore struct {
	path       string
	maxEntries int
	flushDelay time.Duration

	mu    sync.Mutex
	order []string
	table map[string]AnsweredTurn
	timer *time.Timer
}

func parseAnsweredTurn(raw json.RawMessage) (AnsweredTurn, bool) {
	var m map[string]interface{}
	if json.Unmarshal(raw, &m) != nil {
		return AnsweredTurn{}, false
	}
	at, okAt := m["at"].(float64)
	streamID, okStream := m["streamId"].(string)
	seq, okSeq := m["seq"].(float64)
	text, okText := m["text"].(string)
	requesterID, okRequester := m["requesterId"].(string)
	convType, okType := m["conversationType"].(float64)
	convID, okConv := m["conversationId"].(string)
	if !okAt || !okStream || !okSeq || !okText || !okRequester || !okType || !okConv {
		return AnsweredTurn{}, false
	}
	ct := int(convType)
	if ct != 1 && ct != 3 && ct != 4 {
		return AnsweredTurn{}, false
	}
	return AnsweredTurn{
		At: int64(at), StreamID: streamID, Seq: int(seq), Text: text,
		RequesterID: requesterID, ConversationType: ct, ConversationID: convID,
	}, true
}

func readAnsweredEntries(path string) []struct {
	ID   string
	Turn AnsweredTurn
} {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(data, &items) != nil {
		return nil
	}
	out := make([]struct {
		ID   string
		Turn AnsweredTurn
	}, 0, len(items))
	for _, item := range items {
		var pair []json.RawMessage
		if json.Unmarshal(item, &pair) != nil || len(pair) != 2 {
			continue
		}
		var id string
		if json.Unmarshal(pair[0], &id) != nil || id == "" {
			continue
		}
		turn, ok := parseAnsweredTurn(pair[1])
		if !ok {
			continue
		}
		out = append(out, struct {
			ID   string
			Turn AnsweredTurn
		}{ID: id, Turn: turn})
	}
	return out
}

func NewAnsweredTurnStore(opts AnsweredTurnStoreOpts) *AnsweredTurnStore {
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = AnsweredTurnMaxEntries
	}
	flushMs := opts.FlushDelayMs
	if flushMs <= 0 {
		flushMs = 1000
	}
	store := &AnsweredTurnStore{
		path: opts.Path, maxEntries: maxEntries, flushDelay: time.Duration(flushMs) * time.Millisecond,
		table: map[string]AnsweredTurn{},
	}
	for _, entry := range readAnsweredEntries(opts.Path) {
		if _, exists := store.table[entry.ID]; !exists {
			store.order = append(store.order, entry.ID)
		}
		store.table[entry.ID] = entry.Turn
	}
	for len(store.order) > store.maxEntries {
		oldest := store.order[0]
		store.order = store.order[1:]
		delete(store.table, oldest)
	}
	return store
}

func (s *AnsweredTurnStore) Get(requestID string) (AnsweredTurn, bool) {
	if requestID == "" {
		return AnsweredTurn{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn, ok := s.table[requestID]
	return turn, ok
}

func (s *AnsweredTurnStore) Remember(requestID string, turn AnsweredTurn) {
	if requestID == "" {
		return
	}
	runes := []rune(turn.Text)
	if len(runes) > AnsweredTurnMaxTextChars {
		turn.Text = string(runes[:AnsweredTurnMaxTextChars])
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.table[requestID]; exists {
		for i, id := range s.order {
			if id == requestID {
				s.order = append(s.order[:i], s.order[i+1:]...)
				break
			}
		}
	}
	s.table[requestID] = turn
	s.order = append(s.order, requestID)
	for len(s.order) > s.maxEntries {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.table, oldest)
	}
	if s.path != "" && s.timer == nil {
		var timer *time.Timer
		timer = time.AfterFunc(s.flushDelay, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.timer == timer {
				s.timer = nil
			}
			s.persistLocked()
		})
		s.timer = timer
	}
}

func (s *AnsweredTurnStore) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.persistLocked()
}

func (s *AnsweredTurnStore) Size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.order)
}

func (s *AnsweredTurnStore) persistLocked() {
	if s.path == "" {
		return
	}
	items := make([]json.RawMessage, 0, len(s.order))
	for _, id := range s.order {
		turn := s.table[id]
		turnData, err := json.Marshal(turn)
		if err != nil {
			continue
		}
		idData, err := json.Marshal(id)
		if err != nil {
			continue
		}
		item, err := json.Marshal([]json.RawMessage{idData, turnData})
		if err != nil {
			continue
		}
		items = append(items, item)
	}
	data, err := json.Marshal(items)
	if err != nil {
		return
	}
	_ = writeFileAtomic(s.path, data, 0o600)
}
