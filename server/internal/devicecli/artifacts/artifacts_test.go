package artifacts

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeArtifactFile(t *testing.T, path, content string, mtime time.Time) {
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

func TestSnapshotAndCollectProducedArtifacts(t *testing.T) {
	root := t.TempDir()
	base := time.Now().Add(-2 * time.Hour).Truncate(time.Second)

	oldPath := filepath.Join(root, "old.md")
	writeArtifactFile(t, oldPath, "old1", base)
	writeArtifactFile(t, filepath.Join(root, "touched.md"), "same", base.Add(2*time.Second))
	writeArtifactFile(t, filepath.Join(root, "node_modules", "pkg.js"), "ignored", base.Add(5*time.Second))
	writeArtifactFile(t, filepath.Join(root, ".hidden", "secret.md"), "ignored", base.Add(5*time.Second))
	writeArtifactFile(t, filepath.Join(root, "dist", "build.js"), "ignored", base.Add(5*time.Second))
	writeArtifactFile(t, filepath.Join(root, ".dotfile.md"), "ignored", base.Add(5*time.Second))
	writeArtifactFile(t, filepath.Join(root, "cm-revise-123.html"), "ignored", base.Add(5*time.Second))

	snapshot := SnapshotWorkdir(root, DefaultCollectOptions())
	if _, ok := snapshot["old.md"]; !ok {
		t.Fatalf("snapshot missing old.md: %#v", snapshot)
	}
	if _, ok := snapshot["touched.md"]; !ok {
		t.Fatalf("snapshot missing touched.md: %#v", snapshot)
	}
	for _, ignored := range []string{"node_modules/pkg.js", ".hidden/secret.md", "dist/build.js", ".dotfile.md", "cm-revise-123.html"} {
		if _, ok := snapshot[filepath.FromSlash(ignored)]; ok {
			t.Fatalf("snapshot should ignore %s: %#v", ignored, snapshot)
		}
	}

	// Rewrite an existing file with a newer mtime -> collected.
	writeArtifactFile(t, oldPath, "old2", base.Add(10*time.Second))
	// Same mtime (within 1ms tolerance) -> considered unchanged.
	writeArtifactFile(t, filepath.Join(root, "touched.md"), "same", base.Add(2*time.Second))
	writeArtifactFile(t, filepath.Join(root, "nested", "deep", "data.csv"), "a,b", base.Add(30*time.Second))
	writeArtifactFile(t, filepath.Join(root, "UPPER.MD"), "up", base.Add(50*time.Second))
	writeArtifactFile(t, filepath.Join(root, "report.md"), "new!", base.Add(40*time.Second))
	writeArtifactFile(t, filepath.Join(root, "ignored.log"), "no", base.Add(60*time.Second))
	writeArtifactFile(t, filepath.Join(root, "empty.md"), "", base.Add(60*time.Second))
	writeArtifactFile(t, filepath.Join(root, "big.md"), "012345678901234567890123456789", base.Add(60*time.Second))
	writeArtifactFile(t, filepath.Join(root, "node_modules", "new.js"), "no", base.Add(60*time.Second))
	writeArtifactFile(t, filepath.Join(root, "cm-revise-new.html"), "no", base.Add(60*time.Second))
	writeArtifactFile(t, filepath.Join(root, "a", "b", "c", "d", "level4.md"), "ok", base.Add(20*time.Second))
	writeArtifactFile(t, filepath.Join(root, "a", "b", "c", "d", "e", "too-deep.md"), "no", base.Add(60*time.Second))

	options := DefaultCollectOptions()
	options.MaxFileBytes = 20
	options.MaxFiles = 10
	produced := CollectProducedArtifacts(root, snapshot, options)
	wantNames := []string{"UPPER.MD", "report.md", "data.csv", "level4.md", "old.md"}
	if len(produced) != len(wantNames) {
		t.Fatalf("produced = %+v, want names %v", produced, wantNames)
	}
	for index, want := range wantNames {
		if produced[index].Name != want {
			t.Fatalf("produced[%d].Name = %q, want %q (all=%+v)", index, produced[index].Name, want, produced)
		}
	}
	if produced[0].Ext != ".md" || produced[1].Size != 4 || produced[2].Path != filepath.Join(root, "nested", "deep", "data.csv") {
		t.Fatalf("produced details = %+v", produced)
	}
	if produced[0].Path != filepath.Join(root, "UPPER.MD") {
		t.Fatalf("produced path = %q", produced[0].Path)
	}

	options.MaxFiles = 2
	limited := CollectProducedArtifacts(root, snapshot, options)
	if len(limited) != 2 || limited[0].Name != "UPPER.MD" || limited[1].Name != "report.md" {
		t.Fatalf("limited = %+v", limited)
	}
}

func TestArtifactsEmptyInputsAndPreview(t *testing.T) {
	if got := SnapshotWorkdir("", DefaultCollectOptions()); len(got) != 0 {
		t.Fatalf("empty snapshot = %#v", got)
	}
	if got := SnapshotWorkdir(filepath.Join(t.TempDir(), "missing"), DefaultCollectOptions()); len(got) != 0 {
		t.Fatalf("missing snapshot = %#v", got)
	}
	if got := CollectProducedArtifacts("", WorkdirSnapshot{}, DefaultCollectOptions()); len(got) != 0 {
		t.Fatalf("empty collect = %+v", got)
	}
	if !IsPreviewableArtifact("report.MD") || !IsPreviewableArtifact("page.html") || IsPreviewableArtifact("archive.zip") {
		t.Fatal("previewable extension mismatch")
	}
}
