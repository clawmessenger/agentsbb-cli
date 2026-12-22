package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var kfGoldenUpdate = flag.Bool("update", false, "rewrite kf task golden files in testdata/")

func kfRenderStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stdout: %v", err)
	}
	os.Stdout = w
	done := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	runErr := fn()
	_ = w.Close()
	os.Stdout = old
	out := <-done
	_ = r.Close()
	return string(out), runErr
}

const (
	kfGoldenDaemonOffline  = "9e1f0c4a-5b27-4d83-8a06-2c7e1f9b4d50"
	kfGoldenDaemonDetached = "3c7d2b95-0e48-4a17-9f62-8b1d5e0c7a94"
	kfGoldenDaemonForeign  = "6f8091a2-3b4c-4d5e-8f60-718293a4b5c6"
	kfGoldenDaemonOnline   = "8d2f5a06-3c71-4b94-9e08-1a6d3f7c2b95"

	kfGoldenTaskShowMin       = "1a2b3c4d-0003-4000-8000-000000000003"
	kfGoldenTaskShowFull      = "1a2b3c4d-0004-4000-8000-000000000004"
	kfGoldenTaskPending       = "1a2b3c4d-0001-4000-8000-000000000001"
	kfGoldenTaskCompleted2    = "1a2b3c4d-0006-4000-8000-000000000006"
	kfGoldenTaskRunning       = "1a2b3c4d-0005-4000-8000-000000000005"
	kfGoldenTaskForeign       = "1a2b3c4d-0007-4000-8000-000000000007"
	kfGoldenTaskOnlinePending = "0d5b3e79-1a64-4c28-9b73-8e2f1a6c4d95"
	kfGoldenTaskOnlineStale   = "9c74e1b3-5f08-4a62-b8d1-7e3c0f5a92b4"
)

type kfRenderErrEntry struct {
	Case     string `json:"case"`
	ExitCode int    `json:"exitCode"`
	Stderr   string `json:"stderr"`
}

func kfRenderRead(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
}

func kfRenderMock(t *testing.T) *httptest.Server {
	t.Helper()
	fixtures := map[string][]byte{}
	for _, name := range []string{
		"task_list.json", "task_list_offline.json", "task_list_detached.json",
		"task_show.json", "task_show_min.json", "task_show_full.json",
		"task_claim.json", "task_bind.json",
	} {
		fixtures[name] = kfRenderRead(t, name)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/workspaces" {
			_, _ = w.Write([]byte(`[{"id":"ws-1","name":"kf-golden","slug":"kf-golden"}]`))
			return
		}
		if r.URL.Path == "/api/kf/tasks" {
			daemonID := r.URL.Query().Get("daemon_id")
			switch daemonID {
			case kfGoldenDaemonOffline:
				_, _ = w.Write(fixtures["task_list_offline.json"])
			case kfGoldenDaemonDetached:
				_, _ = w.Write(fixtures["task_list_detached.json"])
			default:
				_, _ = w.Write(fixtures["task_list.json"])
			}
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/kf/tasks/")
		parts := strings.Split(rest, "/")
		taskID := parts[0]
		action := ""
		if len(parts) > 1 {
			action = parts[1]
		}
		switch action {
		case "claim":
			if taskID == kfGoldenTaskCompleted2 {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"这个任务已经完成了，不能再接手","code":"conflict","taskStatus":"completed"}`))
				return
			}
			_, _ = w.Write(fixtures["task_claim.json"])
			return
		case "bind":
			if taskID == kfGoldenTaskRunning {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"任务已经绑定到另一个会话，换绑需要显式确认","code":"conflict","taskStatus":"running","holder":{"daemonId":"` + kfGoldenDaemonOffline + `","daemonName":"LAPTOP-GOLDEN","sessionId":"ses_golden_old"}}`))
				return
			}
			_, _ = w.Write(fixtures["task_bind.json"])
			return
		}
		if r.Method == http.MethodGet {
			switch taskID {
			case kfGoldenTaskForeign:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found"}`))
			case kfGoldenTaskShowMin:
				_, _ = w.Write(fixtures["task_show_min.json"])
			case kfGoldenTaskShowFull:
				_, _ = w.Write(fixtures["task_show_full.json"])
			default:
				_, _ = w.Write(fixtures["task_show.json"])
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func kfRenderEqualJSON(t *testing.T, label string, got []byte, want []byte) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: decode got: %v (%s)", label, err, got)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("%s: decode want: %v", label, err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if !bytes.Equal(gb, wb) {
		t.Fatalf("%s: output drifted\n got: %s\nwant: %s", label, got, want)
	}
}

func TestKfTaskCLIGoldenContracts(t *testing.T) {
	srv := kfRenderMock(t)
	t.Setenv("XUANGENE_SERVER_URL", srv.URL)
	t.Setenv("XUANGENE_WORKSPACE_ID", "ws-1")
	t.Setenv("XUANGENE_TOKEN", "kf-golden-token")
	t.Setenv("XUANGENE_DAEMON_ID", kfGoldenDaemonOnline)

	runList := func(daemonID, fixture string) {
		t.Helper()
		t.Setenv("XUANGENE_DAEMON_ID", daemonID)
		out, err := kfRenderStdout(t, func() error { return runKfTaskList(taskListCmd, nil) })
		if err != nil {
			t.Fatalf("task list %s: %v", daemonID, err)
		}
		kfRenderEqualJSON(t, "list "+fixture, []byte(out), kfRenderRead(t, fixture))
	}
	runList(kfGoldenDaemonOnline, "task_list.json")
	runList(kfGoldenDaemonOffline, "task_list_offline.json")
	runList(kfGoldenDaemonDetached, "task_list_detached.json")

	runShow := func(daemonID, taskID, fixture string) {
		t.Helper()
		t.Setenv("XUANGENE_DAEMON_ID", daemonID)
		out, err := kfRenderStdout(t, func() error { return runKfTaskShow(taskShowCmd, []string{taskID}) })
		if err != nil {
			t.Fatalf("task show %s: %v", taskID, err)
		}
		kfRenderEqualJSON(t, "show "+fixture, []byte(out), kfRenderRead(t, fixture))
	}
	runShow(kfGoldenDaemonOnline, kfGoldenTaskOnlinePending, "task_show.json")
	runShow(kfGoldenDaemonOffline, kfGoldenTaskShowMin, "task_show_min.json")
	runShow(kfGoldenDaemonOffline, kfGoldenTaskShowFull, "task_show_full.json")

	t.Setenv("XUANGENE_DAEMON_ID", kfGoldenDaemonOnline)
	out, err := kfRenderStdout(t, func() error { return runKfTaskClaim(taskClaimCmd, []string{kfGoldenTaskOnlinePending}) })
	if err != nil {
		t.Fatalf("task claim: %v", err)
	}
	kfRenderEqualJSON(t, "claim", []byte(out), kfRenderRead(t, "task_claim.json"))

	for flagName, value := range map[string]string{
		"session": "ses_7c1e4f920b584d3a", "dir": `D:\work\web`, "prompt-dispatched": "true",
	} {
		if err := taskBindCmd.Flags().Set(flagName, value); err != nil {
			t.Fatalf("set --%s: %v", flagName, err)
		}
	}
	out, err = kfRenderStdout(t, func() error { return runKfTaskBind(taskBindCmd, []string{kfGoldenTaskOnlineStale}) })
	if err != nil {
		t.Fatalf("task bind: %v", err)
	}
	kfRenderEqualJSON(t, "bind", []byte(out), kfRenderRead(t, "task_bind.json"))

	// unbound: no daemon id, no request; golden is compact JSON + newline.
	t.Setenv("XUANGENE_DAEMON_ID", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	unboundRaw, _ := json.Marshal(kfTaskUnboundBody())
	wantUnbound := append(unboundRaw, '\n')
	if got := kfRenderRead(t, "task_unbound.json"); !bytes.Equal(bytes.TrimRight(got, "\n"), bytes.TrimRight(wantUnbound, "\n")) {
		t.Fatalf("task_unbound drifted\n got: %s\nwant: %s", wantUnbound, got)
	}
	out, err = kfRenderStdout(t, func() error { return runKfTaskList(taskListCmd, nil) })
	if err != nil {
		t.Fatalf("task list unbound: %v", err)
	}
	kfRenderEqualJSON(t, "unbound", []byte(out), kfRenderRead(t, "task_unbound.json"))
}

func TestKfTaskCLIErrorContracts(t *testing.T) {
	entries := []kfRenderErrEntry{}
	add := func(caseName string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected an error from the real command path", caseName)
		}
		var buf bytes.Buffer
		code := kfTaskWriteError(&buf, err)
		entries = append(entries, kfRenderErrEntry{Case: caseName, ExitCode: code, Stderr: buf.String()})
	}

	// Reset bind flags mutated by other tests in this package; usage must run
	// before bind flags are set.
	for _, name := range []string{"session", "dir", "prompt-dispatched", "rebind"} {
		if f := taskBindCmd.Flags().Lookup(name); f != nil {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		}
	}
	add("usage", runKfTaskBind(taskBindCmd, []string{kfGoldenTaskRunning}))

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XUANGENE_DAEMON_ID", "")
	add("daemon-unavailable", runKfTaskClaim(taskClaimCmd, []string{kfGoldenTaskPending}))

	srv := kfRenderMock(t)
	boom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer boom.Close()
	t.Setenv("XUANGENE_SERVER_URL", boom.URL)
	t.Setenv("XUANGENE_WORKSPACE_ID", "ws-1")
	t.Setenv("XUANGENE_TOKEN", "kf-golden-token")
	t.Setenv("XUANGENE_DAEMON_ID", kfGoldenDaemonOffline)
	add("server", runKfTaskClaim(taskClaimCmd, []string{kfGoldenTaskPending}))

	t.Setenv("XUANGENE_SERVER_URL", srv.URL)
	add("not-found", runKfTaskClaim(taskClaimCmd, []string{kfGoldenTaskForeign}))
	add("conflict-completed", runKfTaskClaim(taskClaimCmd, []string{kfGoldenTaskCompleted2}))

	for flagName, value := range map[string]string{
		"session": "ses_golden_new", "dir": `D:\work\web`, "prompt-dispatched": "true",
	} {
		if err := taskBindCmd.Flags().Set(flagName, value); err != nil {
			t.Fatalf("set --%s: %v", flagName, err)
		}
	}
	add("conflict-holder", runKfTaskBind(taskBindCmd, []string{kfGoldenTaskRunning}))

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(entries); err != nil {
		t.Fatalf("marshal entries: %v", err)
	}
	got := bytes.ReplaceAll(buf.Bytes(), []byte("\r\n"), []byte("\n"))
	want := kfRenderRead(t, "task_errors.json")
	if !bytes.Equal(got, want) {
		t.Fatalf("task_errors drifted\n got: %s\nwant: %s", got, want)
	}

	if entries[0].ExitCode != 2 || entries[1].ExitCode != 4 || entries[2].ExitCode != 5 ||
		entries[3].ExitCode != 6 || entries[4].ExitCode != 3 || entries[5].ExitCode != 3 {
		t.Fatalf("exit codes = %+v", entries)
	}
	if body := jsonBody(t, entries[2].Stderr); !strings.HasPrefix(body["error"].(string), "GET /api/kf/tasks/") {
		t.Fatalf("server error = %v", body)
	}
	holder, _ := jsonBody(t, entries[5].Stderr)["holder"].(map[string]any)
	if holder == nil || holder["daemonId"] != kfGoldenDaemonOffline || holder["sessionId"] != "ses_golden_old" {
		t.Fatalf("conflict-holder holder = %v", holder)
	}
}

func TestKfTaskGoldenFixturesChecksum(t *testing.T) {
	want := map[string]string{
		"task_bind.json":          "6a860f05de90d66681fc29975399965ea36aae7b6c5828074a649714c507c59e",
		"task_claim.json":         "c00a044b26cd462bdca373dbb3661326a0c9045b54ab5a82c373f5f7a78ede33",
		"task_errors.json":        "0795eba6655085be53b6ac26af05f581a6d38016528e951cfd07bc056ffadad0",
		"task_list.json":          "99b3b1501e6d53669abb04730999eb6acc671d8e175e94ddd2f5252184e57b35",
		"task_list_detached.json": "db2985875c6bb37e9ee078e4839aca8aed07875be7216d29915985be302a1c5f",
		"task_list_offline.json":  "0f46075456a488973d5b52adbc400941ecf5df58a8d0f9577bfb3798b98bda7d",
		"task_show.json":          "de30a5dc9fbb529b037582ce7f09fa671e02b1f846ad083a112322639947104d",
		"task_show_full.json":     "5f55cc0bc634b1c07ec739994ea07fb94080fcbca04abfc1fdada6c836bf8c94",
		"task_show_min.json":      "83d569f02bef858d50e0376608b1b539ff7a3f161ede660c14a195a83fe4e238",
		"task_unbound.json":       "2112670481e05ead27947a630738020b1e8063ec79b52be65f5b8b6a9c387832",
	}
	for name, wantSum := range want {
		sum := sha256.Sum256(kfRenderRead(t, name))
		if got := hex.EncodeToString(sum[:]); got != wantSum {
			t.Errorf("%s sha256 = %s, want %s", name, got, wantSum)
		}
	}
}
