package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xuangene/xuangene/server/internal/rchub"
)

func kfTeamTestEnvelope(t *testing.T, messageID, target string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"kind":           "team",
		"v":              1,
		"targetDaemonId": target,
		"workspaceId":    "ws-1",
		"runId":          "run-1",
		"targetAgentId":  "agent-1",
		"messageId":      messageID,
		"sentAt":         "2026-12-22T12:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func kfTeamTestReq(method, target, token, remote, host string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = remote
	req.Host = host
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestKfTeamEventsTokenFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "team-events.token")
	tok, err := kfLoadOrCreateTeamEventsToken(path)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if len(tok) < 32 {
		t.Fatalf("token len = %d, want >= 32", len(tok))
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("token file mode = %o, want 0600", info.Mode().Perm())
		}
	}
	again, err := kfLoadOrCreateTeamEventsToken(path)
	if err != nil || again != tok {
		t.Fatalf("reuse token = %q, %v; want %q", again, err, tok)
	}
	// Trailing newline accepted; internal whitespace / short tokens rejected.
	if got, ok := kfParseTeamEventsToken(strings.Repeat("a", 32) + "\n"); !ok || got != strings.Repeat("a", 32) {
		t.Fatalf("trailing newline token rejected: %q %v", got, ok)
	}
	if _, ok := kfParseTeamEventsToken(strings.Repeat("a", 31)); ok {
		t.Fatal("short token must be rejected")
	}
	if _, ok := kfParseTeamEventsToken(strings.Repeat("a", 20) + " " + strings.Repeat("b", 20)); ok {
		t.Fatal("whitespace token must be rejected")
	}
	// Invalid existing content is replaced by a valid token.
	if err := os.WriteFile(path, []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rotated, err := kfLoadOrCreateTeamEventsToken(path)
	if err != nil || len(rotated) < 32 || rotated == tok {
		t.Fatalf("rotate invalid token = %q, %v", rotated, err)
	}
}

func TestKfTeamEventsCursorPendingAndOldServerAllDeliveries(t *testing.T) {
	tok := strings.Repeat("t", 40)
	e := newKfTeamEvents("daemon-1", tok, "/tmp/team-events.token", "http://127.0.0.1:19514")
	msgID := "11111111-1111-4111-8111-111111111111"
	otherID := "22222222-2222-4222-8222-222222222222"
	var calls atomic.Int32
	var gotFilter atomic.Value
	e.claimFn = func(ctx context.Context, messageID string) ([]kfTaskDeliveryItem, error) {
		calls.Add(1)
		gotFilter.Store(messageID)
		// Simulate an old server returning all due deliveries (two items).
		item := func(id string) kfTaskDeliveryItem {
			return kfTaskDeliveryItem{
				MessageID: id, WorkspaceID: "ws-1", LeaseToken: "lease-" + id,
				TaskID: "task-1", SessionID: "session-1", Directory: "/tmp/work",
				AgentID: "agent-1", AgentName: "Agent", InjectText: "hello",
				CreatedAt: "2026-12-22T12:00:00Z",
			}
		}
		return []kfTaskDeliveryItem{item(msgID), item(otherID)}, nil
	}
	e.handleMessage(rchub.MessageData{ObjectName: rchub.ObjectNameTeam, MessageUID: "uid-1", Content: kfTeamTestEnvelope(t, msgID, "daemon-1")})

	h := http.HandlerFunc(e.ServeHTTP)
	// Initial after="" returns empty events + current cursor, without claiming.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, kfTeamTestReq(http.MethodGet, "/kf/team/events", tok, "127.0.0.1:50000", "127.0.0.1:19514"))
	if rec.Code != http.StatusOK {
		t.Fatalf("initial status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	var first kfTeamEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 0 || first.Cursor == "" || calls.Load() != 0 {
		t.Fatalf("initial = %+v calls=%d, want empty + cursor and no claim", first, calls.Load())
	}

	// Active poll with current cursor claims pending wake and returns every item.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, kfTeamTestReq(http.MethodGet, "/kf/team/events?after="+first.Cursor+"&wait=500", tok, "127.0.0.1:50000", "127.0.0.1:19514"))
	if rec.Code != http.StatusOK {
		t.Fatalf("active status = %d body=%s", rec.Code, rec.Body.String())
	}
	var second kfTeamEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Events) != 2 || second.Cursor == first.Cursor || calls.Load() != 1 {
		t.Fatalf("active = %+v calls=%d, want 2 deliveries + new cursor", second, calls.Load())
	}
	if got, _ := gotFilter.Load().(string); got != msgID {
		t.Fatalf("claim message_id filter = %q, want %q", got, msgID)
	}
	if second.Events[0].WorkspaceID != "ws-1" || second.Events[0].LeaseToken != "lease-"+msgID || second.Events[1].LeaseToken != "lease-"+otherID {
		t.Fatalf("events lost per-item fields: %+v", second.Events)
	}

	// Unknown/old cursor after advancing returns empty current cursor (no replay).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, kfTeamTestReq(http.MethodGet, "/kf/team/events?after="+first.Cursor+"&wait=0", tok, "127.0.0.1:50000", "127.0.0.1:19514"))
	var third kfTeamEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &third); err != nil {
		t.Fatal(err)
	}
	if len(third.Events) != 0 || third.Cursor != second.Cursor {
		t.Fatalf("stale cursor = %+v, want empty + current %q", third, second.Cursor)
	}

	// Timeout with current cursor returns empty events and the same cursor.
	rec = httptest.NewRecorder()
	req := kfTeamTestReq(http.MethodGet, "/kf/team/events?after="+second.Cursor+"&wait=60", tok, "127.0.0.1:50000", "127.0.0.1:19514")
	h.ServeHTTP(rec, req)
	var fourth kfTeamEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &fourth); err != nil {
		t.Fatal(err)
	}
	if len(fourth.Events) != 0 || fourth.Cursor != second.Cursor {
		t.Fatalf("timeout = %+v, want empty + same cursor %q", fourth, second.Cursor)
	}
}

func TestKfTeamEventsSecurityAndBusy(t *testing.T) {
	tok := strings.Repeat("s", 40)
	e := newKfTeamEvents("daemon-1", tok, "/tmp/team-events.token", "http://127.0.0.1:19514")
	h := http.HandlerFunc(e.ServeHTTP)
	host := "127.0.0.1:19514"

	check := func(name string, req *http.Request, want int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s status = %d, want %d (body=%s)", name, rec.Code, want, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s must not emit CORS headers", name)
		}
		return rec
	}
	req := kfTeamTestReq(http.MethodGet, "/kf/team/events", tok, "10.0.0.1:50000", host)
	check("non-loopback peer", req, http.StatusForbidden)
	req = kfTeamTestReq(http.MethodGet, "/kf/team/events", tok, "127.0.0.1:50000", host)
	req.Header.Set("Origin", "http://evil.example")
	check("cross-origin", req, http.StatusForbidden)
	req = kfTeamTestReq(http.MethodGet, "/kf/team/events", tok, "127.0.0.1:50000", host)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	check("sec-fetch-site", req, http.StatusForbidden)
	check("missing bearer", kfTeamTestReq(http.MethodGet, "/kf/team/events", "", "127.0.0.1:50000", host), http.StatusUnauthorized)
	check("wrong bearer", kfTeamTestReq(http.MethodGet, "/kf/team/events", strings.Repeat("x", 40), "127.0.0.1:50000", host), http.StatusUnauthorized)
	req = kfTeamTestReq(http.MethodGet, "/kf/team/events", tok, "127.0.0.1:50000", host)
	req.Header.Set("Origin", "http://"+host)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := check("same-origin", req, http.StatusOK)

	var initial kfTeamEventsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &initial); err != nil {
		t.Fatal(err)
	}

	// First active long poll blocks; second concurrent active long poll is busy 429.
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	done1 := make(chan struct{})
	go func() {
		r := kfTeamTestReq(http.MethodGet, "/kf/team/events?after="+initial.Cursor+"&wait=2000", tok, "127.0.0.1:50000", host).WithContext(ctx1)
		h.ServeHTTP(httptest.NewRecorder(), r)
		close(done1)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		e.mu.Lock()
		active := e.active
		e.mu.Unlock()
		if active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first long poll did not become active")
		}
		time.Sleep(5 * time.Millisecond)
	}
	rec = check("busy", kfTeamTestReq(http.MethodGet, "/kf/team/events?after="+initial.Cursor+"&wait=2000", tok, "127.0.0.1:50000", host), http.StatusTooManyRequests)
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("busy response missing Retry-After header")
	}
	var busy map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &busy); err != nil {
		t.Fatal(err)
	}
	if busy["code"] != "busy" || busy["retry_after_ms"] != float64(2000) {
		t.Fatalf("busy body = %v", busy)
	}
	cancel1()
	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("first long poll did not stop after cancel")
	}
}

func TestKfTeamEventsMessageFilteringAndDedup(t *testing.T) {
	tok := strings.Repeat("d", 40)
	e := newKfTeamEvents("daemon-1", tok, "/tmp/team-events.token", "http://127.0.0.1:19514")
	msgID := "33333333-3333-4333-8333-333333333333"
	env := kfTeamTestEnvelope(t, msgID, "daemon-1")
	// Wrong object name, wrong daemon, missing uid, malformed envelope, duplicate.
	e.handleMessage(rchub.MessageData{ObjectName: "RC:TxtMsg", MessageUID: "u0", Content: env})
	e.handleMessage(rchub.MessageData{ObjectName: rchub.ObjectNameTeam, MessageUID: "u0", Content: kfTeamTestEnvelope(t, msgID, "other-daemon")})
	e.handleMessage(rchub.MessageData{ObjectName: rchub.ObjectNameTeam, MessageUID: "", Content: env})
	e.handleMessage(rchub.MessageData{ObjectName: rchub.ObjectNameTeam, MessageUID: "u1", Content: "not json"})
	e.handleMessage(rchub.MessageData{ObjectName: rchub.ObjectNameTeam, MessageUID: "u1", Content: env})
	e.handleMessage(rchub.MessageData{ObjectName: rchub.ObjectNameTeam, MessageUID: "u2", Content: env})
	e.mu.Lock()
	pending := len(e.pending)
	bad := e.badEnvelope
	dropped := e.droppedWake
	e.mu.Unlock()
	if pending != 1 || bad != 1 || dropped != 1 {
		t.Fatalf("pending=%d bad=%d dropped=%d, want 1/1/1", pending, bad, dropped)
	}
}

func TestKfHealthTeamEventsStatus(t *testing.T) {
	d := &Daemon{
		cfg:        Config{DaemonID: "daemon-test", ServerBaseURL: "http://localhost:8080"},
		workspaces: map[string]*workspaceState{},
		logger:     slog.Default(),
	}
	read := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		d.healthHandler(time.Now()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
		var raw map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if _, ok := read()["team_events"]; ok {
		t.Fatal("disabled team_events must be omitted from /health")
	}
	d.teamEvents = newKfTeamEvents("daemon-test", "token", "/tmp/team-events.token", "http://127.0.0.1:19514")
	raw := read()
	te, ok := raw["team_events"].(map[string]any)
	if !ok {
		t.Fatalf("team_events missing: %v", raw["team_events"])
	}
	if te["enabled"] != true || te["url"] != "http://127.0.0.1:19514" || te["token_file"] != "/tmp/team-events.token" {
		t.Fatalf("team_events = %v", te)
	}
}
