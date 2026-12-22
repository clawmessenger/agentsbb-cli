package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// golden 文件是真实 handler 输出的存档：解码 + 字段断言，不是给人看的样例。
// 契约见 docs/design/2026-12-01-人机协同节点-集成2-设计.md §3.2 / §3.4。

type kfGoldenDaemon struct {
	ID     *string `json:"id"`
	Name   *string `json:"name"`
	Status string  `json:"status"`
}

type kfGoldenRuntime struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Provider string `json:"provider"`
}

type kfGoldenItem struct {
	TaskID             string `json:"taskId"`
	IssueID            string `json:"issueId"`
	IssueNumber        int32  `json:"issueNumber"`
	IssueTitle         string `json:"issueTitle"`
	NodeName           string `json:"nodeName"`
	Status             string `json:"status"`
	SessionID          string `json:"sessionId"`
	Directory          string `json:"directory"`
	ClaimedAt          string `json:"claimedAt"`
	StaleSince         string `json:"staleSince"`
	LastAgentCommentAt string `json:"lastAgentCommentAt"`
	CompletedAt        string `json:"completedAt"`
	CreatedAt          string `json:"createdAt"`
	PromptDispatched   bool   `json:"promptDispatched"`
	Project            *struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"project"`
}

type kfGoldenList struct {
	Daemon    kfGoldenDaemon    `json:"daemon"`
	Runtimes  []kfGoldenRuntime `json:"runtimes"`
	Pending   []kfGoldenItem    `json:"pending"`
	Claimed   []kfGoldenItem    `json:"claimed"`
	Running   []kfGoldenItem    `json:"running"`
	Completed []kfGoldenItem    `json:"completed"`
}

func readGolden(t *testing.T, name string) ([]byte, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var loose map[string]any
	if err := json.Unmarshal(raw, &loose); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return raw, loose
}

func TestKfTaskListGolden(t *testing.T) {
	raw, loose := readGolden(t, "task_list.json")
	var list kfGoldenList
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if list.Daemon.Status != "online" || list.Daemon.ID == nil || list.Daemon.Name == nil {
		t.Fatalf("daemon = %+v, want online with id+name", list.Daemon)
	}
	if *list.Daemon.Name != "LAPTOP-4HLIPI4D" {
		t.Fatalf("daemon.name = %q, want device_info first segment", *list.Daemon.Name)
	}
	// 同一台机器两条 runtime（provider 不同），任务归属机器不归属 provider。
	if len(list.Runtimes) != 2 {
		t.Fatalf("runtimes = %v, want 2", list.Runtimes)
	}
	// 四个桶都非空：空桶会让「字段串味」这类错位抓不出来。
	if len(list.Pending) != 1 || len(list.Claimed) != 1 || len(list.Running) != 1 || len(list.Completed) != 1 {
		t.Fatalf("buckets = %d/%d/%d/%d, want 1/1/1/1",
			len(list.Pending), len(list.Claimed), len(list.Running), len(list.Completed))
	}
	// 每桶一条不同的 issue：issueNumber/时间戳全一样就抓不到错位。
	numbers := map[int32]bool{}
	for _, item := range append(append(append([]kfGoldenItem{}, list.Pending...), list.Claimed...), append(list.Running, list.Completed...)...) {
		numbers[item.IssueNumber] = true
	}
	if len(numbers) != 4 {
		t.Fatalf("issueNumber values = %v, want 4 distinct", numbers)
	}
	// claimed 桶里只有派生出来的 stale；sessionId 是 bind 和 status 同一句写的，
	// claimed 带 sessionId 在真实数据里不存在。running 才是带 session 的。
	if list.Claimed[0].Status != "stale" {
		t.Fatalf("claimed[0].status = %q, want stale", list.Claimed[0].Status)
	}
	if list.Claimed[0].SessionID != "" {
		t.Fatalf("claimed[0].sessionId = %q, want none", list.Claimed[0].SessionID)
	}
	if list.Running[0].SessionID == "" || list.Running[0].Directory == "" {
		t.Fatalf("running[0] = %+v, want sessionId+directory", list.Running[0])
	}
	// promptDispatched 把「冻结时写 false」钉在样本形状上：
	// pending/stale 一定还没送出去，running/completed 一定送过。将来谁改回去都会红。
	if list.Pending[0].PromptDispatched || list.Claimed[0].PromptDispatched {
		t.Fatalf("pending/stale promptDispatched must be false: pending=%v claimed=%v",
			list.Pending[0].PromptDispatched, list.Claimed[0].PromptDispatched)
	}
	if !list.Running[0].PromptDispatched || !list.Completed[0].PromptDispatched {
		t.Fatalf("running/completed promptDispatched must be true: running=%v completed=%v",
			list.Running[0].PromptDispatched, list.Completed[0].PromptDispatched)
	}

	stale := list.Claimed[0]
	claimedAt, err := time.Parse(time.RFC3339, stale.ClaimedAt)
	if err != nil {
		t.Fatalf("stale claimedAt = %q: %v", stale.ClaimedAt, err)
	}
	staleSince, err := time.Parse(time.RFC3339, stale.StaleSince)
	if err != nil {
		t.Fatalf("staleSince = %q: %v", stale.StaleSince, err)
	}
	if staleSince.Sub(claimedAt) != 2*time.Minute {
		t.Fatalf("staleSince-claimedAt = %v, want 2m", staleSince.Sub(claimedAt))
	}

	// 时间必须单调：createdAt < claimedAt < completedAt。倒挂的 golden 会被犇马当成真实形状。
	parse := func(field, value string) time.Time {
		t.Helper()
		ts, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatalf("%s = %q: %v", field, value, err)
		}
		return ts
	}
	for _, item := range []kfGoldenItem{list.Claimed[0], list.Running[0], list.Completed[0]} {
		created := parse("createdAt", item.CreatedAt)
		claimed := parse("claimedAt", item.ClaimedAt)
		if !created.Before(claimed) {
			t.Fatalf("task %s: createdAt %v must be before claimedAt %v", item.TaskID, created, claimed)
		}
		if item.CompletedAt != "" && !claimed.Before(parse("completedAt", item.CompletedAt)) {
			t.Fatalf("task %s: claimedAt must be before completedAt", item.TaskID)
		}
	}

	// 数字是 number、ID 是 string（写成字符串犇马会当 0 处理且不报错）。
	if _, ok := loose["pending"].([]any)[0].(map[string]any)["issueNumber"].(float64); !ok {
		t.Fatalf("issueNumber is not a JSON number: %v", loose["pending"].([]any)[0])
	}
	// createdAt 四桶都给：待办行要显示「12 分钟前」。
	for _, bucket := range []string{"pending", "claimed", "running", "completed"} {
		for _, rawItem := range loose[bucket].([]any) {
			item := rawItem.(map[string]any)
			if _, err := time.Parse(time.RFC3339, item["createdAt"].(string)); err != nil {
				t.Fatalf("%s item createdAt = %v: %v", bucket, item["createdAt"], err)
			}
			if _, ok := item["promptDispatched"].(bool); !ok {
				t.Fatalf("%s item promptDispatched is not a bool: %v", bucket, item["promptDispatched"])
			}
			// runtimeId 在 kf_026 就被 daemon_id 取代了：契约里没有这个字段。
			if _, ok := item["runtimeId"]; ok {
				t.Fatalf("%s item must not carry runtimeId: %v", bucket, item)
			}
			if _, ok := item["project"].(map[string]any); !ok {
				t.Fatalf("%s item project must be an object here: %v", bucket, item["project"])
			}
		}
	}
}

func TestKfTaskShowGolden(t *testing.T) {
	raw, loose := readGolden(t, "task_show.json")
	var show struct {
		kfGoldenItem
		Context struct {
			Text      string `json:"text"`
			Truncated bool   `json:"truncated"`
		} `json:"context"`
		Attachments []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			ContentType string `json:"contentType"`
			SizeBytes   int64  `json:"sizeBytes"`
		} `json:"attachments"`
		Repos []struct {
			URL      string `json:"url"`
			FullName string `json:"fullName"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(raw, &show); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if show.TaskID == "" || show.IssueID == "" || show.IssueNumber < 1 {
		t.Fatalf("item identity missing: %+v", show.kfGoldenItem)
	}
	if show.Context.Text == "" || show.Context.Truncated {
		t.Fatalf("context = %+v, want full text", show.Context)
	}
	if len(show.Attachments) != 1 || show.Attachments[0].Name == "" {
		t.Fatalf("attachments = %+v", show.Attachments)
	}
	if _, ok := loose["attachments"].([]any)[0].(map[string]any)["sizeBytes"].(float64); !ok {
		t.Fatalf("sizeBytes is not a JSON number: %v", loose["attachments"].([]any)[0])
	}
	// repos 无数据是 []（不是 null）；有数据时 url 必填、fullName 可选。
	repos, ok := loose["repos"].([]any)
	if !ok {
		t.Fatalf("repos = %v, want array (never null)", loose["repos"])
	}
	if len(repos) != 1 || show.Repos[0].URL == "" || show.Repos[0].FullName != "cqy0/web" {
		t.Fatalf("repos = %+v", show.Repos)
	}
}

// unbound 由客户端判：本机没有 daemon.id 时四个空桶 + exit 0，不请求服务端。
func TestKfTaskUnboundBody(t *testing.T) {
	raw, err := json.Marshal(kfTaskUnboundBody())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var loose map[string]any
	if err := json.Unmarshal(raw, &loose); err != nil {
		t.Fatalf("decode: %v", err)
	}
	daemon := loose["daemon"].(map[string]any)
	if daemon["status"] != "unbound" {
		t.Fatalf("status = %v, want unbound", daemon["status"])
	}
	if daemon["id"] != nil || daemon["name"] != nil {
		t.Fatalf("daemon = %v, want explicit nulls", daemon)
	}
	if runtimes, ok := loose["runtimes"].([]any); !ok || len(runtimes) != 0 {
		t.Fatalf("runtimes = %v, want []", loose["runtimes"])
	}
	for _, bucket := range []string{"pending", "claimed", "running", "completed"} {
		arr, ok := loose[bucket].([]any)
		if !ok || len(arr) != 0 {
			t.Fatalf("%s = %v, want []", bucket, loose[bucket])
		}
	}
}

// claim 返回的是**已固化**的内容：prompt 来自 input_data，不现场生成。
func TestKfTaskClaimGolden(t *testing.T) {
	raw, loose := readGolden(t, "task_claim.json")
	var claim struct {
		Prompt      string `json:"prompt"`
		IssueID     string `json:"issueId"`
		IssueNumber int32  `json:"issueNumber"`
		IssueTitle  string `json:"issueTitle"`
		NodeName    string `json:"nodeName"`
	}
	if err := json.Unmarshal(raw, &claim); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if claim.Prompt == "" || claim.IssueID == "" || claim.NodeName == "" {
		t.Fatalf("claim = %+v, want prompt+issueId+nodeName", claim)
	}
	// 协议段与上下文段之间是空行：拼装丢失会在这里露出来。
	if !strings.Contains(claim.Prompt, "\n\n") {
		t.Fatalf("claim prompt lost its section break: %q", claim.Prompt)
	}
	if _, ok := loose["issueNumber"].(float64); !ok {
		t.Fatalf("issueNumber is not a JSON number: %v", loose["issueNumber"])
	}
}

func TestKfTaskBindGolden(t *testing.T) {
	raw, loose := readGolden(t, "task_bind.json")
	var bind struct {
		TaskID           string `json:"taskId"`
		Status           string `json:"status"`
		SessionID        string `json:"sessionId"`
		Directory        string `json:"directory"`
		PromptDispatched bool   `json:"promptDispatched"`
	}
	if err := json.Unmarshal(raw, &bind); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if bind.Status != "running" || bind.SessionID == "" || bind.Directory == "" || !bind.PromptDispatched {
		t.Fatalf("bind = %+v, want running + session + directory + dispatched", bind)
	}
	if bind.TaskID == "" || loose["taskId"] == nil {
		t.Fatalf("taskId = %v", loose["taskId"])
	}
	if _, ok := loose["promptDispatched"].(bool); !ok {
		t.Fatalf("promptDispatched is not a bool: %v", loose["promptDispatched"])
	}
}

// 形状变体 golden：daemon.status / 桶空非空 / truncated / 错误行形状。
// 这些文件由 TestKfTaskGolden 生成（真实 handler + 真实 stderr 序列化）。
// 本文件按文件名排在生成器之前，所以 -update 时它读到的是上一轮的文件 —— 跳过，
// 由生成器自己的内联断言把关；不带 -update 的下一轮再逐项校验形状。
func TestKfTaskGoldenShapes(t *testing.T) {
	if *kfGoldenUpdate {
		t.Skip("golden files are being rewritten; run again without -update to check shapes")
	}
	t.Run("list_offline", func(t *testing.T) {
		_, loose := readGolden(t, "task_list_offline.json")
		daemon := loose["daemon"].(map[string]any)
		if daemon["status"] != "offline" || daemon["name"] != "LAPTOP-GOLDEN" || daemon["id"] == nil {
			t.Fatalf("daemon = %v", daemon)
		}
		runtimes := loose["runtimes"].([]any)
		if len(runtimes) != 2 {
			t.Fatalf("runtimes = %v, want 2", runtimes)
		}
		for _, rt := range runtimes {
			if rt.(map[string]any)["status"] != "offline" {
				t.Fatalf("runtime = %v, want offline", rt)
			}
		}
		// offline 不许清空桶：任务还在，与 runtime 心跳无关。
		for _, bucket := range []string{"pending", "running", "completed"} {
			if arr, _ := loose[bucket].([]any); len(arr) == 0 {
				t.Fatalf("%s must not be empty when daemon is offline", bucket)
			}
		}
	})

	t.Run("list_detached", func(t *testing.T) {
		_, loose := readGolden(t, "task_list_detached.json")
		daemon := loose["daemon"].(map[string]any)
		// daemon.id 回填请求里的值（本机有 id），name 取不到就显式 null。
		if daemon["status"] != "detached" || daemon["id"] == nil || daemon["name"] != nil {
			t.Fatalf("daemon = %v", daemon)
		}
		for _, bucket := range []string{"pending", "claimed", "running", "completed"} {
			arr, ok := loose[bucket].([]any)
			if !ok || len(arr) != 0 {
				t.Fatalf("%s = %v, want []", bucket, loose[bucket])
			}
		}
	})

	t.Run("unbound", func(t *testing.T) {
		_, loose := readGolden(t, "task_unbound.json")
		daemon := loose["daemon"].(map[string]any)
		if daemon["status"] != "unbound" || daemon["id"] != nil || daemon["name"] != nil {
			t.Fatalf("daemon = %v", daemon)
		}
		for _, bucket := range []string{"pending", "claimed", "running", "completed"} {
			if arr, ok := loose[bucket].([]any); !ok || len(arr) != 0 {
				t.Fatalf("%s = %v, want []", bucket, loose[bucket])
			}
		}
	})

	t.Run("show_min", func(t *testing.T) {
		_, loose := readGolden(t, "task_show_min.json")
		if loose["project"] != nil {
			t.Fatalf("project = %v, want explicit null", loose["project"])
		}
		if arr, ok := loose["attachments"].([]any); !ok || len(arr) != 0 {
			t.Fatalf("attachments = %v, want []", loose["attachments"])
		}
		if arr, ok := loose["repos"].([]any); !ok || len(arr) != 0 {
			t.Fatalf("repos = %v, want []", loose["repos"])
		}
		ctx := loose["context"].(map[string]any)
		if ctx["truncated"] != false || ctx["text"] == "" {
			t.Fatalf("context = %v, want untruncated text", ctx)
		}
		if loose["promptDispatched"] != false {
			t.Fatalf("promptDispatched = %v, want false for a pending task", loose["promptDispatched"])
		}
		// 可选字段必须真的「缺」：min 的 issue 没有任何 agent/system 评论，
		// 服务端因此省略该键。若出现（哪怕是 null），「全缺」解析路径就丢了。
		if _, exists := loose["lastAgentCommentAt"]; exists {
			t.Fatalf("lastAgentCommentAt must be absent (not null) in task_show_min: %v", loose["lastAgentCommentAt"])
		}
	})

	t.Run("show_full", func(t *testing.T) {
		_, loose := readGolden(t, "task_show_full.json")
		project, ok := loose["project"].(map[string]any)
		if !ok || project["id"] == "" || project["title"] == "" {
			t.Fatalf("project = %v", loose["project"])
		}
		attachments := loose["attachments"].([]any)
		if len(attachments) != 1 {
			t.Fatalf("attachments = %v", attachments)
		}
		if _, ok := attachments[0].(map[string]any)["sizeBytes"].(float64); !ok {
			t.Fatalf("sizeBytes is not a JSON number: %v", attachments[0])
		}
		repos := loose["repos"].([]any)
		if len(repos) != 1 || repos[0].(map[string]any)["url"] == "" {
			t.Fatalf("repos = %v", repos)
		}
		ctx := loose["context"].(map[string]any)
		if ctx["truncated"] != true {
			t.Fatalf("context = %v, want truncated=true", ctx)
		}
		if n := len([]rune(ctx["text"].(string))); n != 2000 {
			t.Fatalf("context.text = %d runes, want 2000 (default --max-chars)", n)
		}
		// 有 agent 评论的那一侧必须给该键：min 的「缺」不是服务端永远不给。
		if ts, _ := loose["lastAgentCommentAt"].(string); ts == "" {
			t.Fatalf("lastAgentCommentAt = %v, want non-empty timestamp for show_full", loose["lastAgentCommentAt"])
		}
	})

	t.Run("errors", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "task_errors.json"))
		if err != nil {
			t.Fatalf("read task_errors.json: %v", err)
		}
		var entries []struct {
			Case     string `json:"case"`
			ExitCode int    `json:"exitCode"`
			Stderr   string `json:"stderr"`
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(entries) != 6 {
			t.Fatalf("entries = %d, want 6", len(entries))
		}
		wantCodes := map[string]int{
			"usage": 2, "daemon-unavailable": 4, "server": 5,
			"not-found": 6, "conflict-completed": 3, "conflict-holder": 3,
		}
		idx := map[string]int{}
		for i, entry := range entries {
			want, ok := wantCodes[entry.Case]
			if !ok {
				t.Fatalf("unexpected error case %q", entry.Case)
			}
			idx[entry.Case] = i
			if entry.ExitCode != want {
				t.Fatalf("%s exit = %d, want %d", entry.Case, entry.ExitCode, want)
			}
			if !strings.HasSuffix(entry.Stderr, "\n") || strings.Count(strings.TrimSpace(entry.Stderr), "\n") != 0 {
				t.Fatalf("%s stderr must be exactly one line: %q", entry.Case, entry.Stderr)
			}
			if strings.HasPrefix(entry.Stderr, "Error:") {
				t.Fatalf("%s stderr must not carry a cobra prefix: %q", entry.Case, entry.Stderr)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(entry.Stderr), &body); err != nil {
				t.Fatalf("%s stderr is not JSON: %v (%q)", entry.Case, err, entry.Stderr)
			}
			if body["error"] == "" || body["code"] == "" {
				t.Fatalf("%s body = %v", entry.Case, body)
			}
		}
		// holder 只在「另一个会话/机器占着」时出现；completed 冲突没有 holder。
		holderBody := jsonBody(t, entries[idx["conflict-holder"]].Stderr)
		if _, ok := holderBody["holder"]; !ok {
			t.Fatalf("conflict-holder must carry holder: %v", holderBody)
		}
		completedBody := jsonBody(t, entries[idx["conflict-completed"]].Stderr)
		if _, ok := completedBody["holder"]; ok || completedBody["taskStatus"] != "completed" {
			t.Fatalf("completed conflict = %v", completedBody)
		}
		notFoundBody := jsonBody(t, entries[idx["not-found"]].Stderr)
		if notFoundBody["code"] != "not-found" {
			t.Fatalf("not-found body = %v", notFoundBody)
		}
		if _, ok := notFoundBody["taskStatus"]; ok {
			t.Fatalf("not-found must not carry taskStatus: %v", notFoundBody)
		}
	})
}

func jsonBody(t *testing.T, line string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(line), &body); err != nil {
		t.Fatalf("decode: %v (%q)", err, line)
	}
	return body
}

// 退出码与 code 一一对应：2 用法 / 3 冲突 / 4 本机没 daemon.id / 5 服务端 / 6 任务不在这台机器上 / 1 未分类。
func TestKfTaskExitCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
		code string
	}{
		{"usage", &kfTaskError{Message: "缺 taskId", Code: "usage"}, 2, "usage"},
		{"conflict", &kfTaskError{Message: "已被接手", Code: "conflict", TaskStatus: "claimed"}, 3, "conflict"},
		{"daemon", kfTaskDaemonUnavailable(), 4, "daemon-unavailable"},
		{"server", &kfTaskError{Message: "boom", Code: "server"}, 5, "server"},
		{"not-found", &kfTaskError{Message: "不在这台机器上", Code: "not-found"}, 6, "not-found"},
		{"internal", &kfTaskError{Message: "io", Code: "internal"}, 1, "internal"},
		// cobra 的参数/标志解析错误也只可能是用法问题。
		{"cobra", errors.New("accepts 1 arg(s), received 0"), 2, "usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, code := kfTaskErrorBody(tc.err)
			if code != tc.want || body.Code != tc.code {
				t.Fatalf("code = %d/%q, want %d/%q", code, body.Code, tc.want, tc.code)
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var loose map[string]any
			if err := json.Unmarshal(raw, &loose); err != nil {
				t.Fatalf("stderr body is not JSON: %v", err)
			}
			if loose["error"] == "" || loose["code"] == "" {
				t.Fatalf("body = %v, want error+code", loose)
			}
			// 失败形状里 code 之外只有 taskStatus / holder，且都按需出现。
			for key := range loose {
				if key != "error" && key != "code" && key != "taskStatus" && key != "holder" {
					t.Fatalf("unexpected key %q in %v", key, loose)
				}
			}
		})
	}
}

func TestKfTaskWrapHTTPError(t *testing.T) {
	// 服务端结构化错误原样透传（含 holder）。
	structured := &cli.HTTPError{
		StatusCode: http.StatusConflict,
		Body:       `{"error":"任务已被 LAPTOP 接手","code":"conflict","taskStatus":"claimed","holder":{"daemonId":"d1","daemonName":"LAPTOP","sessionId":"s9"}}`,
	}
	body, code := kfTaskErrorBody(kfTaskWrap(structured))
	if code != 3 || body.TaskStatus != "claimed" || body.Holder == nil || body.Holder.DaemonID != "d1" {
		t.Fatalf("structured conflict = %+v / %d", body, code)
	}
	if body.Holder.DaemonName != "LAPTOP" || body.Holder.SessionID != "s9" {
		t.Fatalf("holder = %+v", body.Holder)
	}

	// 404 没有结构化 body：任务不在这台机器上 -> not-found，exit 6（不是 conflict）。
	notFound := &cli.HTTPError{StatusCode: http.StatusNotFound, Body: "not found"}
	body, code = kfTaskErrorBody(kfTaskWrap(notFound))
	if code != 6 || body.Code != "not-found" || body.TaskStatus != "" {
		t.Fatalf("404 = %+v / %d, want not-found exit 6 without taskStatus", body, code)
	}

	// 5xx 是 server（exit 5），绝不伪装成 conflict。
	serverErr := &cli.HTTPError{StatusCode: http.StatusInternalServerError, Body: "boom"}
	if body, code = kfTaskErrorBody(kfTaskWrap(serverErr)); code != 5 || body.Code != "server" {
		t.Fatalf("500 = %+v / %d", body, code)
	}

	// 网络错误同样是 server。
	if body, code = kfTaskErrorBody(kfTaskWrap(errors.New("context deadline exceeded"))); code != 5 {
		t.Fatalf("network = %+v / %d", body, code)
	}
}
