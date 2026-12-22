package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

const (
	kfWorkflowTestIssueID = "1a2b3c4d-0003-4000-8000-000000000103"
	kfWorkflowTestAgentID = "1a2b3c4d-0005-4000-8000-000000000105"
	kfWorkflowTestMsgID   = "1a2b3c4d-0007-4000-8000-000000000107"
)

type kfWorkflowCapturedReq struct {
	Method string
	Path   string
	Query  string
	Auth   string
	WS     string
	Body   map[string]any
}

func kfWorkflowTestSetup(t *testing.T, handler http.HandlerFunc) *kfWorkflowCapturedReq {
	t.Helper()
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "mul_test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", "")
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_AGENT_ID", "")
	t.Setenv("XUANGENE_TASK_ID", "")
	t.Setenv("XUANGENE_DAEMON_PORT", "")
	captured := &kfWorkflowCapturedReq{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.Method = r.Method
		captured.Path = r.URL.Path
		captured.Query = r.URL.RawQuery
		captured.Auth = r.Header.Get("Authorization")
		captured.WS = r.Header.Get("X-Workspace-ID")
		if r.Body != nil {
			raw, _ := io.ReadAll(r.Body)
			if len(raw) > 0 {
				_ = json.Unmarshal(raw, &captured.Body)
			}
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("XUANGENE_SERVER_URL", srv.URL)
	return captured
}

func newKfWorkflowStructureTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "structure"}
	cmd.Flags().String("issue", "", "")
	cmd.Flags().String("output", "json", "")
	cmd.Flags().String("workspace-id", "", "")
	return cmd
}

func newKfWorkflowSendTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "send"}
	cmd.Flags().String("issue", "", "")
	cmd.Flags().String("to", "", "")
	cmd.Flags().String("content", "", "")
	cmd.Flags().String("content-file", "", "")
	cmd.Flags().String("reply-to", "", "")
	cmd.Flags().String("message-id", "", "")
	cmd.Flags().String("output", "json", "")
	cmd.Flags().String("workspace-id", "", "")
	return cmd
}

func newKfWorkflowReplyTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "reply"}
	cmd.Flags().String("issue", "", "")
	cmd.Flags().String("content", "", "")
	cmd.Flags().String("content-file", "", "")
	cmd.Flags().String("message-id", "", "")
	cmd.Flags().String("output", "json", "")
	cmd.Flags().String("workspace-id", "", "")
	return cmd
}

func newKfWorkflowListTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "list"}
	cmd.Flags().String("issue", "", "")
	cmd.Flags().Int("limit", 50, "")
	cmd.Flags().String("output", "json", "")
	cmd.Flags().String("workspace-id", "", "")
	return cmd
}

func kfSetTestFlags(t *testing.T, cmd *cobra.Command, flags map[string]string) {
	t.Helper()
	for name, value := range flags {
		if err := cmd.Flags().Set(name, value); err != nil {
			t.Fatalf("set --%s %q: %v", name, value, err)
		}
	}
}

func TestKfWorkflowCommands_ExistInTree(t *testing.T) {
	for _, path := range [][]string{
		{"workflow", "structure"},
		{"workflow", "message", "send"},
		{"workflow", "message", "reply"},
		{"workflow", "message", "list"},
	} {
		if _, _, errMsg := kfResolveProtocolCommand(path); errMsg != "" {
			t.Fatalf("command %v not in tree: %s", path, errMsg)
		}
	}
	if !kfInvokedTaskCommand([]string{"xuangene", "workflow", "structure"}) {
		t.Fatal("kfInvokedTaskCommand must intercept workflow subtree")
	}
	if !kfInvokedTaskCommand([]string{"xuangene", "task", "list"}) {
		t.Fatal("kfInvokedTaskCommand must still intercept task subtree")
	}
	if kfInvokedTaskCommand([]string{"xuangene", "issue", "list"}) {
		t.Fatal("kfInvokedTaskCommand must not intercept other commands")
	}
}

func TestKfWorkflowStructure_Success(t *testing.T) {
	capReq := kfWorkflowTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"self":   map[string]any{"agentId": kfWorkflowTestAgentID},
			"agents": []any{map[string]any{"agentId": kfWorkflowTestAgentID}},
			"nodes":  []any{},
			"edges":  []any{},
		})
	})
	cmd := newKfWorkflowStructureTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{
		"issue": kfWorkflowTestIssueID, "workspace-id": "ws-test",
	})
	out, err := captureStdout(t, func() error { return runKfWorkflowStructure(cmd, nil) })
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if capReq.Method != http.MethodGet || capReq.Path != "/api/kf/workflow-structure" {
		t.Fatalf("request = %s %s", capReq.Method, capReq.Path)
	}
	if !strings.Contains(capReq.Query, "issue_id="+kfWorkflowTestIssueID) {
		t.Fatalf("query = %q", capReq.Query)
	}
	if capReq.Auth != "Bearer mul_test-token" || capReq.WS != "ws-test" {
		t.Fatalf("headers auth=%q ws=%q", capReq.Auth, capReq.WS)
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("stdout not JSON: %v\n%s", err, out)
	}
	if resp["self"].(map[string]any)["agentId"] != kfWorkflowTestAgentID {
		t.Fatalf("resp = %v", resp)
	}
}

func TestKfWorkflowMessageSend_SuccessAndContentRaw(t *testing.T) {
	capReq := kfWorkflowTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"messageId": kfWorkflowTestMsgID, "status": "queued"})
	})
	rawContent := "第一行\\n不是换行\\\\反斜杠\n真实换行"
	generatedID := ""
	cmd := newKfWorkflowSendTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{
		"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID,
		"content": rawContent, "workspace-id": "ws-test",
	})
	if _, err := captureStdout(t, func() error { return runKfWorkflowMessageSend(cmd, nil) }); err != nil {
		t.Fatalf("run send: %v", err)
	}
	if capReq.Method != http.MethodPost || capReq.Path != "/api/kf/workflow-messages" {
		t.Fatalf("request = %s %s", capReq.Method, capReq.Path)
	}
	if capReq.WS != "ws-test" || capReq.Auth != "Bearer mul_test-token" {
		t.Fatalf("headers auth=%q ws=%q", capReq.Auth, capReq.WS)
	}
	if capReq.Body["issueId"] != kfWorkflowTestIssueID || capReq.Body["toAgentId"] != kfWorkflowTestAgentID {
		t.Fatalf("body = %v", capReq.Body)
	}
	if capReq.Body["content"] != rawContent {
		t.Fatalf("content decoded/altered: got %q want %q", capReq.Body["content"], rawContent)
	}
	generatedID, _ = capReq.Body["messageId"].(string)
	if _, err := uuid.Parse(generatedID); err != nil {
		t.Fatalf("generated messageId %q invalid: %v", generatedID, err)
	}

	// --message-id is passed through.
	cmd2 := newKfWorkflowSendTestCmd()
	kfSetTestFlags(t, cmd2, map[string]string{
		"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID,
		"content": "hi", "message-id": kfWorkflowTestMsgID, "workspace-id": "ws-test",
	})
	if _, err := captureStdout(t, func() error { return runKfWorkflowMessageSend(cmd2, nil) }); err != nil {
		t.Fatalf("run send explicit id: %v", err)
	}
	if capReq.Body["messageId"] != kfWorkflowTestMsgID {
		t.Fatalf("explicit messageId not sent: %v", capReq.Body)
	}

	// --reply-to is sent alongside --to.
	cmd3 := newKfWorkflowSendTestCmd()
	kfSetTestFlags(t, cmd3, map[string]string{
		"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID,
		"reply-to": kfWorkflowTestMsgID, "content": "收到", "workspace-id": "ws-test",
	})
	if _, err := captureStdout(t, func() error { return runKfWorkflowMessageSend(cmd3, nil) }); err != nil {
		t.Fatalf("run send with reply-to: %v", err)
	}
	if capReq.Body["toAgentId"] != kfWorkflowTestAgentID || capReq.Body["replyToId"] != kfWorkflowTestMsgID {
		t.Fatalf("send --reply-to body = %v", capReq.Body)
	}
}

func TestKfWorkflowMessageSend_ContentFileVerbatim(t *testing.T) {
	capReq := kfWorkflowTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"messageId": kfWorkflowTestMsgID, "status": "queued"})
	})
	content := "  文件内容\\n带反斜杠\n\n保留首尾空白  "
	path := filepath.Join(t.TempDir(), "msg.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write content file: %v", err)
	}
	cmd := newKfWorkflowSendTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{
		"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID,
		"content-file": path, "workspace-id": "ws-test",
	})
	if _, err := captureStdout(t, func() error { return runKfWorkflowMessageSend(cmd, nil) }); err != nil {
		t.Fatalf("run send file: %v", err)
	}
	if capReq.Body["content"] != content {
		t.Fatalf("file content altered: got %q want %q", capReq.Body["content"], content)
	}
}

func TestKfWorkflowMessageReply_Success(t *testing.T) {
	capReq := kfWorkflowTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"messageId": kfWorkflowTestMsgID, "status": "queued"})
	})
	replyID := uuid.NewString()
	cmd := newKfWorkflowReplyTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{
		"issue": kfWorkflowTestIssueID, "content": "收到", "workspace-id": "ws-test",
	})
	if _, err := captureStdout(t, func() error { return runKfWorkflowMessageReply(cmd, []string{replyID}) }); err != nil {
		t.Fatalf("run reply: %v", err)
	}
	if capReq.Method != http.MethodPost || capReq.Path != "/api/kf/workflow-messages" {
		t.Fatalf("request = %s %s", capReq.Method, capReq.Path)
	}
	if capReq.Body["issueId"] != kfWorkflowTestIssueID || capReq.Body["replyToId"] != replyID || capReq.Body["content"] != "收到" {
		t.Fatalf("reply body = %v", capReq.Body)
	}
	if _, hasTo := capReq.Body["toAgentId"]; hasTo {
		t.Fatalf("reply body must omit toAgentId: %v", capReq.Body)
	}
	if id, _ := capReq.Body["messageId"].(string); id == "" {
		t.Fatalf("reply body missing messageId: %v", capReq.Body)
	}
}

func TestKfWorkflowMessageList_Success(t *testing.T) {
	capReq := kfWorkflowTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"messages": []any{}})
	})
	cmd := newKfWorkflowListTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{
		"issue": kfWorkflowTestIssueID, "limit": "7", "workspace-id": "ws-test",
	})
	if _, err := captureStdout(t, func() error { return runKfWorkflowMessageList(cmd, nil) }); err != nil {
		t.Fatalf("run list: %v", err)
	}
	if capReq.Method != http.MethodGet || capReq.Path != "/api/kf/workflow-messages" {
		t.Fatalf("request = %s %s", capReq.Method, capReq.Path)
	}
	if !strings.Contains(capReq.Query, "issue_id="+kfWorkflowTestIssueID) || !strings.Contains(capReq.Query, "limit=7") {
		t.Fatalf("query = %q", capReq.Query)
	}
}

func TestKfWorkflowValidation_UsageErrors(t *testing.T) {
	kfWorkflowTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	tooLong := strings.Repeat("字", 4001)
	tmpFile := filepath.Join(t.TempDir(), "empty.txt")
	_ = os.WriteFile(tmpFile, []byte("   \n\t"), 0o600)

	cases := []struct {
		name string
		run  func() error
	}{
		{"send both content", func() error {
			cmd := newKfWorkflowSendTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID, "content": "hi", "content-file": tmpFile, "workspace-id": "ws-test"})
			return runKfWorkflowMessageSend(cmd, nil)
		}},
		{"send neither content", func() error {
			cmd := newKfWorkflowSendTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID, "workspace-id": "ws-test"})
			return runKfWorkflowMessageSend(cmd, nil)
		}},
		{"send too long", func() error {
			cmd := newKfWorkflowSendTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID, "content": tooLong, "workspace-id": "ws-test"})
			return runKfWorkflowMessageSend(cmd, nil)
		}},
		{"send blank content", func() error {
			cmd := newKfWorkflowSendTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID, "content": "  \n ", "workspace-id": "ws-test"})
			return runKfWorkflowMessageSend(cmd, nil)
		}},
		{"send missing to", func() error {
			cmd := newKfWorkflowSendTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "content": "hi", "workspace-id": "ws-test"})
			return runKfWorkflowMessageSend(cmd, nil)
		}},
		{"send bad message-id", func() error {
			cmd := newKfWorkflowSendTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID, "content": "hi", "message-id": "not-a-uuid", "workspace-id": "ws-test"})
			return runKfWorkflowMessageSend(cmd, nil)
		}},
		{"send missing workspace", func() error {
			cmd := newKfWorkflowSendTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "to": kfWorkflowTestAgentID, "content": "hi"})
			return runKfWorkflowMessageSend(cmd, nil)
		}},
		{"reply wrong arg count", func() error {
			cmd := newKfWorkflowReplyTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "content": "hi", "workspace-id": "ws-test"})
			return runKfWorkflowMessageReply(cmd, []string{})
		}},
		{"reply too many args", func() error {
			cmd := newKfWorkflowReplyTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "content": "hi", "workspace-id": "ws-test"})
			return runKfWorkflowMessageReply(cmd, []string{kfWorkflowTestMsgID, kfWorkflowTestMsgID})
		}},
		{"reply blank file", func() error {
			cmd := newKfWorkflowReplyTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "content-file": tmpFile, "workspace-id": "ws-test"})
			return runKfWorkflowMessageReply(cmd, []string{kfWorkflowTestMsgID})
		}},
		{"list bad limit", func() error {
			cmd := newKfWorkflowListTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "limit": "0", "workspace-id": "ws-test"})
			return runKfWorkflowMessageList(cmd, nil)
		}},
		{"structure missing issue", func() error {
			cmd := newKfWorkflowStructureTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test"})
			return runKfWorkflowStructure(cmd, nil)
		}},
		{"structure missing workspace", func() error {
			cmd := newKfWorkflowStructureTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID})
			return runKfWorkflowStructure(cmd, nil)
		}},
	}
	for _, tc := range cases {
		err := tc.run()
		if err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
		body, exit := kfTaskErrorBody(err)
		if body.Code != "usage" || exit != 2 {
			t.Fatalf("%s: code=%q exit=%d msg=%q", tc.name, body.Code, exit, body.Message)
		}
	}
}

func TestKfWorkflowServerErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		respBody   string
		wantCode   string
		wantExit   int
	}{
		{"conflict", http.StatusConflict, `{"code":"conflict","error":"run terminal"}`, "conflict", 3},
		{"not found", http.StatusNotFound, `{"code":"not-found","error":"gone"}`, "not-found", 6},
		{"usage", http.StatusBadRequest, `{"code":"usage","error":"bad"}`, "usage", 2},
		{"server", http.StatusInternalServerError, `{"code":"server","error":"boom"}`, "server", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kfWorkflowTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.respBody))
			})
			cmd := newKfWorkflowStructureTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"issue": kfWorkflowTestIssueID, "workspace-id": "ws-test"})
			_, err := captureStdout(t, func() error { return runKfWorkflowStructure(cmd, nil) })
			if err == nil {
				t.Fatal("expected error")
			}
			body, exit := kfTaskErrorBody(err)
			if body.Code != tc.wantCode || exit != tc.wantExit {
				t.Fatalf("got code=%q exit=%d msg=%q want %q/%d", body.Code, exit, body.Message, tc.wantCode, tc.wantExit)
			}
		})
	}
}
