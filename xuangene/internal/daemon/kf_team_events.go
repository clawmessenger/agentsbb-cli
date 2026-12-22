package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/xuangene/xuangene/server/internal/cli"
	"github.com/xuangene/xuangene/server/internal/rchub"
)

const (
	kfTeamEventsTokenFileName = "team-events.token"
	kfTeamEventsMaxWaitMS     = 10000
	kfTeamEventsDedupMax      = 1024
	kfTeamEventsDedupTTL      = 10 * time.Minute
	kfTeamEventsPendingMax    = 200
	kfTeamEventsPendingTTL    = 10 * time.Minute
	kfTeamEventsBusyRetryMS   = 2000
)

// KfTeamEventsStatus is the additive team_events object on daemon /health and
// `daemon status --output json` (contract §2.4).
type KfTeamEventsStatus struct {
	Enabled   bool   `json:"enabled"`
	URL       string `json:"url"`
	TokenFile string `json:"token_file"`
}

// kfTaskDeliveryItem mirrors the frozen server delivery item (contract §2.3 C).
type kfTaskDeliveryItem struct {
	MessageID   string `json:"messageId"`
	WorkspaceID string `json:"workspaceId"`
	LeaseToken  string `json:"leaseToken"`
	TaskID      string `json:"taskId"`
	SessionID   string `json:"sessionId"`
	Directory   string `json:"directory"`
	AgentID     string `json:"agentId"`
	AgentName   string `json:"agentName"`
	InjectText  string `json:"injectText"`
	CreatedAt   string `json:"createdAt"`
}

type kfPendingWake struct {
	messageID string
	when      time.Time
}

type kfTeamEvents struct {
	daemonID  string
	token     string
	tokenFile string
	baseURL   string

	mu          sync.Mutex
	cursorBase  string
	cursorSeq   int64
	active      bool
	pending     map[string]kfPendingWake
	dedup       map[string]time.Time
	wakeCh      chan struct{}
	claimFn     func(ctx context.Context, messageID string) ([]kfTaskDeliveryItem, error)
	now         func() time.Time
	logf        func(format string, args ...any)
	droppedWake int64
	badEnvelope int64
}

func newKfTeamEvents(daemonID, token, tokenFile, baseURL string) *kfTeamEvents {
	return &kfTeamEvents{
		daemonID:   daemonID,
		token:      token,
		tokenFile:  tokenFile,
		baseURL:    baseURL,
		cursorBase: kfNewTeamEventsCursor(),
		pending:    make(map[string]kfPendingWake),
		dedup:      make(map[string]time.Time),
		wakeCh:     make(chan struct{}, 1),
		now:        time.Now,
		logf:       func(string, ...any) {},
		claimFn:    func(context.Context, string) ([]kfTaskDeliveryItem, error) { return nil, nil },
	}
}

func kfNewTeamEventsCursor() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

func kfParseTeamEventsToken(content string) (string, bool) {
	tok := strings.TrimSuffix(content, "\n")
	tok = strings.TrimSuffix(tok, "\r")
	if len(tok) < 32 || strings.TrimSpace(tok) != tok || strings.ContainsAny(tok, " \t\r\n") {
		return "", false
	}
	return tok, true
}

// kfLoadOrCreateTeamEventsToken reuses an existing valid token or writes a new
// 0600 token file before the daemon starts serving HTTP.
func kfLoadOrCreateTeamEventsToken(path string) (string, error) {
	if data, err := os.ReadFile(path); err == nil {
		if tok, ok := kfParseTeamEventsToken(string(data)); ok {
			_ = os.Chmod(path, 0o600)
			return tok, nil
		}
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	if err := os.WriteFile(tmp, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmp, path); err2 != nil {
			_ = os.Remove(tmp)
			return "", err2
		}
	}
	_ = os.Chmod(path, 0o600)
	return tok, nil
}

func (d *Daemon) startTeamEvents(ctx context.Context, healthPort int) {
	_ = ctx
	enabled := os.Getenv("XUANGENE_TEAM_EVENTS") == "1"
	if !enabled {
		if cfg, err := cli.LoadCLIConfigForProfile(d.cfg.Profile); err == nil && cfg.TeamEvents != nil && cfg.TeamEvents.Enabled {
			enabled = true
		}
	}
	if !enabled {
		return
	}
	dir, err := cli.ProfileDir(d.cfg.Profile)
	if err != nil {
		d.logger.Warn("team events endpoint disabled: resolve profile dir", "error", err)
		return
	}
	tokenPath := filepath.Join(dir, kfTeamEventsTokenFileName)
	token, err := kfLoadOrCreateTeamEventsToken(tokenPath)
	if err != nil {
		d.logger.Warn("team events endpoint disabled: token file", "error", err)
		return
	}
	port := healthPort
	if port <= 0 {
		port = d.cfg.HealthPort
	}
	e := newKfTeamEvents(d.cfg.DaemonID, token, tokenPath, fmt.Sprintf("http://127.0.0.1:%d", port))
	e.claimFn = d.kfClaimTeamDeliveries
	e.logf = func(format string, args ...any) {
		d.logger.Warn(fmt.Sprintf(format, args...))
	}
	d.teamEvents = e
	d.logger.Info("team events endpoint enabled", "url", e.baseURL, "token_file", tokenPath)
}

func (d *Daemon) kfClaimTeamDeliveries(ctx context.Context, messageID string) ([]kfTaskDeliveryItem, error) {
	q := url.Values{}
	q.Set("daemon_id", d.cfg.DaemonID)
	if messageID != "" {
		q.Set("message_id", messageID)
	}
	var resp struct {
		Deliveries []kfTaskDeliveryItem `json:"deliveries"`
	}
	if err := d.client.postJSON(ctx, "/api/kf/task-deliveries/claim?"+q.Encode(), map[string]any{}, &resp); err != nil {
		return nil, err
	}
	return resp.Deliveries, nil
}

func (d *Daemon) kfTeamEventsStatus() *KfTeamEventsStatus {
	if d == nil || d.teamEvents == nil {
		return nil
	}
	return &KfTeamEventsStatus{Enabled: true, URL: d.teamEvents.baseURL, TokenFile: d.teamEvents.tokenFile}
}

func (d *Daemon) kfTeamEventsHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.teamEvents == nil {
			http.NotFound(w, r)
			return
		}
		d.teamEvents.ServeHTTP(w, r)
	}
}

func (e *kfTeamEvents) handleMessage(msg rchub.MessageData) {
	if e == nil {
		return
	}
	if msg.ObjectName != rchub.ObjectNameTeam {
		return
	}
	env, err := rchub.ParseTeamEnvelopeContent(msg.Content)
	if err != nil {
		e.mu.Lock()
		e.badEnvelope++
		e.mu.Unlock()
		e.logf("team envelope rejected: %v", err)
		return
	}
	if !env.TargetsDaemon(e.daemonID) {
		return
	}
	if msg.MessageUID == "" {
		e.mu.Lock()
		e.droppedWake++
		e.mu.Unlock()
		e.logf("team message missing messageUId; wake dropped")
		return
	}
	now := e.now()
	e.mu.Lock()
	e.pruneDedupLocked(now)
	mKey, uKey := "m:"+env.MessageID, "u:"+msg.MessageUID
	if _, ok := e.dedup[mKey]; ok {
		e.mu.Unlock()
		return
	}
	if _, ok := e.dedup[uKey]; ok {
		e.mu.Unlock()
		return
	}
	e.addDedupLocked(mKey, now)
	e.addDedupLocked(uKey, now)
	e.prunePendingLocked(now)
	if _, ok := e.pending[env.MessageID]; ok {
		e.mu.Unlock()
		return
	}
	if len(e.pending) >= kfTeamEventsPendingMax {
		var oldest string
		var oldestAt time.Time
		for id, w := range e.pending {
			if oldest == "" || w.when.Before(oldestAt) {
				oldest, oldestAt = id, w.when
			}
		}
		if oldest != "" {
			delete(e.pending, oldest)
			e.droppedWake++
			e.logf("team pendingWake full; dropped oldest messageId=%s", oldest)
		}
	}
	e.pending[env.MessageID] = kfPendingWake{messageID: env.MessageID, when: now}
	e.mu.Unlock()
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *kfTeamEvents) pruneDedupLocked(now time.Time) {
	for k, at := range e.dedup {
		if now.Sub(at) > kfTeamEventsDedupTTL {
			delete(e.dedup, k)
		}
	}
	for len(e.dedup) >= kfTeamEventsDedupMax {
		var oldestKey string
		var oldestAt time.Time
		for k, at := range e.dedup {
			if oldestKey == "" || at.Before(oldestAt) {
				oldestKey, oldestAt = k, at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(e.dedup, oldestKey)
	}
}

func (e *kfTeamEvents) addDedupLocked(key string, now time.Time) {
	for len(e.dedup) >= kfTeamEventsDedupMax {
		var oldestKey string
		var oldestAt time.Time
		for k, at := range e.dedup {
			if oldestKey == "" || at.Before(oldestAt) {
				oldestKey, oldestAt = k, at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(e.dedup, oldestKey)
	}
	e.dedup[key] = now
}

func (e *kfTeamEvents) prunePendingLocked(now time.Time) {
	for id, w := range e.pending {
		if now.Sub(w.when) > kfTeamEventsPendingTTL {
			delete(e.pending, id)
		}
	}
}

func (e *kfTeamEvents) currentCursorLocked() string {
	return fmt.Sprintf("%s-%d", e.cursorBase, e.cursorSeq)
}

type kfTeamEventsResponse struct {
	Cursor string               `json:"cursor"`
	Events []kfTaskDeliveryItem `json:"events"`
}

func kfWriteTeamEventsJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (e *kfTeamEvents) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Scheme, "http") || !strings.EqualFold(u.Host, r.Host) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	const bearer = "Bearer "
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, bearer) ||
		subtle.ConstantTimeCompare([]byte(auth[len(bearer):]), []byte(e.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	waitMS := kfTeamEventsMaxWaitMS
	if raw := r.URL.Query().Get("wait"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			waitMS = n
		}
	}
	if waitMS < 0 {
		waitMS = 0
	}
	if waitMS > kfTeamEventsMaxWaitMS {
		waitMS = kfTeamEventsMaxWaitMS
	}

	e.mu.Lock()
	current := e.currentCursorLocked()
	e.mu.Unlock()
	if r.URL.Query().Get("after") != current {
		kfWriteTeamEventsJSON(w, http.StatusOK, kfTeamEventsResponse{Cursor: current, Events: []kfTaskDeliveryItem{}})
		return
	}
	if waitMS == 0 {
		kfWriteTeamEventsJSON(w, http.StatusOK, kfTeamEventsResponse{Cursor: current, Events: []kfTaskDeliveryItem{}})
		return
	}

	e.mu.Lock()
	if e.active {
		e.mu.Unlock()
		w.Header().Set("Retry-After", strconv.Itoa(kfTeamEventsBusyRetryMS/1000))
		kfWriteTeamEventsJSON(w, http.StatusTooManyRequests, map[string]any{
			"code":           "busy",
			"retry_after_ms": kfTeamEventsBusyRetryMS,
		})
		return
	}
	e.active = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.active = false
		e.mu.Unlock()
	}()

	deadline := time.Now().Add(time.Duration(waitMS) * time.Millisecond)
	backoff := 200 * time.Millisecond
	for {
		if r.Context().Err() != nil {
			return
		}
		now := e.now()
		e.mu.Lock()
		e.prunePendingLocked(now)
		var wake *kfPendingWake
		for _, p := range e.pending {
			if wake == nil || p.when.Before(wake.when) {
				cp := p
				wake = &cp
			}
		}
		e.mu.Unlock()

		if wake == nil {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				e.mu.Lock()
				c := e.currentCursorLocked()
				e.mu.Unlock()
				kfWriteTeamEventsJSON(w, http.StatusOK, kfTeamEventsResponse{Cursor: c, Events: []kfTaskDeliveryItem{}})
				return
			}
			timer := time.NewTimer(remaining)
			select {
			case <-timer.C:
				e.mu.Lock()
				c := e.currentCursorLocked()
				e.mu.Unlock()
				kfWriteTeamEventsJSON(w, http.StatusOK, kfTeamEventsResponse{Cursor: c, Events: []kfTaskDeliveryItem{}})
				return
			case <-e.wakeCh:
				timer.Stop()
				continue
			case <-r.Context().Done():
				timer.Stop()
				return
			}
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			e.mu.Lock()
			c := e.currentCursorLocked()
			e.mu.Unlock()
			kfWriteTeamEventsJSON(w, http.StatusOK, kfTeamEventsResponse{Cursor: c, Events: []kfTaskDeliveryItem{}})
			return
		}
		claimCtx, cancel := context.WithTimeout(r.Context(), remaining)
		msgArg := ""
		if _, err := uuid.Parse(wake.messageID); err == nil {
			msgArg = wake.messageID
		}
		deliveries, err := e.claimFn(claimCtx, msgArg)
		cancel()
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			e.logf("team events claim failed: %v", err)
		} else if len(deliveries) > 0 {
			e.mu.Lock()
			for _, d := range deliveries {
				delete(e.pending, d.MessageID)
			}
			e.cursorSeq++
			cursor := e.currentCursorLocked()
			e.mu.Unlock()
			kfWriteTeamEventsJSON(w, http.StatusOK, kfTeamEventsResponse{Cursor: cursor, Events: deliveries})
			return
		}

		delay := backoff
		if backoff < 2*time.Second {
			backoff *= 2
			if backoff > 2*time.Second {
				backoff = 2 * time.Second
			}
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			e.mu.Lock()
			c := e.currentCursorLocked()
			e.mu.Unlock()
			kfWriteTeamEventsJSON(w, http.StatusOK, kfTeamEventsResponse{Cursor: c, Events: []kfTaskDeliveryItem{}})
			return
		}
		if delay > remaining {
			delay = remaining
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-e.wakeCh:
			timer.Stop()
			backoff = 200 * time.Millisecond
		case <-r.Context().Done():
			timer.Stop()
			return
		}
	}
}
