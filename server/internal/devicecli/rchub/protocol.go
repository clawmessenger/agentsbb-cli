// Package rchub implements the local shared RongCloud sidecar hub protocol
// (v1) defined in docs/engineering/rc-hub-protocol.md.
//
// This file holds the frozen protocol constants, frame codec and shared
// validation helpers. The engine and state machine live in hub.go/client.go.
package rchub

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// Protocol constants frozen by docs/engineering/rc-hub-protocol.md.
const (
	ProtocolVersion   = 1
	DefaultHubVersion = "2.0.0"
	HubBinaryName     = "agentsbb-rc-hub"
	BridgeBinaryName  = "agentsbb-rongcloud-bridge"

	FrameMaxBytes               = 1048576
	ContentMaxBytes             = 262144
	SubscribeMaxItems           = 64
	SubscribeItemMaxChars       = 64
	ClientFieldMaxChars         = 64
	ToUserIDMaxChars            = 128
	TargetIDMaxChars            = 128
	AccountKeyLen               = 16
	IDMax                 int64 = 9007199254740991

	ClientsMax    = 64
	EventQueueMax = 512
	SendQueueMax  = 32

	HandshakeTimeout   = 5 * time.Second
	AttachTimeout      = 2 * time.Second
	EnsureTimeout      = 10 * time.Second
	RPCTimeout         = 10 * time.Second
	ControlStopTimeout = 5 * time.Second
	IdleTimeout        = 60 * time.Second

	AuthFailureWindow = 60 * time.Second
	AuthFailureMax    = 5
	AuthBlockDuration = 60 * time.Second
)

// Error codes (v1 has exactly 14).
const (
	CodeUnauthorized      = "unauthorized"
	CodeProtocolMismatch  = "protocol_mismatch"
	CodeAccountMismatch   = "account_mismatch"
	CodeUnsupportedMethod = "unsupported_method"
	CodeInvalidParams     = "invalid_params"
	CodeFrameTooLarge     = "frame_too_large"
	CodeBridgeUnavailable = "bridge_unavailable"
	CodeBridgeTimeout     = "bridge_timeout"
	CodeRateLimited       = "rate_limited"
	CodeSlowClient        = "slow_client"
	CodeInternal          = "internal"
	CodeAuthRequired      = "auth_required"
	CodeDuplicateHello    = "duplicate_hello"
	CodeHubBusy           = "hub_busy"
)

// Connection states, reasons, methods, events and control ops.
const (
	StateConnected    = "connected"
	StateConnecting   = "connecting"
	StateDisconnected = "disconnected"
	StateAuthFailed   = "auth_failed"

	ReasonStartup      = "startup"
	ReasonTokenRefresh = "token_refresh"
	ReasonReconnect    = "reconnect"
	ReasonAuthFailed   = "auth_failed"
	ReasonBridgeExit   = "bridge_exit"
	ReasonDisconnect   = "disconnect"

	MethodHello         = "hello"
	MethodControl       = "control"
	MethodPing          = "ping"
	MethodSendPrivate   = "sendPrivate"
	MethodSendMessageTo = "sendMessageTo"
	MethodUpdateToken   = "updateToken"

	ControlOpStatus   = "status"
	ControlOpShutdown = "shutdown"

	EventMessage    = "message"
	EventConnection = "connection"
)

var errorMessages = map[string]string{
	CodeUnauthorized:      "authentication failed",
	CodeProtocolMismatch:  "unsupported protocol version",
	CodeAccountMismatch:   "account does not match hub",
	CodeUnsupportedMethod: "unsupported method",
	CodeInvalidParams:     "invalid parameters",
	CodeFrameTooLarge:     "frame too large",
	CodeBridgeUnavailable: "bridge unavailable",
	CodeBridgeTimeout:     "bridge request timed out",
	CodeRateLimited:       "rate limited",
	CodeSlowClient:        "client too slow",
	CodeInternal:          "internal error",
	CodeAuthRequired:      "authentication required",
	CodeDuplicateHello:    "duplicate hello",
	CodeHubBusy:           "hub busy",
}

func errorMessage(code string) string {
	if m, ok := errorMessages[code]; ok {
		return m
	}
	return "error"
}

// allowedSubscriptions is the 11 type union frozen in protocol §7.
var allowedSubscriptions = []string{
	"RC:TxtMsg",
	"command",
	"card_message",
	"card_update",
	"card_action",
	"chat_stream",
	"chat_stream_chunk",
	"chat_stop",
	"chat_stop_result",
	"file_message",
	"xuangene_team",
}

var allowedSubscriptionSet = func() map[string]bool {
	set := make(map[string]bool, len(allowedSubscriptions))
	for _, s := range allowedSubscriptions {
		set[s] = true
	}
	return set
}()

// AllowedSubscriptions returns a copy of the frozen 11 type allowlist.
func AllowedSubscriptions() []string {
	return append([]string(nil), allowedSubscriptions...)
}

// IsAllowedSubscription reports whether name is in the frozen allowlist.
func IsAllowedSubscription(name string) bool {
	return allowedSubscriptionSet[name]
}

// CustomType is one [name, persisted, counted] tuple passed to the bridge
// connect RPC.
type CustomType struct {
	Name      string
	Persisted bool
	Counted   bool
}

// BridgeCustomTypes is the union registered on the bridge connection: the 9
// agentsbb custom types plus xuangene_team (RC:TxtMsg is built into the bridge).
var BridgeCustomTypes = []CustomType{
	{Name: "command"},
	{Name: "card_message", Persisted: true, Counted: true},
	{Name: "card_update", Persisted: true, Counted: true},
	{Name: "card_action"},
	{Name: "chat_stream", Persisted: true},
	{Name: "chat_stream_chunk", Persisted: true},
	{Name: "chat_stop"},
	{Name: "chat_stop_result"},
	{Name: "file_message", Persisted: true, Counted: true},
	{Name: "xuangene_team", Persisted: true, Counted: true},
}

// AccountKey computes sha256(appKey + 0x00 + userID)[:16] (lowercase hex).
// It is trim-free and case-sensitive.
func AccountKey(appKey, userID string) string {
	h := sha256.New()
	h.Write([]byte(appKey))
	h.Write([]byte{0})
	h.Write([]byte(userID))
	return hex.EncodeToString(h.Sum(nil))[:AccountKeyLen]
}

// IsValidAccountKey reports whether s is a 16-char lowercase hex accountKey.
func IsValidAccountKey(s string) bool {
	if len(s) != AccountKeyLen {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

// ReadFrameLine reads one JSON-lines frame from br. It returns the line with
// the trailing LF (and optional CR) removed. Blank lines are reported with
// blank=true. Lines over maxBytes are reported as oversized without buffering
// more than maxBytes+2 bytes.
func ReadFrameLine(br *bufio.Reader, maxBytes int) (line []byte, blank bool, oversized bool, err error) {
	limit := maxBytes + 2 // optional CR + LF
	var buf []byte
	for {
		frag, rerr := br.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			return nil, false, true, nil
		}
		buf = append(buf, frag...)
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) && len(buf) == 0 {
				return nil, false, false, io.EOF
			}
			return nil, false, false, rerr
		}
		frame := buf[:len(buf)-1]
		if n := len(frame); n > 0 && frame[n-1] == '\r' {
			frame = frame[:n-1]
		}
		if len(frame) > maxBytes {
			return nil, false, true, nil
		}
		if len(frame) == 0 {
			return nil, true, false, nil
		}
		return frame, false, false, nil
	}
}

// DecodeFrame parses one frame line into a JSON object. It returns "" on
// success, or the protocol error code (invalid_params) on failure.
func DecodeFrame(line []byte) (map[string]any, string) {
	if !utf8.Valid(line) {
		return nil, CodeInvalidParams
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, CodeInvalidParams
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, CodeInvalidParams
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, CodeInvalidParams
	}
	return obj, ""
}

// ValidJSONObjectContent reports whether s is a non-empty JSON object string
// no larger than maxBytes UTF-8 bytes.
func ValidJSONObjectContent(s string, maxBytes int) bool {
	if s == "" || len(s) > maxBytes {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return false
	}
	_, ok := v.(map[string]any)
	return ok
}

func positiveID(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	if err != nil || i < 1 || i > IDMax {
		return 0, false
	}
	return i, true
}

func intValue(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

func stringValue(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func objectValue(v any) (map[string]any, bool) {
	obj, ok := v.(map[string]any)
	return obj, ok
}

func runeCount(s string) int { return utf8.RuneCountInString(s) }

func extractParams(frame map[string]any) (map[string]any, bool, bool) {
	raw, exists := frame["params"]
	if !exists {
		return nil, false, true
	}
	obj, ok := raw.(map[string]any)
	return obj, true, ok
}

type wireError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

func encodeResult(id int64, result any) []byte {
	line, err := json.Marshal(struct {
		ID     int64 `json:"id"`
		Result any   `json:"result"`
	}{ID: id, Result: result})
	if err != nil {
		return nil
	}
	return line
}

func encodeError(id *int64, code string, data map[string]any) []byte {
	payload := wireError{Code: code, Message: errorMessage(code), Data: data}
	var line []byte
	var err error
	if id != nil {
		line, err = json.Marshal(struct {
			ID    int64     `json:"id"`
			Error wireError `json:"error"`
		}{*id, payload})
	} else {
		line, err = json.Marshal(struct {
			Error wireError `json:"error"`
		}{payload})
	}
	if err != nil {
		return nil
	}
	return line
}

func encodeEvent(event string, params any) []byte {
	line, err := json.Marshal(struct {
		Event  string `json:"event"`
		Params any    `json:"params"`
	}{event, params})
	if err != nil {
		return nil
	}
	return line
}

// Status is the §8.3 status --output json / control status result object.
// It never carries tokens, appKey, auth or credentials.
type Status struct {
	Running         bool           `json:"running"`
	PID             int            `json:"pid"`
	Endpoint        string         `json:"endpoint"`
	Executable      string         `json:"executable"`
	HubVersion      string         `json:"hubVersion"`
	ProtocolVersion int            `json:"protocolVersion"`
	UserID          string         `json:"userId"`
	ConnectionState string         `json:"connectionState"`
	Clients         []ClientStatus `json:"clients"`
	Counters        Counters       `json:"counters"`
}

type ClientStatus struct {
	Name          string   `json:"name"`
	Version       string   `json:"version"`
	PID           int64    `json:"pid"`
	Subscriptions []string `json:"subscriptions"`
}

type Counters struct {
	StartedAt                 string `json:"startedAt"`
	EventsDispatched          int64  `json:"eventsDispatched"`
	EventsDroppedUnsubscribed int64  `json:"eventsDroppedUnsubscribed"`
	EventsDroppedSlow         int64  `json:"eventsDroppedSlow"`
	RPCTotal                  int64  `json:"rpcTotal"`
	RPCErrors                 int64  `json:"rpcErrors"`
	BridgeRestarts            int64  `json:"bridgeRestarts"`
	AuthFailures              int64  `json:"authFailures"`
	HelloTokenKept            int64  `json:"helloTokenKept"`
	TokenAdopted              int64  `json:"tokenAdopted"`
}
