// Package protocol implements the JSON message protocol shared with the Go
// server (server/internal/integrations/rongcloud/types.go). objectName
// "command" is a literal, not RC:CmdMsg; field names stay byte-compatible.
package protocol

import (
	"bytes"
	"encoding/json"
	"strings"
)

type CommandContent struct {
	RequestID string                 `json:"request_id"`
	Service   string                 `json:"service"`
	Action    string                 `json:"action"`
	Params    map[string]interface{} `json:"params,omitempty"`
}

const (
	ResultKindText   = "text"
	ResultKindStream = "stream"
	ResultKindError  = "error"
)

const (
	StreamTypeStart = "start"
	StreamTypeChunk = "chunk"
	StreamTypeEnd   = "end"
	StreamTypeError = "error"
)

type commandResultEnvelope struct {
	RequestID string                 `json:"request_id"`
	MsgType   string                 `json:"msg_type"`
	Payload   map[string]interface{} `json:"payload"`
}

type streamFrameEnvelope struct {
	TurnID     string  `json:"turn_id"`
	StreamType string  `json:"stream_type"`
	Content    string  `json:"content"`
	Error      *string `json:"error,omitempty"`
}

func EncodeCommand(requestID, service, action string, params map[string]interface{}) (string, error) {
	content := CommandContent{RequestID: requestID, Service: service, Action: action, Params: params}
	data, err := marshalNoHTML(content)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func DecodeCommandContent(raw string) *CommandContent {
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed == nil {
		return nil
	}
	requestID, okID := parsed["request_id"].(string)
	action, okAction := parsed["action"].(string)
	if !okID || !okAction {
		return nil
	}
	service, _ := parsed["service"].(string)
	var params map[string]interface{}
	if rawParams, ok := parsed["params"]; ok && rawParams != nil {
		if m, ok := rawParams.(map[string]interface{}); ok {
			params = m
		}
	}
	return &CommandContent{RequestID: requestID, Service: service, Action: action, Params: params}
}

func EncodeCommandResult(requestID, kind string, payload map[string]interface{}) (string, error) {
	merged := make(map[string]interface{}, len(payload)+1)
	merged["kind"] = kind
	for key, value := range payload {
		merged[key] = value
	}
	data, err := marshalNoHTML(commandResultEnvelope{
		RequestID: requestID,
		MsgType:   "command_result",
		Payload:   merged,
	})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func EncodeStreamFrame(turnID, streamType, content string, errorText *string) (string, error) {
	data, err := marshalNoHTML(streamFrameEnvelope{
		TurnID:     turnID,
		StreamType: streamType,
		Content:    content,
		Error:      errorText,
	})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func marshalNoHTML(value interface{}) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func IsValidStreamType(value string) bool {
	switch value {
	case StreamTypeStart, StreamTypeChunk, StreamTypeEnd, StreamTypeError:
		return true
	default:
		return false
	}
}

func IsCommandObjectName(name string) bool {
	return strings.TrimSpace(name) == "command"
}
