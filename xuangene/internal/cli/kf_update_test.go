package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// Acceptance 3: a failed replace must not delete the downloaded binary when it
// is the only thing left to recover from.
func TestKfInstallDownloadedBinaryKeepsTempWhenExeIsGone(t *testing.T) {
	dir := t.TempDir()
	tmpPath := filepath.Join(dir, "xuangene-update-1832533262")
	if err := os.WriteFile(tmpPath, []byte("MZ-new"), 0o755); err != nil {
		t.Fatalf("write temp: %v", err)
	}
	// The install path cannot be written: the replace fails without leaving an exe.
	exePath := filepath.Join(dir, "missing-dir", "xuangene.exe")

	if err := kfInstallDownloadedBinary(tmpPath, exePath); err == nil {
		t.Fatal("install reported success although nothing was installed")
	}
	if _, err := os.Stat(tmpPath); err != nil {
		t.Fatalf("temp binary was deleted although xuangene.exe is gone: %v", err)
	}
}

func TestKfInstallDownloadedBinaryConsumesTempOnSuccess(t *testing.T) {
	dir := t.TempDir()
	tmpPath := filepath.Join(dir, "xuangene-update-1832533262")
	exePath := filepath.Join(dir, "xuangene.exe")
	if err := os.WriteFile(tmpPath, []byte("MZ-new"), 0o755); err != nil {
		t.Fatalf("write temp: %v", err)
	}
	if err := os.WriteFile(exePath, []byte("MZ-old"), 0o755); err != nil {
		t.Fatalf("write exe: %v", err)
	}

	if err := kfInstallDownloadedBinary(tmpPath, exePath); err != nil {
		t.Fatalf("install: %v", err)
	}
	if got, err := os.ReadFile(exePath); err != nil || string(got) != "MZ-new" {
		t.Fatalf("exe = %q (%v), want the new binary", got, err)
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatalf("temp binary still exists after a successful install: %v", err)
	}
}

func TestKfRemoveTempAfterFailedReplace(t *testing.T) {
	dir := t.TempDir()
	tmpPath := filepath.Join(dir, "xuangene-update-1832533262")
	exePath := filepath.Join(dir, "xuangene.exe")

	if err := os.WriteFile(tmpPath, []byte("MZ-new"), 0o755); err != nil {
		t.Fatalf("write temp: %v", err)
	}

	// exe missing: the temp file is the only copy of the new version.
	kfRemoveTempAfterFailedReplace(tmpPath, exePath)
	if _, err := os.Stat(tmpPath); err != nil {
		t.Fatalf("temp binary was deleted although xuangene.exe is gone: %v", err)
	}

	// exe present: the temp file is just litter.
	if err := os.WriteFile(exePath, []byte("MZ-old"), 0o755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	kfRemoveTempAfterFailedReplace(tmpPath, exePath)
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatalf("temp binary still exists after a successful restore: %v", err)
	}
}
