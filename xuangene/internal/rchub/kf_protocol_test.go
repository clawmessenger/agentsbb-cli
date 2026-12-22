package rchub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestErrorCodesCoverFrozenSet(t *testing.T) {
	want := []string{
		"unauthorized", "protocol_mismatch", "account_mismatch",
		"unsupported_method", "invalid_params", "frame_too_large",
		"bridge_unavailable", "bridge_timeout", "rate_limited", "slow_client",
		"internal", "auth_required", "duplicate_hello", "hub_busy",
	}
	seen := make(map[string]bool, len(ErrorCodes))
	for _, code := range ErrorCodes {
		if code == "" {
			t.Fatal("empty error code in ErrorCodes")
		}
		if seen[code] {
			t.Fatalf("duplicate error code %q", code)
		}
		seen[code] = true
	}
	if len(ErrorCodes) != len(want) {
		t.Fatalf("ErrorCodes has %d entries, want %d", len(ErrorCodes), len(want))
	}
	for _, code := range want {
		if !seen[code] {
			t.Errorf("missing frozen error code %q", code)
		}
	}
}

func TestAccountKeyFrozenVectors(t *testing.T) {
	cases := []struct {
		name           string
		appKey, userID string
		want           string
	}{
		{"basic", "test-appkey", "u_1001", "9faddc07c7df4573"},
		{"no-trim-no-casefold", "app key ", " UserID ", "07201ac6fe21ffa3"},
		{"case-sensitive", "TestAppKey", "u_1001", "ee5b52bc7b74207f"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AccountKey(tc.appKey, tc.userID)
			if err != nil {
				t.Fatalf("AccountKey: %v", err)
			}
			if got != tc.want {
				t.Fatalf("AccountKey(%q, %q) = %q, want %q", tc.appKey, tc.userID, got, tc.want)
			}
			if len(got) != AccountKeyLen {
				t.Fatalf("accountKey length = %d, want %d", len(got), AccountKeyLen)
			}
		})
	}
	if _, err := AccountKey("", "u_1001"); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("empty appKey err = %v, want ErrInvalidConfig", err)
	}
	if _, err := AccountKey("test-appkey", ""); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("empty userId err = %v, want ErrInvalidConfig", err)
	}
}

func TestAllowedObjectNamesMatchS1(t *testing.T) {
	want := []string{
		"RC:TxtMsg", "command", "card_message", "card_update", "card_action",
		"chat_stream", "chat_stream_chunk", "chat_stop", "chat_stop_result",
		"file_message", "xuangene_team",
	}
	got := []string{ObjectNameText}
	got = append(got, agentsbbCustomObjectNames[:]...)
	got = append(got, ObjectNameTeam)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("registered object names = %v, want %v", got, want)
	}
	for _, name := range want {
		if !IsSubscribableObjectName(name) {
			t.Errorf("IsSubscribableObjectName(%q) = false", name)
		}
	}
	for _, name := range []string{"", "bogus_type", "xg_team", "RC:TxtMsg "} {
		if IsSubscribableObjectName(name) {
			t.Errorf("IsSubscribableObjectName(%q) = true", name)
		}
	}
}

func TestRequestIDRange(t *testing.T) {
	for _, id := range []int64{1, 42, MaxSafeID} {
		if !ValidRequestID(id) {
			t.Errorf("ValidRequestID(%d) = false", id)
		}
	}
	for _, id := range []int64{-1, 0, MaxSafeID + 1} {
		if ValidRequestID(id) {
			t.Errorf("ValidRequestID(%d) = true", id)
		}
	}
}

func TestValidateSubscribe(t *testing.T) {
	valid := []string{ObjectNameText, ObjectNameTeam}
	valid = append(valid, agentsbbCustomObjectNames[:]...)
	if err := ValidateSubscribe(nil); err != nil {
		t.Fatalf("nil subscribe: %v", err)
	}
	if err := ValidateSubscribe([]string{}); err != nil {
		t.Fatalf("empty subscribe: %v", err)
	}
	if err := ValidateSubscribe([]string{ObjectNameTeam}); err != nil {
		t.Fatalf("xuangene_team subscribe: %v", err)
	}
	if err := ValidateSubscribe(valid); err != nil {
		t.Fatalf("full union subscribe: %v", err)
	}
	if err := ValidateSubscribe([]string{ObjectNameTeam, ObjectNameTeam}); err != nil {
		t.Fatalf("duplicate subscribe item must be accepted: %v", err)
	}

	tooMany := make([]string, MaxSubscribeItems+1)
	for i := range tooMany {
		tooMany[i] = ObjectNameText
	}
	cases := []struct {
		name string
		sub  []string
	}{
		{"unknown item", []string{ObjectNameTeam, "xg_team"}},
		{"empty item", []string{""}},
		{"item too long", []string{strings.Repeat("a", MaxSubscribeItemLen+1)}},
		{"item too long multibyte", []string{strings.Repeat("好", MaxSubscribeItemLen+1)}},
		{"too many items", tooMany},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSubscribe(tc.sub)
			if !errors.Is(err, ErrInvalidParams) {
				t.Fatalf("ValidateSubscribe(%v) = %v, want ErrInvalidParams", tc.sub, err)
			}
		})
	}
	if n := utf8.RuneCountInString(strings.Repeat("好", MaxSubscribeItemLen)); n != MaxSubscribeItemLen {
		t.Fatalf("rune count sanity = %d", n)
	}
}

func TestValidateContent(t *testing.T) {
	prefix := `{"p":"`
	suffix := `"}`
	content := prefix + strings.Repeat("a", MaxContentBytes-len(prefix)-len(suffix)) + suffix
	if len(content) != MaxContentBytes {
		t.Fatalf("test content length = %d, want %d", len(content), MaxContentBytes)
	}
	if err := ValidateContent(content); err != nil {
		t.Fatalf("content at limit: %v", err)
	}
	over := prefix + strings.Repeat("a", MaxContentBytes-len(prefix)-len(suffix)+1) + suffix
	if err := ValidateContent(over); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("content over limit = %v, want ErrInvalidParams", err)
	}
	for _, bad := range []string{"", `"x"`, `[]`, `{"a":1} trailing`, `{"a":1}{"b":2}`, `{bad}`, `null`} {
		if err := ValidateContent(bad); !errors.Is(err, ErrInvalidParams) {
			t.Errorf("ValidateContent(%q) = %v, want ErrInvalidParams", bad, err)
		}
	}
	if err := ValidateContent(`{"content":"你好 😀"}`); err != nil {
		t.Fatalf("valid object content: %v", err)
	}
}

func TestWriteReadFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Request{ID: 7, Method: MethodPing, Params: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	r := bufio.NewReader(&buf)
	line, err := ReadFrame(r)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if !bytes.Equal(line, []byte(`{"id":7,"method":"ping","params":{}}`)) {
		t.Fatalf("frame = %s", line)
	}
	if _, err := ReadFrame(r); !errors.Is(err, io.EOF) {
		t.Fatalf("second ReadFrame = %v, want io.EOF", err)
	}
	if err := WriteFrame(io.Discard, bytes.Repeat([]byte{'a'}, MaxFrameBytes)); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("WriteFrame oversize = %v, want ErrFrameTooLarge", err)
	}
}

func TestReadFrameLimitsAndBlankLines(t *testing.T) {
	exact := `{"pad":"` + strings.Repeat("a", MaxFrameBytes-len(`{"pad":""}`)) + `"}`
	if len(exact) != MaxFrameBytes {
		t.Fatalf("test frame length = %d, want %d", len(exact), MaxFrameBytes)
	}
	line, err := ReadFrame(bufio.NewReader(strings.NewReader(exact + "\n")))
	if err != nil || len(line) != MaxFrameBytes {
		t.Fatalf("ReadFrame exact limit = %d, %v", len(line), err)
	}

	over := `{"pad":"` + strings.Repeat("a", MaxFrameBytes-len(`{"pad":""}`)+1) + `"}` + "\n"
	if _, err := ReadFrame(bufio.NewReader(strings.NewReader(over))); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("ReadFrame over limit = %v, want ErrFrameTooLarge", err)
	}
	if _, err := ReadFrame(bufio.NewReader(strings.NewReader("{\"id\":1}"))); !errors.Is(err, ErrMalformedFrame) {
		t.Fatalf("ReadFrame unterminated = %v, want ErrMalformedFrame", err)
	}

	r := bufio.NewReader(strings.NewReader("\n\r\n{\"id\":1}\r\n\n"))
	line, err = ReadFrame(r)
	if err != nil || string(line) != `{"id":1}` {
		t.Fatalf("ReadFrame blank/CRLF = %q, %v", line, err)
	}
	if _, err := ReadFrame(r); !errors.Is(err, io.EOF) {
		t.Fatalf("ReadFrame after blank lines = %v, want io.EOF", err)
	}
}

func TestDecodeFrame(t *testing.T) {
	req, err := DecodeFrame([]byte(`{"id":7,"method":"ping","params":{},"futureField":true}`))
	if err != nil || req.Kind != FrameRequest || req.Request.ID != 7 || req.Request.Method != MethodPing {
		t.Fatalf("DecodeFrame request = %+v, %v", req, err)
	}

	noID, err := DecodeFrame([]byte(`{"method":"ping"}`))
	if err != nil || noID.Kind != FrameRequest || ValidRequestID(noID.Request.ID) {
		t.Fatalf("DecodeFrame missing-id request = %+v, %v", noID, err)
	}

	resp, err := DecodeFrame([]byte(`{"id":7,"result":{"ok":true},"extra":1}`))
	if err != nil || resp.Kind != FrameResponse || resp.Response.ID != 7 || resp.Response.Error != nil {
		t.Fatalf("DecodeFrame response = %+v, %v", resp, err)
	}

	errResp, err := DecodeFrame([]byte(`{"id":8,"error":{"code":"unauthorized","message":"denied"}}`))
	if err != nil || errResp.Kind != FrameResponse || errResp.Response.Error == nil || errResp.Response.Error.Code != ErrCodeUnauthorized {
		t.Fatalf("DecodeFrame error response = %+v, %v", errResp, err)
	}
	idlessErr, err := DecodeFrame([]byte(`{"error":{"code":"invalid_params","message":"malformed frame"}}`))
	if err != nil || idlessErr.Kind != FrameResponse || idlessErr.Response.Error == nil || idlessErr.Response.ID != 0 {
		t.Fatalf("DecodeFrame id-less error response = %+v, %v", idlessErr, err)
	}

	ev, err := DecodeFrame([]byte(`{"event":"connection","params":{"state":"connected","selfUserId":"u1","extra":1}}`))
	if err != nil || ev.Kind != FrameEvent || ev.Event.Event != EventConnection {
		t.Fatalf("DecodeFrame event = %+v, %v", ev, err)
	}

	malformed := []string{
		`not-json`, `[]`, `"x"`, `null`, `{"foo":1}`,
		`{"event":""}`, `{"event":"message"}`, `{"event":"message","params":[]}`,
		`{"event":"message","id":1,"params":{}}`,
		`{"event":"message","method":"ping","params":{}}`,
		`{"id":1,"method":"ping","result":{}}`,
		`{"id":1,"result":{},"error":{"code":"x"}}`,
		`{"method":"ping","params":[]}`,
		`{"id":1,"result":[]}`,
		`{"id":1,"error":{}}`,
		`{"id":1,"error":{"code":""}}`,
		`{"id":1,"error":{"code":"internal","message":"x","data":[]}}`,
		`{"id":1.5,"method":"ping"}`,
		`{"id":1}`,
		`{"method":"ping"} trailing`,
	}
	for _, line := range malformed {
		if _, err := DecodeFrame([]byte(line)); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("DecodeFrame(%s) = %v, want ErrMalformedFrame", line, err)
		}
	}
	if _, err := DecodeFrame([]byte{0xff, 0xfe}); !errors.Is(err, ErrMalformedFrame) {
		t.Fatalf("DecodeFrame invalid UTF-8 = %v, want ErrMalformedFrame", err)
	}
	if _, err := DecodeFrame([]byte(strings.Repeat(" ", MaxFrameBytes+1))); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("DecodeFrame oversize = %v, want ErrFrameTooLarge", err)
	}
}

func TestMessageEventPreservesRawContent(t *testing.T) {
	content := `{"text":"你好 😀 \"quoted\" \\ path","n":1}`
	in := MessageData{
		ObjectName:       ObjectNameTeam,
		FromUserID:       "u_2002",
		ToUserID:         "u_1001",
		TargetID:         "u_1002",
		ConversationType: 1,
		MessageUID:       "MU-1",
		Content:          content,
		ReceivedAt:       "2026-12-22T12:00:01.123Z",
	}
	params, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Event{Event: EventMessage, Params: params}); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
	line, err := ReadFrame(bufio.NewReader(&buf))
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	frame, err := DecodeFrame(line)
	if err != nil || frame.Kind != FrameEvent || frame.Event.Event != EventMessage {
		t.Fatalf("DecodeFrame = %+v, %v", frame, err)
	}
	var out MessageData
	if err := json.Unmarshal(frame.Event.Params, &out); err != nil {
		t.Fatalf("unmarshal message data: %v", err)
	}
	if out.Content != content {
		t.Fatalf("content changed: got %q, want %q", out.Content, content)
	}
	if out != in {
		t.Fatalf("message data = %+v, want %+v", out, in)
	}

	// Optional toUserId/messageUId are omitted when empty; targetId stays
	// present even when empty; unknown fields are ignored.
	minimal := MessageData{ObjectName: ObjectNameText, FromUserID: "u1", Content: `{}`, ReceivedAt: "2026-12-22T12:00:00Z"}
	raw, _ := json.Marshal(minimal)
	if strings.Contains(string(raw), "messageUId") || strings.Contains(string(raw), "toUserId") {
		t.Fatalf("optional fields should be omitted: %s", raw)
	}
	if !strings.Contains(string(raw), `"targetId":""`) {
		t.Fatalf("targetId must be present even when empty: %s", raw)
	}
}

func TestHelloAndResultWireShapes(t *testing.T) {
	hello := HelloParams{
		ProtocolVersion: ProtocolVersion,
		Client:          ClientInfo{Name: "xuangene", Version: "2.0.0", PID: 42},
		AppKey:          "test-appkey",
		UserID:          "u_1001",
		Token:           "rc-token-A",
		Auth:            "hub-secret-fixture",
		Subscribe:       []string{ObjectNameTeam},
	}
	raw, err := json.Marshal(hello)
	if err != nil {
		t.Fatalf("marshal hello: %v", err)
	}
	var roundTrip HelloParams
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatalf("unmarshal hello: %v", err)
	}
	if roundTrip.ProtocolVersion != 1 || roundTrip.Client.Name != "xuangene" || roundTrip.Client.PID != 42 ||
		roundTrip.AppKey != "test-appkey" || roundTrip.UserID != "u_1001" || roundTrip.Token != "rc-token-A" ||
		roundTrip.Auth != "hub-secret-fixture" || len(roundTrip.Subscribe) != 1 || roundTrip.Subscribe[0] != ObjectNameTeam {
		t.Fatalf("hello round-trip = %+v", roundTrip)
	}
	for _, key := range []string{`"protocolVersion":1`, `"client":`, `"appKey":`, `"userId":`, `"token":`, `"auth":`, `"subscribe":`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("hello JSON missing %s: %s", key, raw)
		}
	}

	pm := ProtocolMismatchData{ProtocolVersion: 2, HubVersion: "2.0.0", SupportedProtocolVersion: 1}
	pmRaw, _ := json.Marshal(pm)
	errFrame := Response{ID: 1, Error: &Error{Code: ErrCodeProtocolMismatch, Message: "protocol version mismatch", Data: pmRaw}}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, errFrame); err != nil {
		t.Fatalf("WriteFrame error: %v", err)
	}
	line, _ := ReadFrame(bufio.NewReader(&buf))
	decoded, err := DecodeFrame(line)
	if err != nil || decoded.Response.Error == nil || decoded.Response.Error.Code != ErrCodeProtocolMismatch {
		t.Fatalf("decoded mismatch = %+v, %v", decoded, err)
	}
	var gotData ProtocolMismatchData
	if err := json.Unmarshal(decoded.Response.Error.Data, &gotData); err != nil {
		t.Fatalf("unmarshal mismatch data: %v", err)
	}
	if gotData != pm {
		t.Fatalf("mismatch data = %+v, want %+v", gotData, pm)
	}

	helloResp, _ := json.Marshal(HelloResult{ProtocolVersion: 1, HubVersion: "2.0.0", UserID: "u_1001", ConnectionState: StateConnecting})
	if !strings.Contains(string(helloResp), `"connectionState":"connecting"`) {
		t.Fatalf("hello result = %s", helloResp)
	}
	okRaw, _ := json.Marshal(OKResult{OK: true})
	if string(okRaw) != `{"ok":true}` {
		t.Fatalf("ok result = %s", okRaw)
	}
	updateRaw, _ := json.Marshal(UpdateTokenResult{OK: true, Changed: true, ConnectionState: StateConnecting})
	if string(updateRaw) != `{"ok":true,"changed":true,"connectionState":"connecting"}` {
		t.Fatalf("updateToken result = %s", updateRaw)
	}
}
