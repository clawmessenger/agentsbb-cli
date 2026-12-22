package runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

type fakeConnectAPI struct {
	mu           sync.Mutex
	appKey       string
	configErr    error
	refreshErr   error
	refreshToken string
	configCalls  int
	refreshCalls int
}

func (f *fakeConnectAPI) GetConfig(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configCalls++
	return f.appKey, f.configErr
}

func (f *fakeConnectAPI) RefreshToken(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshCalls++
	return f.refreshToken, f.refreshErr
}

type fakeConnector struct {
	mu       sync.Mutex
	attempts []string
	tokens   []string
	fail     map[string]bool
}

func (f *fakeConnector) Connect(_ context.Context, appKey, token string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts = append(f.attempts, appKey)
	f.tokens = append(f.tokens, token)
	if f.fail[token] {
		return "", errors.New("connect failed")
	}
	return "self-user", nil
}

func TestConnectTransportStoredCredentials(t *testing.T) {
	api := &fakeConnectAPI{appKey: "from-api", refreshToken: "fresh"}
	conn := &fakeConnector{}
	err := ConnectTransport(context.Background(), ConnectTransportOptions{
		Connector: conn, API: api,
		Creds: state.StoredCredentials{NodeID: "node-1", AppKey: "stored-key", Token: "stored-token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if api.configCalls != 0 || api.refreshCalls != 0 {
		t.Fatalf("unexpected config/refresh calls: %d/%d", api.configCalls, api.refreshCalls)
	}
	if len(conn.tokens) != 1 || conn.tokens[0] != "stored-token" || conn.attempts[0] != "stored-key" {
		t.Fatalf("connect args = %v %v", conn.attempts, conn.tokens)
	}
}

func TestConnectTransportFetchesConfigAndRefreshesEmptyToken(t *testing.T) {
	api := &fakeConnectAPI{appKey: "from-api", refreshToken: "fresh-token"}
	conn := &fakeConnector{}
	err := ConnectTransport(context.Background(), ConnectTransportOptions{
		Connector: conn, API: api, Creds: state.StoredCredentials{NodeID: "node-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if api.configCalls != 1 || api.refreshCalls != 1 {
		t.Fatalf("config/refresh calls = %d/%d", api.configCalls, api.refreshCalls)
	}
	if conn.tokens[0] != "fresh-token" || conn.attempts[0] != "from-api" {
		t.Fatalf("connect args = %v %v", conn.attempts, conn.tokens)
	}
}

func TestConnectTransportRetriesOnceWithRefreshedToken(t *testing.T) {
	api := &fakeConnectAPI{appKey: "app-key", refreshToken: "fresh-token"}
	conn := &fakeConnector{fail: map[string]bool{"stale-token": true}}
	var logs []string
	err := ConnectTransport(context.Background(), ConnectTransportOptions{
		Connector: conn, API: api,
		Creds: state.StoredCredentials{NodeID: "node-1", AppKey: "app-key", Token: "stale-token"},
		Logf: func(format string, args ...interface{}) {
			logs = append(logs, format)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if api.refreshCalls != 1 || len(conn.tokens) != 2 || conn.tokens[1] != "fresh-token" {
		t.Fatalf("refresh calls=%d tokens=%v", api.refreshCalls, conn.tokens)
	}
	if len(logs) == 0 || !strings.Contains(logs[0], "retrying") {
		t.Fatalf("logs = %v", logs)
	}
}

func TestConnectTransportFailsWithoutLooping(t *testing.T) {
	api := &fakeConnectAPI{appKey: "app-key", refreshToken: "still-bad"}
	conn := &fakeConnector{fail: map[string]bool{"bad": true, "still-bad": true}}
	err := ConnectTransport(context.Background(), ConnectTransportOptions{
		Connector: conn, API: api,
		Creds: state.StoredCredentials{NodeID: "node-1", AppKey: "app-key", Token: "bad"},
	})
	if err == nil {
		t.Fatal("expected connect failure")
	}
	if api.refreshCalls != 1 || len(conn.tokens) != 2 {
		t.Fatalf("retry count wrong: refresh=%d tokens=%v", api.refreshCalls, conn.tokens)
	}
	// Config failure propagates before connecting.
	api2 := &fakeConnectAPI{configErr: errors.New("config down")}
	conn2 := &fakeConnector{}
	if err := ConnectTransport(context.Background(), ConnectTransportOptions{
		Connector: conn2, API: api2, Creds: state.StoredCredentials{NodeID: "node-1"},
	}); err == nil || len(conn2.tokens) != 0 {
		t.Fatalf("config failure err=%v tokens=%v", err, conn2.tokens)
	}
}
