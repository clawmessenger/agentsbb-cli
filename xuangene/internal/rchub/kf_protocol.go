// Package rchub implements the xuangene-side client for the shared local
// RongCloud sidecar hub (`agentsbb-rc-hub`, rc-hub-protocol v1).
//
// Frozen by S1 (PR #3 merged as 319864c): docs/engineering/rc-hub-protocol.md
// + testdata/rc-hub/. Keep all wire constants/types here so xuangene never
// imports the agentsbb module. The xuangene thin client never sends control
// frames (those are unauthenticated hub-CLI status/stop only).
package rchub

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ProtocolVersion = 1

	MaxFrameBytes         = 1 << 20 // 1,048,576 bytes, excluding trailing newline
	MaxContentBytes       = 256 << 10
	MaxSafeID       int64 = 9007199254740991 // 2^53-1

	MaxSubscribeItems   = 64
	MaxSubscribeItemLen = 64
	MaxClientFieldChars = 64
	MaxToUserIDChars    = 128
	MaxTargetIDChars    = 128

	HandshakeTimeout  = 5 * time.Second
	AttachTimeout     = 2 * time.Second
	EnsureTimeout     = 10 * time.Second
	RPCTimeout        = 10 * time.Second
	IdleTimeout       = 60 * time.Second
	AuthFailureWindow = 60 * time.Second
	AuthFailureMax    = 5

	ClientsMax    = 64
	EventQueueMax = 512
	SendQueueMax  = 32

	HubBinaryName    = "agentsbb-rc-hub"
	BridgeBinaryName = "agentsbb-rongcloud-bridge"

	ObjectNameText = "RC:TxtMsg"
	// ObjectNameTeam is the xuangene-only custom objectName. Hub fan-out must
	// never deliver it to an agentsbb client that did not subscribe.
	ObjectNameTeam = "xuangene_team"
	AccountKeyLen  = 16
)

// agentsbbCustomObjectNames are the 9 custom types agentsbb registers; the hub
// registers the union (RC:TxtMsg + these 9 + xuangene_team) on the bridge
// connection and only filters fan-out per subscription.
var agentsbbCustomObjectNames = [...]string{
	"command",
	"card_message",
	"card_update",
	"card_action",
	"chat_stream",
	"chat_stream_chunk",
	"chat_stop",
	"chat_stop_result",
	"file_message",
}

const (
	// Only allowed on unauthenticated connections for hub CLI status/stop;
	// the xuangene thin client never sends control (hub CLI owns it).
	MethodControl      = "control"
	ControlOpStatus    = "status"
	ControlOpShutdown  = "shutdown"
	ControlStopTimeout = 5 * time.Second

	MethodHello         = "hello"
	MethodPing          = "ping"
	MethodSendPrivate   = "sendPrivate"
	MethodSendMessageTo = "sendMessageTo"
	MethodUpdateToken   = "updateToken"

	EventMessage    = "message"
	EventConnection = "connection"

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
)

// Degrade reasons for daemon status.rc_hub.degradeReason (frozen v6 §13.2 #10).
const (
	DegradeDisabled          = "disabled"
	DegradeNoCredentials     = "no_credentials"
	DegradeUnboundUnihub     = "unbound_unihub"
	DegradeHubUnavailable    = "hub_unavailable"
	DegradeProtocolMismatch  = "protocol_mismatch"
	DegradeTokenRejected     = "token_rejected"
	DegradeUnifiedAccountOff = "unified_account_false"
	DegradeInvalidConfig     = "invalid_config"
)

var DegradeReasons = [...]string{
	DegradeDisabled,
	DegradeNoCredentials,
	DegradeUnboundUnihub,
	DegradeHubUnavailable,
	DegradeProtocolMismatch,
	DegradeTokenRejected,
	DegradeUnifiedAccountOff,
	DegradeInvalidConfig,
}

// Protocol error codes (rc-hub-protocol v1: 12 initial minus removed
// token_mismatch + 3 added by v6 §13.2 = 14).
const (
	ErrCodeUnauthorized      = "unauthorized"
	ErrCodeProtocolMismatch  = "protocol_mismatch"
	ErrCodeAccountMismatch   = "account_mismatch"
	ErrCodeUnsupportedMethod = "unsupported_method"
	ErrCodeInvalidParams     = "invalid_params"
	ErrCodeFrameTooLarge     = "frame_too_large"
	ErrCodeBridgeUnavailable = "bridge_unavailable"
	ErrCodeBridgeTimeout     = "bridge_timeout"
	ErrCodeRateLimited       = "rate_limited"
	ErrCodeSlowClient        = "slow_client"
	ErrCodeInternal          = "internal"
	ErrCodeAuthRequired      = "auth_required"
	ErrCodeDuplicateHello    = "duplicate_hello"
	ErrCodeHubBusy           = "hub_busy"
)

var ErrorCodes = [...]string{
	ErrCodeUnauthorized,
	ErrCodeProtocolMismatch,
	ErrCodeAccountMismatch,
	ErrCodeUnsupportedMethod,
	ErrCodeInvalidParams,
	ErrCodeFrameTooLarge,
	ErrCodeBridgeUnavailable,
	ErrCodeBridgeTimeout,
	ErrCodeRateLimited,
	ErrCodeSlowClient,
	ErrCodeInternal,
	ErrCodeAuthRequired,
	ErrCodeDuplicateHello,
	ErrCodeHubBusy,
}

var (
	ErrFrameTooLarge  = errors.New("rchub: frame too large")
	ErrMalformedFrame = errors.New("rchub: malformed frame")
	ErrInvalidParams  = errors.New("rchub: invalid params")
	ErrInvalidConfig  = errors.New("rchub: invalid config")
)

// AccountKey derives the hub account directory name:
// sha256(appKey + 0x00 + userId), lowercase hex of the first 8 digest bytes
// (16 hex characters). appKey/userId are used verbatim (no trim/case-fold);
// empty values are rejected (client reason invalid_config).
func AccountKey(appKey, userID string) (string, error) {
	if appKey == "" || userID == "" {
		return "", fmt.Errorf("%w: appKey and userId must be non-empty", ErrInvalidConfig)
	}
	sum := sha256.Sum256(append(append([]byte(appKey), 0x00), []byte(userID)...))
	return hex.EncodeToString(sum[:])[:AccountKeyLen], nil
}

// ValidRequestID reports whether id is in the frozen request id range
// 1..2^53-1.
func ValidRequestID(id int64) bool {
	return id >= 1 && id <= MaxSafeID
}

// IsSubscribableObjectName reports whether name is in the hub's registered
// union (the only names a client may subscribe to or send).
func IsSubscribableObjectName(name string) bool {
	if name == ObjectNameText || name == ObjectNameTeam {
		return true
	}
	for _, known := range agentsbbCustomObjectNames {
		if name == known {
			return true
		}
	}
	return false
}

// ValidateSubscribe checks the hello subscribe list: at most 64 items, each
// non-empty, ≤64 characters and in the registered union. Empty/omitted is
// valid (connection events only, no message events). Duplicates are accepted
// (the hub de-duplicates).
func ValidateSubscribe(subscribe []string) error {
	if len(subscribe) > MaxSubscribeItems {
		return fmt.Errorf("%w: subscribe has %d items (max %d)", ErrInvalidParams, len(subscribe), MaxSubscribeItems)
	}
	for _, item := range subscribe {
		chars := utf8.RuneCountInString(item)
		if chars == 0 {
			return fmt.Errorf("%w: empty subscribe item", ErrInvalidParams)
		}
		if chars > MaxSubscribeItemLen {
			return fmt.Errorf("%w: subscribe item %q longer than %d chars", ErrInvalidParams, item, MaxSubscribeItemLen)
		}
		if !IsSubscribableObjectName(item) {
			return fmt.Errorf("%w: unknown subscribe item %q", ErrInvalidParams, item)
		}
	}
	return nil
}

// IsJSONObject reports whether data is exactly one JSON object (no trailing
// values). Used for params/result/content and error data validation.
func IsJSONObject(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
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

// ValidateContent enforces sendPrivate/sendMessageTo content rules: non-empty
// JSON object string, at most 256 KiB UTF-8 bytes.
func ValidateContent(content string) error {
	if content == "" || len(content) > MaxContentBytes || !IsJSONObject([]byte(content)) {
		return fmt.Errorf("%w: content must be a JSON object string within %d bytes", ErrInvalidParams, MaxContentBytes)
	}
	return nil
}

// ReadFrame reads one newline-delimited JSON frame. Empty lines are ignored;
// the returned slice excludes the trailing newline (and optional CR) and is
// capped at MaxFrameBytes before a full line is buffered.
func ReadFrame(r *bufio.Reader) ([]byte, error) {
	for {
		var line []byte
		for {
			frag, err := r.ReadSlice('\n')
			if len(line)+len(frag) > MaxFrameBytes+2 {
				return nil, ErrFrameTooLarge
			}
			line = append(line, frag...)
			if err == nil {
				break
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if errors.Is(err, io.EOF) {
				if len(line) == 0 {
					return nil, io.EOF
				}
				line = bytes.TrimSuffix(line, []byte("\r"))
				if len(line) > MaxFrameBytes {
					return nil, ErrFrameTooLarge
				}
				return nil, fmt.Errorf("%w: unterminated frame", ErrMalformedFrame)
			}
			return nil, err
		}
		line = bytes.TrimSuffix(line, []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) > MaxFrameBytes {
			return nil, ErrFrameTooLarge
		}
		if len(line) == 0 {
			continue // empty lines are ignored
		}
		return line, nil
	}
}

// WriteFrame marshals v as one JSON line, refusing frames above MaxFrameBytes.
func WriteFrame(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > MaxFrameBytes {
		return ErrFrameTooLarge
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

type Request struct {
	ID     int64           `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	ID     int64           `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

type Event struct {
	Event  string          `json:"event"`
	Params json.RawMessage `json:"params"`
}

// Error is the v1 error object. Data is only used by protocol_mismatch in v1.
type Error struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type FrameKind int

const (
	FrameUnknown FrameKind = iota
	FrameRequest
	FrameResponse
	FrameEvent
)

type DecodedFrame struct {
	Kind     FrameKind
	Request  *Request
	Response *Response
	Event    *Event
}

// DecodeFrame classifies one frame line as request, response or event. It
// enforces valid UTF-8, a single JSON object, non-mixed frame shapes and
// object-typed params/result. Unknown JSON fields are ignored. Request ids
// are range-checked separately with ValidRequestID so a hub/RPC validator can
// answer invalid_params instead of treating the frame as malformed.
func DecodeFrame(line []byte) (DecodedFrame, error) {
	if len(line) > MaxFrameBytes {
		return DecodedFrame{}, ErrFrameTooLarge
	}
	if !utf8.Valid(line) {
		return DecodedFrame{}, fmt.Errorf("%w: invalid UTF-8", ErrMalformedFrame)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(line, &probe); err != nil || probe == nil {
		if err == nil {
			err = errors.New("frame is not a JSON object")
		}
		return DecodedFrame{}, fmt.Errorf("%w: %v", ErrMalformedFrame, err)
	}
	_, hasID := probe["id"]
	_, hasEvent := probe["event"]
	_, hasMethod := probe["method"]
	_, hasResult := probe["result"]
	_, hasError := probe["error"]
	shapes := 0
	for _, ok := range []bool{hasEvent, hasMethod, hasResult, hasError} {
		if ok {
			shapes++
		}
	}
	if shapes != 1 {
		return DecodedFrame{}, fmt.Errorf("%w: missing or mixed frame shape", ErrMalformedFrame)
	}

	switch {
	case hasEvent:
		if hasID {
			return DecodedFrame{}, fmt.Errorf("%w: event frame must not carry id", ErrMalformedFrame)
		}
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return DecodedFrame{}, fmt.Errorf("%w: %v", ErrMalformedFrame, err)
		}
		if strings.TrimSpace(ev.Event) == "" {
			return DecodedFrame{}, fmt.Errorf("%w: empty event", ErrMalformedFrame)
		}
		if !IsJSONObject(ev.Params) {
			return DecodedFrame{}, fmt.Errorf("%w: event params must be an object", ErrMalformedFrame)
		}
		return DecodedFrame{Kind: FrameEvent, Event: &ev}, nil
	case hasMethod:
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			return DecodedFrame{}, fmt.Errorf("%w: %v", ErrMalformedFrame, err)
		}
		if strings.TrimSpace(req.Method) == "" {
			return DecodedFrame{}, fmt.Errorf("%w: empty method", ErrMalformedFrame)
		}
		if len(req.Params) > 0 && !IsJSONObject(req.Params) {
			return DecodedFrame{}, fmt.Errorf("%w: request params must be an object", ErrMalformedFrame)
		}
		return DecodedFrame{Kind: FrameRequest, Request: &req}, nil
	case hasResult:
		if !hasID {
			return DecodedFrame{}, fmt.Errorf("%w: success response missing id", ErrMalformedFrame)
		}
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			return DecodedFrame{}, fmt.Errorf("%w: %v", ErrMalformedFrame, err)
		}
		if resp.Error != nil || !ValidRequestID(resp.ID) || !IsJSONObject(resp.Result) {
			return DecodedFrame{}, fmt.Errorf("%w: invalid success response", ErrMalformedFrame)
		}
		return DecodedFrame{Kind: FrameResponse, Response: &resp}, nil
	case hasError:
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			return DecodedFrame{}, fmt.Errorf("%w: %v", ErrMalformedFrame, err)
		}
		if resp.Error == nil || strings.TrimSpace(resp.Error.Code) == "" {
			return DecodedFrame{}, fmt.Errorf("%w: invalid error response", ErrMalformedFrame)
		}
		if hasID && !ValidRequestID(resp.ID) {
			return DecodedFrame{}, fmt.Errorf("%w: invalid error response id", ErrMalformedFrame)
		}
		if len(resp.Error.Data) > 0 && !bytes.Equal(bytes.TrimSpace(resp.Error.Data), []byte("null")) && !IsJSONObject(resp.Error.Data) {
			return DecodedFrame{}, fmt.Errorf("%w: error data must be an object", ErrMalformedFrame)
		}
		return DecodedFrame{Kind: FrameResponse, Response: &resp}, nil
	}
	return DecodedFrame{}, fmt.Errorf("%w: unknown frame shape", ErrMalformedFrame)
}

type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	PID     int    `json:"pid"`
}

// HelloParams is the first client frame. Token is sensitive: never log or put
// it in error output.
type HelloParams struct {
	ProtocolVersion int        `json:"protocolVersion"`
	Client          ClientInfo `json:"client"`
	AppKey          string     `json:"appKey"`
	UserID          string     `json:"userId"`
	Token           string     `json:"token"`
	Auth            string     `json:"auth"`
	Subscribe       []string   `json:"subscribe,omitempty"`
}

type HelloResult struct {
	ProtocolVersion int    `json:"protocolVersion"`
	HubVersion      string `json:"hubVersion"`
	UserID          string `json:"userId"`
	ConnectionState string `json:"connectionState"`
}

// ProtocolMismatchData is the data payload of a protocol_mismatch error:
// protocolVersion is the value requested by the client.
type ProtocolMismatchData struct {
	ProtocolVersion          int64  `json:"protocolVersion"`
	HubVersion               string `json:"hubVersion"`
	SupportedProtocolVersion int    `json:"supportedProtocolVersion"`
}

type UpdateTokenParams struct {
	AppKey string `json:"appKey"`
	UserID string `json:"userId"`
	Token  string `json:"token"`
}

type UpdateTokenResult struct {
	OK              bool   `json:"ok"`
	Changed         bool   `json:"changed"`
	ConnectionState string `json:"connectionState"`
}

type OKResult struct {
	OK bool `json:"ok"`
}

// MessageData is the `message` event payload. Content is the original JSON
// object string passed through verbatim (not parsed/re-encoded); TargetID is
// required but may be the empty string; ToUserID/MessageUID are optional.
type MessageData struct {
	ObjectName       string `json:"objectName"`
	FromUserID       string `json:"fromUserId"`
	ToUserID         string `json:"toUserId,omitempty"`
	TargetID         string `json:"targetId"`
	ConversationType int    `json:"conversationType"`
	MessageUID       string `json:"messageUId,omitempty"`
	Content          string `json:"content"`
	ReceivedAt       string `json:"receivedAt"`
}

// ConnectionData is the `connection` event payload. At is required RFC3339;
// connected events carry non-empty SelfUserID; Reason/Code/SelfUserID are
// optional otherwise.
type ConnectionData struct {
	State      string `json:"state"`
	Reason     string `json:"reason,omitempty"`
	Code       int    `json:"code,omitempty"`
	At         string `json:"at"`
	SelfUserID string `json:"selfUserId,omitempty"`
}
