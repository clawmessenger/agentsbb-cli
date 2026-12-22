//go:build windows

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKfCleanupStaleUpdateArtifactsRemovesSidecarBackups(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	leftover := []string{
		filepath.Join(dir, "agentsbb-rc-hub.exe.kf-old-1234-1"),
		filepath.Join(dir, "agentsbb-rongcloud-bridge.exe.kf-old-1234-2"),
	}
	for _, path := range leftover {
		if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	kfCleanupStaleUpdateArtifactsInDir(dir)
	for _, path := range leftover {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s not cleaned up (err=%v)", filepath.Base(path), err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unrelated file removed: %v", err)
	}
}
