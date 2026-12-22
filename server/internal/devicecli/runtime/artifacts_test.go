package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/agentrun"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/artifacts"
)

func runtimeTestStreamItems(h *dispatcherHarness) []sentItem {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]sentItem(nil), h.streams...)
}

func runtimeWriteFile(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestDispatcherArtifactsUploadedAndAnnounced(t *testing.T) {
	h := newDispatcherHarness(t)
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	runtimeWriteFile(t, filepath.Join(dir, "existing.md"), "old", old)
	h.dispatch.deps.ArtifactDir = dir
	uploaded := []artifacts.ProducedArtifact{}
	h.dispatch.deps.UploadArtifact = func(_ context.Context, artifact artifacts.ProducedArtifact) (*UploadedArtifact, error) {
		uploaded = append(uploaded, artifact)
		return &UploadedArtifact{
			URL: "/api/claw/files/key-1", Name: artifact.Name, Size: artifact.Size, Type: "text/markdown",
		}, nil
	}
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		runtimeWriteFile(t, filepath.Join(dir, "report.md"), "hello", time.Now())
		return "", nil
	}
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-art-1", "生成报告", "")); err != nil {
		t.Fatal(err)
	}
	if len(uploaded) != 1 || uploaded[0].Name != "report.md" || uploaded[0].Size != 5 || uploaded[0].Ext != ".md" {
		t.Fatalf("uploaded artifacts = %+v", uploaded)
	}
	reply := testLastSentByObject(t, h, "RC:TxtMsg")
	if got := testDecodeTextContent(t, reply); got != "已生成 1 个文件：report.md" {
		t.Fatalf("fallback reply = %q", got)
	}
	frames := h.streamFrames(t)
	if len(frames) == 0 || frames[len(frames)-1]["status"] != "completed" ||
		frames[len(frames)-1]["text"] != "已生成 1 个文件：report.md" {
		t.Fatalf("frames = %+v", frames)
	}
	var fileMessage map[string]interface{}
	for _, item := range runtimeTestStreamItems(h) {
		if item.ObjectName == "file_message" {
			if err := json.Unmarshal([]byte(item.Content), &fileMessage); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if fileMessage == nil {
		t.Fatal("no file_message sent")
	}
	if fileMessage["msg_type"] != "file_message" || fileMessage["protocol_version"] != float64(1) ||
		fileMessage["node_id"] != "node-1" {
		t.Fatalf("file_message = %+v", fileMessage)
	}
	file, _ := fileMessage["file"].(map[string]interface{})
	if file["url"] != "/api/claw/files/key-1" || file["name"] != "report.md" ||
		file["size"] != float64(5) || file["type"] != "text/markdown" {
		t.Fatalf("file_message file = %+v", file)
	}
}

func TestDispatcherArtifactsDegradedPathAndUploadFailure(t *testing.T) {
	h := newDispatcherHarness(t)
	dir := t.TempDir()
	h.dispatch.deps.ArtifactDir = dir
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	runtimeWriteFile(t, filepath.Join(dir, "existing.md"), "old", old)
	uploadCalls := 0
	h.dispatch.deps.UploadArtifact = func(_ context.Context, artifact artifacts.ProducedArtifact) (*UploadedArtifact, error) {
		uploadCalls++
		if artifact.Name == "fail.md" {
			return nil, errors.New("upload down")
		}
		return nil, nil
	}
	h.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		runtimeWriteFile(t, filepath.Join(dir, "fail.md"), "x", time.Now())
		return "正文照常", nil
	}
	// With SendStream present the streamed path collects/upload errors without hurting the reply.
	if err := h.dispatch.Handle(context.Background(), privateTextMessage("uid-art-fail", "生成", "")); err != nil {
		t.Fatal(err)
	}
	if uploadCalls != 1 {
		t.Fatalf("upload calls = %d", uploadCalls)
	}
	if reply := testLastSentByObject(t, h, "RC:TxtMsg"); testDecodeTextContent(t, reply) != "正文照常" {
		t.Fatalf("reply = %s", reply.Content)
	}
	for _, item := range runtimeTestStreamItems(h) {
		if item.ObjectName == "file_message" {
			t.Fatal("failed upload should not emit file_message")
		}
	}

	// Degraded path (no SendStream): still collects and rewrites an empty reply.
	h2 := newDispatcherHarness(t)
	h2.dispatch.deps.SendStream = nil
	dir2 := t.TempDir()
	h2.dispatch.deps.ArtifactDir = dir2
	runtimeWriteFile(t, filepath.Join(dir2, "existing.md"), "old", old)
	h2.dispatch.deps.UploadArtifact = func(_ context.Context, artifact artifacts.ProducedArtifact) (*UploadedArtifact, error) {
		return &UploadedArtifact{URL: "/api/claw/files/k2", Name: artifact.Name, Size: artifact.Size, Type: "text/markdown"}, nil
	}
	h2.runner.fn = func(_ context.Context, _ agentrun.TurnOptions) (string, error) {
		runtimeWriteFile(t, filepath.Join(dir2, "notes.md"), "notes", time.Now())
		return "", nil
	}
	if err := h2.dispatch.Handle(context.Background(), privateTextMessage("uid-art-degraded", "生成", "")); err != nil {
		t.Fatal(err)
	}
	if reply := testLastSentByObject(t, h2, "RC:TxtMsg"); testDecodeTextContent(t, reply) != "已生成 1 个文件：notes.md" {
		t.Fatalf("degraded reply = %s", reply.Content)
	}
}

func TestEnsureVisibleReplyPlaceholder(t *testing.T) {
	h := newDispatcherHarness(t)
	if got := h.dispatch.ensureVisibleReply("  ", nil); got != "（本轮没有产出内容）" {
		t.Fatalf("empty reply = %q", got)
	}
	if got := h.dispatch.ensureVisibleReply(" 正常 ", nil); got != " 正常 " {
		t.Fatalf("non-empty reply changed = %q", got)
	}
	files := []UploadedArtifact{{Name: "a.md"}, {Name: "b.png"}}
	if got := h.dispatch.ensureVisibleReply("\n", files); got != "已生成 2 个文件：a.md、b.png" {
		t.Fatalf("artifact notice = %q", got)
	}
}
