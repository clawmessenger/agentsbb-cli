// Package chatstream builds the streaming chat snapshot frames consumed by
// the web client, including >9KB wire chunking.
package chatstream

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
)

type Status string

const (
	StatusProcessing Status = "processing"
	StatusStreaming  Status = "streaming"
	StatusCompleted  Status = "completed"
	StatusCancelled  Status = "cancelled"
	StatusFailed     Status = "failed"
)

// TimelineEntry is encoded as ["r", text] for a reasoning segment or
// ["s", callId] for a tool step, preserving their real order.
type TimelineEntry [2]string

const (
	TimelineReasoning   = "r"
	TimelineStep        = "s"
	FrameStepDetailMax  = 160
	WireDirectByteLimit = 9000
	WireChunkBytes      = 5700
)

type FrameInput struct {
	StreamID         string
	RequestMessageID string
	RequesterID      string
	NodeID           string
	ConversationType int
	ConversationID   string
	Seq              int
	Status           Status
	Text             string
	Reasoning        string
	OpsAgent         string
	MachineID        string
	Agent            string
	AgentTargetID    string
	SessionID        string
	Activity         []activity.Step
	Timeline         []TimelineEntry
	ErrorCode        string
}

type framePayload struct {
	MsgType          string          `json:"msg_type"`
	ProtocolVersion  int             `json:"protocol_version"`
	StreamID         string          `json:"stream_id"`
	RequestMessageID string          `json:"request_message_id"`
	RequesterID      string          `json:"requester_id"`
	NodeID           string          `json:"node_id"`
	ConversationType int             `json:"conversation_type"`
	ConversationID   string          `json:"conversation_id"`
	Seq              int             `json:"seq"`
	Status           Status          `json:"status"`
	Text             string          `json:"text"`
	Reasoning        string          `json:"reasoning,omitempty"`
	OpsAgent         string          `json:"ops_agent,omitempty"`
	MachineID        string          `json:"machineId,omitempty"`
	Agent            string          `json:"agent,omitempty"`
	AgentTargetID    string          `json:"agentTargetId,omitempty"`
	SessionID        string          `json:"sessionId,omitempty"`
	Activity         []activity.Step `json:"activity,omitempty"`
	Timeline         []TimelineEntry `json:"timeline,omitempty"`
	ErrorCode        string          `json:"error_code,omitempty"`
}

func clipFrameDetail(value string) string {
	if value == "" {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= FrameStepDetailMax {
		return value
	}
	return string(runes[:FrameStepDetailMax-1]) + "…"
}

func compactActivityForFrame(steps []activity.Step) []activity.Step {
	if len(steps) == 0 {
		return nil
	}
	out := make([]activity.Step, len(steps))
	copy(out, steps)
	for i := range out {
		out[i].InputDetail = clipFrameDetail(out[i].InputDetail)
		out[i].OutputDetail = clipFrameDetail(out[i].OutputDetail)
	}
	return out
}

func BuildFrame(input FrameInput) (string, error) {
	payload := framePayload{
		MsgType:          "chat_stream",
		ProtocolVersion:  1,
		StreamID:         input.StreamID,
		RequestMessageID: input.RequestMessageID,
		RequesterID:      input.RequesterID,
		NodeID:           input.NodeID,
		ConversationType: input.ConversationType,
		ConversationID:   input.ConversationID,
		Seq:              input.Seq,
		Status:           input.Status,
		Text:             input.Text,
		Reasoning:        input.Reasoning,
		OpsAgent:         input.OpsAgent,
		MachineID:        input.MachineID,
		Agent:            input.Agent,
		AgentTargetID:    input.AgentTargetID,
		SessionID:        input.SessionID,
		Activity:         compactActivityForFrame(input.Activity),
		Timeline:         input.Timeline,
		ErrorCode:        input.ErrorCode,
	}
	data, err := marshalNoHTML(payload)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

type WireEncodedFrame struct {
	ObjectName string
	Content    string
}

type wireChunk struct {
	MsgType         string `json:"msg_type"`
	ProtocolVersion int    `json:"protocolVersion"`
	SHA256          string `json:"sha256"`
	MessageID       string `json:"messageId"`
	ChunkCount      int    `json:"chunkCount"`
	ChunkIndex      int    `json:"chunkIndex"`
	Data            string `json:"data"`
}

func EncodeWireFrames(serialized string) []WireEncodedFrame {
	bytes := []byte(serialized)
	if len(bytes) <= WireDirectByteLimit {
		return []WireEncodedFrame{{ObjectName: "chat_stream", Content: serialized}}
	}
	sum := sha256.Sum256(bytes)
	hash := hex.EncodeToString(sum[:])
	chunkCount := (len(bytes) + WireChunkBytes - 1) / WireChunkBytes
	frames := make([]WireEncodedFrame, 0, chunkCount)
	for chunkIndex := 0; chunkIndex < chunkCount; chunkIndex++ {
		start := chunkIndex * WireChunkBytes
		end := start + WireChunkBytes
		if end > len(bytes) {
			end = len(bytes)
		}
		data, _ := marshalNoHTML(wireChunk{
			MsgType:         "chat_stream_chunk",
			ProtocolVersion: 2,
			SHA256:          hash,
			MessageID:       "wire_" + hash,
			ChunkCount:      chunkCount,
			ChunkIndex:      chunkIndex,
			Data:            base64.StdEncoding.EncodeToString(bytes[start:end]),
		})
		frames = append(frames, WireEncodedFrame{ObjectName: "chat_stream_chunk", Content: string(data)})
	}
	return frames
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

type ChatStreamStopRequest struct {
	RequestID        string
	StreamID         string
	RequestMessageID string
}

func ParseChatStopRequest(raw string) *ChatStreamStopRequest {
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed == nil {
		return nil
	}
	msgType, _ := parsed["msg_type"].(string)
	if msgType != "chat_stop" {
		return nil
	}
	streamID, ok := parsed["stream_id"].(string)
	if !ok {
		return nil
	}
	requestID, _ := parsed["request_id"].(string)
	requestMessageID, _ := parsed["request_message_id"].(string)
	return &ChatStreamStopRequest{RequestID: requestID, StreamID: streamID, RequestMessageID: requestMessageID}
}

// CustomMessageTypes mirrors the web registry: objectName -> persisted/counted.
var CustomMessageTypes = []struct {
	Name      string
	Persisted bool
	Counted   bool
}{
	{"command", false, false},
	{"card_message", true, true},
	{"card_update", true, true},
	{"card_action", false, false},
	{"chat_stream", true, false},
	{"chat_stream_chunk", true, false},
	{"chat_stop", false, false},
	{"chat_stop_result", false, false},
	{"file_message", true, true},
}

func IsChatStreamObjectName(name string) bool {
	return strings.TrimSpace(name) == "chat_stream"
}
