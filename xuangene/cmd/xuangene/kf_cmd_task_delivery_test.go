package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const (
	kfTaskDeliveryTestDaemonID = "1a2b3c4d-0001-4000-8000-000000000101"
	kfTaskDeliveryTestMsgID    = "1a2b3c4d-0007-4000-8000-000000000107"
)

type kfTaskDeliveryCaptured struct {
	Method string
	Path   string
	Query  string
	Auth   string
	WS     string
	Body   map[string]any
}

func kfTaskDeliveryTestSetup(t *testing.T, handler http.HandlerFunc) *kfTaskDeliveryCaptured {
	t.Helper()
	setTestHome(t)
	t.Setenv("XUANGENE_TOKEN", "mul_test-token")
	t.Setenv("XUANGENE_WORKSPACE_ID", "")
	t.Setenv("XUANGENE_SERVER_URL", "")
	t.Setenv("XUANGENE_DAEMON_ID", kfTaskDeliveryTestDaemonID)
	t.Setenv("XUANGENE_AGENT_ID", "")
	t.Setenv("XUANGENE_TASK_ID", "")
	t.Setenv("XUANGENE_DAEMON_PORT", "")
	captured := &kfTaskDeliveryCaptured{}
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

func newKfTaskDeliveriesTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "deliveries"}
	cmd.Flags().String("output", "json", "")
	cmd.Flags().String("workspace-id", "", "")
	return cmd
}

func newKfTaskDeliveryAckTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "delivery-ack"}
	cmd.Flags().String("lease-token", "", "")
	cmd.Flags().String("status", "", "")
	cmd.Flags().String("code", "", "")
	cmd.Flags().String("error", "", "")
	cmd.Flags().Bool("retryable", false, "")
	cmd.Flags().String("output", "json", "")
	cmd.Flags().String("workspace-id", "", "")
	return cmd
}

func TestKfTaskDeliveryCommands_ExistInTree(t *testing.T) {
	for _, path := range [][]string{
		{"task", "deliveries"},
		{"task", "delivery-ack"},
	} {
		if _, _, errMsg := kfResolveProtocolCommand(path); errMsg != "" {
			t.Fatalf("command %v not in tree: %s", path, errMsg)
		}
	}
}

func TestKfTaskDeliveries_Success(t *testing.T) {
	capReq := kfTaskDeliveryTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"deliveries": []any{map[string]any{
				"messageId":   kfTaskDeliveryTestMsgID,
				"workspaceId": "ws-test",
				"leaseToken":  "lease-1",
				"injectText":  "hello",
			}},
		})
	})
	cmd := newKfTaskDeliveriesTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test"})
	out, err := captureStdout(t, func() error { return runKfTaskDeliveries(cmd, nil) })
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if capReq.Method != http.MethodPost || capReq.Path != "/api/kf/task-deliveries/claim" {
		t.Fatalf("request = %s %s", capReq.Method, capReq.Path)
	}
	if !strings.Contains(capReq.Query, "daemon_id="+kfTaskDeliveryTestDaemonID) {
		t.Fatalf("query = %q", capReq.Query)
	}
	if capReq.WS != "ws-test" || capReq.Auth != "Bearer mul_test-token" {
		t.Fatalf("headers ws=%q auth=%q", capReq.WS, capReq.Auth)
	}
	if len(capReq.Body) != 0 {
		t.Fatalf("claim body want {}, got %v", capReq.Body)
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("stdout not JSON: %v\n%s", err, out)
	}
	arr, _ := resp["deliveries"].([]any)
	if len(arr) != 1 || arr[0].(map[string]any)["workspaceId"] != "ws-test" {
		t.Fatalf("resp = %v", resp)
	}
}

func TestKfTaskDeliveryAck_DeliveredBodyAndPath(t *testing.T) {
	capReq := kfTaskDeliveryTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"messageId": kfTaskDeliveryTestMsgID, "status": "delivered"})
	})
	cmd := newKfTaskDeliveryAckTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{
		"workspace-id": "ws-test", "lease-token": "lease-1", "status": "delivered",
	})
	out, err := captureStdout(t, func() error {
		return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if capReq.Method != http.MethodPost || capReq.Path != "/api/kf/task-deliveries/"+kfTaskDeliveryTestMsgID+"/ack" {
		t.Fatalf("request = %s %s", capReq.Method, capReq.Path)
	}
	if !strings.Contains(capReq.Query, "daemon_id="+kfTaskDeliveryTestDaemonID) {
		t.Fatalf("query = %q", capReq.Query)
	}
	if capReq.WS != "ws-test" || capReq.Auth != "Bearer mul_test-token" {
		t.Fatalf("headers ws=%q auth=%q", capReq.WS, capReq.Auth)
	}
	if capReq.Body["leaseToken"] != "lease-1" || capReq.Body["status"] != "delivered" {
		t.Fatalf("body = %v", capReq.Body)
	}
	for _, forbidden := range []string{"code", "error", "retryable"} {
		if _, has := capReq.Body[forbidden]; has {
			t.Fatalf("delivered body must not carry %q: %v", forbidden, capReq.Body)
		}
	}
	if !strings.Contains(out, `"status": "delivered"`) && !strings.Contains(out, `"status":"delivered"`) {
		t.Fatalf("stdout = %q", out)
	}
}

func TestKfTaskDeliveryAck_FailedRetryableTrueAllowsEmptyCode(t *testing.T) {
	capReq := kfTaskDeliveryTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"messageId": kfTaskDeliveryTestMsgID, "status": "queued"})
	})
	cmd := newKfTaskDeliveryAckTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{
		"workspace-id": "ws-test", "lease-token": "lease-1", "status": "failed", "retryable": "true",
	})
	if _, err := captureStdout(t, func() error {
		return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if capReq.Body["status"] != "failed" || capReq.Body["retryable"] != true {
		t.Fatalf("body = %v", capReq.Body)
	}
	if code, ok := capReq.Body["code"]; ok && code != "" {
		t.Fatalf("retryable=true code must be empty/absent, got %v", code)
	}
}

func TestKfTaskDeliveryAck_FailedRetryableFalseCarriesCodeError(t *testing.T) {
	capReq := kfTaskDeliveryTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"messageId": kfTaskDeliveryTestMsgID, "status": "failed"})
	})
	cmd := newKfTaskDeliveryAckTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{
		"workspace-id": "ws-test", "lease-token": "lease-1", "status": "failed",
		"retryable": "false", "code": "NOT_FOUND", "error": "会话已删除",
	})
	if _, err := captureStdout(t, func() error {
		return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if capReq.Body["status"] != "failed" || capReq.Body["retryable"] != false ||
		capReq.Body["code"] != "NOT_FOUND" || capReq.Body["error"] != "会话已删除" {
		t.Fatalf("body = %v", capReq.Body)
	}
}

func TestKfTaskDelivery_ValidationUsageErrors(t *testing.T) {
	requestSeen := false
	kfTaskDeliveryTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		requestSeen = true
		w.WriteHeader(http.StatusInternalServerError)
	})
	tooLongCode := strings.Repeat("A", 65)
	cases := []struct {
		name string
		run  func() error
	}{
		{"deliveries args", func() error {
			cmd := newKfTaskDeliveriesTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test"})
			return runKfTaskDeliveries(cmd, []string{"extra"})
		}},
		{"ack no args", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "delivered"})
			return runKfTaskDeliveryAck(cmd, nil)
		}},
		{"ack two args", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "delivered"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID, kfTaskDeliveryTestMsgID})
		}},
		{"ack bad message id", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "delivered"})
			return runKfTaskDeliveryAck(cmd, []string{"not-uuid"})
		}},
		{"ack missing lease", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "status": "delivered"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack bad status", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "queued"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack failed missing retryable", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "failed", "code": "NOT_FOUND"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack retryable false missing code", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "failed", "retryable": "false"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack retryable false bad code lowercase", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "failed", "retryable": "false", "code": "not_found"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack retryable false code too long", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "failed", "retryable": "false", "code": tooLongCode})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack retryable true bad code", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "failed", "retryable": "true", "code": "bad-code"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack delivered with code", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "delivered", "code": "X"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack delivered with retryable", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "delivered", "retryable": "true"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
		}},
		{"ack delivered with error", func() error {
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "delivered", "error": "x"})
			return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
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
	if requestSeen {
		t.Fatal("usage validation must reject before sending any request")
	}
}

func TestKfTaskDelivery_NoDaemonID(t *testing.T) {
	kfTaskDeliveryTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("must not call server without daemon id")
	})
	t.Setenv("XUANGENE_DAEMON_ID", "")
	cmd := newKfTaskDeliveriesTestCmd()
	kfSetTestFlags(t, cmd, map[string]string{"workspace-id": "ws-test"})
	_, err := captureStdout(t, func() error { return runKfTaskDeliveries(cmd, nil) })
	if err == nil {
		t.Fatal("expected daemon-unavailable")
	}
	body, exit := kfTaskErrorBody(err)
	if body.Code != "daemon-unavailable" || exit != 4 {
		t.Fatalf("got code=%q exit=%d msg=%q", body.Code, exit, body.Message)
	}

	ackCmd := newKfTaskDeliveryAckTestCmd()
	kfSetTestFlags(t, ackCmd, map[string]string{"workspace-id": "ws-test", "lease-token": "l", "status": "delivered"})
	_, err = captureStdout(t, func() error { return runKfTaskDeliveryAck(ackCmd, []string{kfTaskDeliveryTestMsgID}) })
	if err == nil {
		t.Fatal("expected daemon-unavailable for ack")
	}
	body, exit = kfTaskErrorBody(err)
	if body.Code != "daemon-unavailable" || exit != 4 {
		t.Fatalf("ack got code=%q exit=%d msg=%q", body.Code, exit, body.Message)
	}
}

func TestKfTaskDelivery_NoWorkspace(t *testing.T) {
	kfTaskDeliveryTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Workspace-ID") == "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"workspace_id or workspace_slug is required"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	cmd := newKfTaskDeliveriesTestCmd()
	_, err := captureStdout(t, func() error { return runKfTaskDeliveries(cmd, nil) })
	if err == nil {
		t.Fatal("expected usage error without workspace")
	}
	body, exit := kfTaskErrorBody(err)
	if body.Code != "usage" || exit != 2 {
		t.Fatalf("got code=%q exit=%d msg=%q", body.Code, exit, body.Message)
	}
}

func TestKfTaskDelivery_ServerErrorMapping(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		respBody string
		wantCode string
		wantExit int
	}{
		{"not found", http.StatusNotFound, `{"code":"not-found","error":"gone"}`, "not-found", 6},
		{"conflict", http.StatusConflict, `{"code":"conflict","error":"lease mismatch"}`, "conflict", 3},
		{"server", http.StatusInternalServerError, `{"code":"server","error":"boom"}`, "server", 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kfTaskDeliveryTestSetup(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.respBody))
			})
			cmd := newKfTaskDeliveryAckTestCmd()
			kfSetTestFlags(t, cmd, map[string]string{
				"workspace-id": "ws-test", "lease-token": "l", "status": "delivered",
			})
			_, err := captureStdout(t, func() error {
				return runKfTaskDeliveryAck(cmd, []string{kfTaskDeliveryTestMsgID})
			})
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
