package runtime

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PeerIPCState is written by a running `agentsbb run --agent` process so the
// `agentsbb message send` command invoked from inside that agent can hand the
// request to the process that owns the RongCloud connection.
type PeerIPCState struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
	PID   int    `json:"pid"`
}

type peerIPCSendRequest struct {
	To             string `json:"to"`
	SessionID      string `json:"sessionId"`
	ReplySessionID string `json:"replySessionId"`
	Content        string `json:"content"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
}

type peerIPCSendResponse struct {
	RequestID          string `json:"requestId,omitempty"`
	Reply              string `json:"reply,omitempty"`
	SessionID          string `json:"sessionId,omitempty"`
	ReplySessionID     string `json:"replySessionId,omitempty"`
	ResponderSessionID string `json:"responderSessionId,omitempty"`
	Error              string `json:"error,omitempty"`
}

func sanitizePeerIPCKey(value string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(value) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "agent"
	}
	return b.String()
}

// PeerIPCStatePath is the per-agent IPC discovery file path under the
// AgentsBB state home.
func PeerIPCStatePath(stateHome, nodeID string) string {
	return filepath.Join(stateHome, "agent-msg-"+sanitizePeerIPCKey(nodeID)+".json")
}

// StartPeerIPC starts a loopback-only HTTP endpoint bound to the current
// agent runtime. No external interface is exposed: reachability requires
// local access plus the random bearer token stored in the 0600 state file.
func StartPeerIPC(ctx context.Context, stateHome, nodeID string, messenger *PeerMessenger, logf func(format string, args ...interface{})) (func(), error) {
	if logf == nil {
		logf = func(string, ...interface{}) {}
	}
	if messenger == nil || strings.TrimSpace(nodeID) == "" {
		return func() {}, errors.New("peer ipc: messenger or node id missing")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return func() {}, err
	}
	tokenBuf := make([]byte, 32)
	if _, err := rand.Read(tokenBuf); err != nil {
		_ = listener.Close()
		return func() {}, err
	}
	token := hex.EncodeToString(tokenBuf)
	mux := http.NewServeMux()
	mux.HandleFunc("/send", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
			return
		}
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if !strings.HasPrefix(auth, "Bearer ") || subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(auth, "Bearer ")), []byte(token)) != 1 {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var req peerIPCSendRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			_ = json.NewEncoder(w).Encode(peerIPCSendResponse{Error: "invalid request body"})
			return
		}
		timeout := req.TimeoutSeconds
		if timeout <= 0 {
			timeout = 300
		}
		if timeout > 600 {
			timeout = 600
		}
		turnCtx, cancel := context.WithTimeout(r.Context(), time.Duration(timeout)*time.Second)
		defer cancel()
		reply, err := messenger.SendAndWait(turnCtx, req.To, req.SessionID, req.ReplySessionID, req.Content)
		resp := peerIPCSendResponse{
			RequestID: reply.RequestID, Reply: reply.Content,
			SessionID: strings.TrimSpace(req.SessionID), ReplySessionID: strings.TrimSpace(req.ReplySessionID),
			ResponderSessionID: reply.ResponderSessionID,
		}
		if err != nil {
			resp.Error = err.Error()
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	server := &http.Server{Handler: mux}
	go func() {
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logf("agent message ipc server stopped: %v", serveErr)
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	statePath := PeerIPCStatePath(stateHome, nodeID)
	if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
		_ = server.Close()
		return func() {}, err
	}
	stateData, _ := json.Marshal(PeerIPCState{Port: port, Token: token, PID: os.Getpid()})
	if err := os.WriteFile(statePath, stateData, 0o600); err != nil {
		_ = server.Close()
		return func() {}, err
	}
	cleanup := func() {
		_ = server.Close()
		_ = os.Remove(statePath)
	}
	go func() {
		<-ctx.Done()
		cleanup()
	}()
	logf("agent message ipc listening on 127.0.0.1:%d (%s)", port, filepath.Base(statePath))
	return cleanup, nil
}
