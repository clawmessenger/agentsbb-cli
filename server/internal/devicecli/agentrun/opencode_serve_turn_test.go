package agentrun

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/activity"
)

func makeOpencodeFakeExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if strings.ContainsAny(exe, " \t") {
			t.Skip("test executable path contains spaces; cannot build cmd shim")
		}
		path := filepath.Join(t.TempDir(), "fake-opencode.cmd")
		content := "@echo off\r\n" + exe + " -test.run=^TestOpencodeServeHelperProcess$\r\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := filepath.Join(t.TempDir(), "fake-opencode")
	content := "#!/bin/sh\nexec \"" + strings.ReplaceAll(exe, "\"", "\\\"") + "\" -test.run=^TestOpencodeServeHelperProcess$\n"
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func opencodeHelperRecord(line string) {
	path := os.Getenv("AGENTSBB_OC_RECORD")
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = file.WriteString(line + "\n")
	_ = file.Close()
}

func opencodeHelperHubServer(mux *http.ServeMux, mode string) *serveSSEHub {
	hub := newServeSSEHub()
	mux.HandleFunc("/event", hub.handler)
	if mode == "2x" {
		mux.HandleFunc("/api/event", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("authorization") != V2AuthHeader("secretpass") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			hub.handler(w, r)
		})
	}
	return hub
}

func opencodeHelperMain(mode string) int {
	opencodeHelperRecord("started")
	opencodeHelperRecord("config=" + os.Getenv("OPENCODE_CONFIG"))
	opencodeHelperRecord("xdg=" + os.Getenv("XDG_CONFIG_HOME"))
	opencodeHelperRecord(fmt.Sprintf("server_password_set=%v", os.Getenv("OPENCODE_SERVER_PASSWORD") != ""))
	if mode == "exit" {
		_, _ = fmt.Fprintln(os.Stderr, "serve boom")
		return 1
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 2
	}
	baseURL := "http://" + listener.Addr().String()
	mux := http.NewServeMux()
	hub := opencodeHelperHubServer(mux, mode)

	if mode == "2x" {
		auth := func(w http.ResponseWriter, r *http.Request) bool {
			if r.Header.Get("authorization") != V2AuthHeader("secretpass") {
				w.WriteHeader(http.StatusUnauthorized)
				return false
			}
			return true
		}
		mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			_, _ = io.WriteString(w, `{"data":{"id":"sess-v2"}}`)
		})
		mux.HandleFunc("/api/session/sess-v2/prompt", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			text, _ := body["text"].(string)
			opencodeHelperRecord("prompt:" + text)
			if !hub.waitReady() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			hub.send("", `{"type":"session.reasoning.delta","data":{"sessionID":"sess-v2","delta":"想"}}`)
			hub.send("", `{"type":"session.tool.input.started","data":{"id":"c1","name":"bash"}}`)
			hub.send("", `{"type":"session.tool.input.ended","data":{"id":"c1","text":"{\"command\":\"ls\"}"}}`)
			hub.send("", `{"type":"session.tool.success","data":{"id":"c1","content":[{"type":"text","text":"ok"}]}}`)
			hub.send("", `{"type":"session.text.delta","data":{"sessionID":"sess-v2","delta":"v2正文"}}`)
			hub.send("", `{"type":"session.execution.succeeded","data":{"sessionID":"sess-v2"}}`)
			_, _ = io.WriteString(w, `{"data":{}}`)
		})
		mux.HandleFunc("/api/session/sess-v2/interrupt", func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r) {
				return
			}
			opencodeHelperRecord("interrupt")
			_, _ = io.WriteString(w, `{}`)
		})
	} else {
		mux.HandleFunc("/session", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"id":"sess-1"}`)
		})
		mux.HandleFunc("/session/sess-1/message", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			text := ""
			if parts, ok := body["parts"].([]interface{}); ok && len(parts) > 0 {
				text, _ = parts[0].(map[string]interface{})["text"].(string)
			}
			opencodeHelperRecord("prompt:" + text)
			if !hub.waitReady() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			hub.send("message.part.delta", `{"properties":{"sessionID":"sess-1","partID":"p1","delta":"你"}}`)
			hub.send("message.part.updated", `{"properties":{"sessionID":"sess-1","part":{"id":"p1","type":"text"}}}`)
			hub.send("message.part.delta", `{"properties":{"sessionID":"sess-1","partID":"p1","delta":"好世界"}}`)
			hub.send("session.idle", `{"properties":{"sessionID":"sess-1"}}`)
			_, _ = io.WriteString(w, `{"info":{"tokens":{"input":1,"output":2,"reasoning":0}},"parts":[{"type":"text","text":"你好世界"}]}`)
		})
	}
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	fmt.Printf("opencode server listening on %s\n", baseURL)
	if mode == "2x" {
		time.Sleep(100 * time.Millisecond)
		fmt.Println("server password secretpass")
	}
	select {}
}

func TestOpencodeServeHelperProcess(t *testing.T) {
	mode := os.Getenv("AGENTSBB_OC_HELPER")
	if mode == "" {
		return
	}
	os.Exit(opencodeHelperMain(mode))
}

func TestOpencodeServeTurnProcessLifecycleAndFallback(t *testing.T) {
	stateDir := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("AGENTSBB_HOME", stateDir)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("AGENTSBB_OPENCODE_SERVER", "")
	t.Setenv("CLAWMESSENGER_OPENCODE_SERVER", "")
	t.Setenv("AGENTSBB_OPENCODE_FULL_CONFIG", "0")
	t.Setenv("CLAWMESSENGER_OPENCODE_FULL_CONFIG", "")
	t.Setenv("OPENCODE_CONFIG", "")
	t.Setenv("AGENTSBB_OPENCODE_CONFIG", "")
	t.Setenv("CLAWMESSENGER_OPENCODE_CONFIG", "")
	t.Setenv("OPENCODE_SERVER_PASSWORD", "strip-me")
	if err := os.MkdirAll(filepath.Join(xdg, "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "opencode", "opencode.json"), []byte(`{"model":"quukk/glm-5.2","plugin":["x"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	workspace := makeOpencodeFakeExecutable(t)

	t.Run("1x", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "record.txt")
		t.Setenv("AGENTSBB_OC_HELPER", "1x")
		t.Setenv("AGENTSBB_OC_RECORD", record)
		var chunks []string
		out, err := runOpenCodeServerTurn(context.Background(), TurnOptions{
			ExecPath: workspace, AgentName: "opencode", AgentIdentity: "opencode",
			Prompt: "你好", BehaviorPrompt: "规则", Timeout: 5 * time.Second,
			OnChunk: func(delta string) { chunks = append(chunks, delta) },
		})
		if err != nil || out != "你好世界" || strings.Join(chunks, "") != "你好世界" {
			t.Fatalf("1x out=%q chunks=%v err=%v", out, chunks, err)
		}
		recordText := readACPRecord(t, record)
		expectedConfig := filepath.Join(stateDir, "opencode-device-opencode.json")
		if !strings.Contains(recordText, "config="+expectedConfig) || !strings.Contains(recordText, "prompt:你好") ||
			!strings.Contains(recordText, "server_password_set=false") {
			t.Fatalf("1x record = %q", recordText)
		}
		if _, err := os.Stat(expectedConfig); err != nil {
			t.Fatalf("derived serve config missing: %v", err)
		}
	})

	t.Run("2x", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "record.txt")
		t.Setenv("AGENTSBB_OC_HELPER", "2x")
		t.Setenv("AGENTSBB_OC_RECORD", record)
		var chunks, reasoning []string
		var steps []activity.Step
		out, err := runOpenCodeServerTurn(context.Background(), TurnOptions{
			ExecPath: workspace, AgentName: "opencode", AgentIdentity: "opencode",
			Prompt: "你好", BehaviorPrompt: "规则", Timeout: 5 * time.Second,
			OnChunk:          func(delta string) { chunks = append(chunks, delta) },
			OnReasoningChunk: func(delta string) { reasoning = append(reasoning, delta) },
			OnActivity:       func(list []activity.Step) { steps = append([]activity.Step(nil), list...) },
		})
		if err != nil || out != "v2正文" || strings.Join(chunks, "") != "v2正文" ||
			strings.Join(reasoning, "") != "想" {
			t.Fatalf("2x out=%q chunks=%v reasoning=%v err=%v", out, chunks, reasoning, err)
		}
		if len(steps) == 0 || steps[len(steps)-1].ID != "c1" || steps[len(steps)-1].Status != activity.StatusDone {
			t.Fatalf("2x activity = %+v", steps)
		}
		recordText := readACPRecord(t, record)
		if !strings.Contains(recordText, "prompt:你好") || !strings.Contains(recordText, "config="+filepath.Join(stateDir, "opencode-device-opencode.json")) {
			t.Fatalf("2x record = %q", recordText)
		}
		if xdgHome := deviceOpencodeConfigXDGHome("opencode", false, false); !strings.Contains(recordText, "xdg="+xdgHome) {
			t.Fatalf("2x xdg env missing %q in record = %q", xdgHome, recordText)
		}
		if strings.Contains(recordText, "interrupt") {
			t.Fatalf("successful 2x turn should not interrupt: %q", recordText)
		}
	})

	t.Run("exit-and-fallback", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "record.txt")
		t.Setenv("AGENTSBB_OC_HELPER", "exit")
		t.Setenv("AGENTSBB_OC_RECORD", record)
		_, err := runOpenCodeServerTurn(context.Background(), TurnOptions{
			ExecPath: workspace, AgentName: "opencode", AgentIdentity: "opencode", Prompt: "hi", Timeout: 5 * time.Second,
		})
		if err == nil || !strings.Contains(err.Error(), "opencode serve exited with code 1: serve boom") || !IsServeStartupFailure(err) {
			t.Fatalf("exit err = %v", err)
		}
		called := false
		out, err := runAgentTurn(context.Background(), TurnOptions{
			ExecPath: workspace, AgentName: "opencode", AgentIdentity: "opencode", Prompt: "hi", Timeout: 5 * time.Second,
		}, func(_ context.Context, opts TurnOptions) (string, error) {
			called = true
			if opts.AgentName != "opencode" || opts.Prompt != "hi" {
				t.Errorf("fallback opts = %+v", opts)
			}
			return "headless ok", nil
		})
		if err != nil || !called || out != "headless ok" {
			t.Fatalf("fallback called=%v out=%q err=%v", called, out, err)
		}
	})

	t.Run("disabled-uses-headless", func(t *testing.T) {
		t.Setenv("AGENTSBB_OPENCODE_SERVER", "0")
		called := false
		out, err := runAgentTurn(context.Background(), TurnOptions{
			ExecPath: workspace, AgentName: "opencode", Prompt: "hi", Timeout: 5 * time.Second,
		}, func(context.Context, TurnOptions) (string, error) {
			called = true
			return "headless direct", nil
		})
		if err != nil || !called || out != "headless direct" {
			t.Fatalf("disabled called=%v out=%q err=%v", called, out, err)
		}
	})
}
