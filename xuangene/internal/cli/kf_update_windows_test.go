//go:build windows

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The downloaded binary must look like a PE file or the install is refused
// before the running binary is touched.
const (
	kfTestOldBinary = "MZ-old-xuangene-binary"
	kfTestNewBinary = "MZ-new-xuangene-binary"
)

func kfWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func kfReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// kfStagedReplace lays out the three assets of a Windows self-update:
// the running exe, the freshly downloaded binary and the sidecar path.
func kfStagedReplace(t *testing.T) (exePath, tmpPath, oldPath string) {
	t.Helper()
	dir := t.TempDir()
	exePath = filepath.Join(dir, "xuangene.exe")
	tmpPath = filepath.Join(dir, "xuangene-update-1832533262")
	kfWriteFile(t, exePath, kfTestOldBinary)
	kfWriteFile(t, tmpPath, kfTestNewBinary)
	return exePath, tmpPath, exePath + oldBinarySuffix
}

func kfDenyRename(src, dst string) error {
	return &os.LinkError{Op: "rename", Old: src, New: dst, Err: syscall.ERROR_ACCESS_DENIED}
}

// kfStubRename makes the named renames fail, standing in for the AV that
// refused them in the field incident. The real refusal is ERROR_ACCESS_DENIED
// (which kfRenameWithRetry retries); these cases use a non-retryable error so
// they stay fast — the retry loop has its own tests.
func kfStubRename(t *testing.T, denied func(src, dst string) bool) {
	t.Helper()
	prev := kfRename
	kfRename = func(src, dst string) error {
		if denied(src, dst) {
			return errors.New("rename refused by the test stub")
		}
		return prev(src, dst)
	}
	t.Cleanup(func() { kfRename = prev })
}

func kfStubCopy(t *testing.T, denied func(src, dst string) bool) {
	t.Helper()
	prev := kfCopyFile
	kfCopyFile = func(src, dst string) error {
		if denied(src, dst) {
			return errors.New("copy refused by the test stub")
		}
		return prev(src, dst)
	}
	t.Cleanup(func() { kfCopyFile = prev })
}

// kfHoldShareRead keeps an open handle that allows reads but not deletes: a
// rename onto it is refused, a copy from it still works. That is the exact
// shape the field machine showed (E5 copy ok, E7 rename denied).
func kfHoldShareRead(t *testing.T, path string) {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("utf16 %s: %v", path, err)
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("open %s without share-delete: %v", path, err)
	}
	t.Cleanup(func() { syscall.CloseHandle(h) })
}

// C1: the happy path still installs the new binary and leaves the old one aside.
func TestKfReplaceBinaryInstallsNewBinary(t *testing.T) {
	exePath, tmpPath, oldPath := kfStagedReplace(t)

	if err := replaceBinary(tmpPath, exePath); err != nil {
		t.Fatalf("replaceBinary: %v", err)
	}
	if got := kfReadFile(t, exePath); got != kfTestNewBinary {
		t.Fatalf("installed binary = %q, want the new content", got)
	}
	if got := kfReadFile(t, oldPath); got != kfTestOldBinary {
		t.Fatalf("%s = %q, want the previous binary", oldPath, got)
	}
}

// D7: an unusable download must be rejected while the running exe is intact.
func TestKfReplaceBinaryRejectsUnusableNewBinary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"empty", ""},
		{"not a PE file", "hello"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exePath, tmpPath, oldPath := kfStagedReplace(t)
			kfWriteFile(t, tmpPath, tc.content)

			if err := replaceBinary(tmpPath, exePath); err == nil {
				t.Fatal("replaceBinary accepted an unusable download")
			}
			if got := kfReadFile(t, exePath); got != kfTestOldBinary {
				t.Fatalf("exe changed to %q although the download was rejected", got)
			}
			if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
				t.Fatalf("exe was moved aside before the download was validated: %v", err)
			}
			if got := kfReadFile(t, tmpPath); got != tc.content {
				t.Fatalf("temp file changed to %q", got)
			}
		})
	}
}

// C2 / acceptance 1: when the install fails the user must still have a CLI.
func TestKfReplaceBinaryRestoresRunningBinaryWhenInstallFails(t *testing.T) {
	exePath, tmpPath, oldPath := kfStagedReplace(t)
	kfStubRename(t, func(src, dst string) bool { return src == tmpPath && dst == exePath })
	kfStubCopy(t, func(src, _ string) bool { return src == tmpPath })

	if err := replaceBinary(tmpPath, exePath); err == nil {
		t.Fatal("replaceBinary reported success although the new binary never landed")
	}
	if _, err := os.Stat(exePath); err != nil {
		t.Fatalf("xuangene.exe is gone after a failed install: %v", err)
	}
	if got := kfReadFile(t, exePath); got != kfTestOldBinary {
		t.Fatalf("restored exe content = %q, want the old binary", got)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("restore renamed the binary back but left %s behind: %v", oldPath, err)
	}
}

// C3 / D2: the restore must not depend on the operation that was just refused.
func TestKfReplaceBinaryFallsBackToCopyWhenRestoreRenameFails(t *testing.T) {
	exePath, tmpPath, _ := kfStagedReplace(t)
	// Every rename into the install path is refused (install and restore);
	// the install copy is refused too, so only a copy can bring the exe back.
	kfStubRename(t, func(_, dst string) bool { return dst == exePath })
	kfStubCopy(t, func(src, _ string) bool { return src == tmpPath })

	if err := replaceBinary(tmpPath, exePath); err == nil {
		t.Fatal("replaceBinary reported success although the new binary never landed")
	}
	if _, err := os.Stat(exePath); err != nil {
		t.Fatalf("xuangene.exe is gone after the copy restore: %v", err)
	}
	if got := kfReadFile(t, exePath); got != kfTestOldBinary {
		t.Fatalf("restored exe content = %q, want the old binary", got)
	}
}

// C4 / acceptance 2: a total failure must name every asset and the way back.
func TestKfReplaceBinaryReportsEveryAssetWhenRestoreFails(t *testing.T) {
	exePath, tmpPath, oldPath := kfStagedReplace(t)
	kfStubRename(t, func(_, dst string) bool { return dst == exePath })
	kfStubCopy(t, func(src, _ string) bool { return src == tmpPath || src == oldPath })

	err := replaceBinary(tmpPath, exePath)
	if err == nil {
		t.Fatal("replaceBinary reported success although nothing could be installed")
	}
	msg := err.Error()
	for _, want := range []string{oldPath, tmpPath, "Copy-Item"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error does not mention %q:\n%s", want, msg)
		}
	}
	if _, statErr := os.Stat(tmpPath); statErr != nil {
		t.Fatalf("the downloaded binary was deleted although it is the only recovery asset: %v", statErr)
	}
}

// Review follow-up: when the install copy wrote an exe and then failed to clean
// it up, the message must not claim the binary was lost.
func TestKfInstallFailureReportsExeStillInPlace(t *testing.T) {
	exePath, tmpPath, _ := kfStagedReplace(t)
	kfStubRename(t, func(_, dst string) bool { return dst == exePath })
	prev := kfCopyFile
	kfCopyFile = func(src, dst string) error {
		if src == tmpPath {
			// The install copy reached the exe but its cleanup did not remove it.
			_ = os.WriteFile(dst, []byte("MZ-partial"), 0o755)
		}
		return errors.New("copy refused by the test stub")
	}
	t.Cleanup(func() { kfCopyFile = prev })

	err := replaceBinary(tmpPath, exePath)
	if err == nil {
		t.Fatal("replaceBinary reported success although nothing was installed")
	}
	msg := err.Error()
	if strings.Contains(msg, "could not restore the old one") {
		t.Fatalf("message claims the exe was lost although it is still there:\n%s", msg)
	}
	if !strings.Contains(msg, "still in place") || !strings.Contains(msg, exePath) {
		t.Fatalf("message does not name the exe that is still there:\n%s", msg)
	}
	if !strings.Contains(msg, "Copy-Item") {
		t.Fatalf("message lost the manual recovery command:\n%s", msg)
	}
}

// C5: an AV that lets go after a few hundred ms must not fail the update.
func TestKfRenameWithRetryRetriesAccessDenied(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	kfWriteFile(t, src, "payload")

	attempts := 0
	prev := kfRename
	kfRename = func(s, d string) error {
		attempts++
		if attempts < 3 {
			return kfDenyRename(s, d)
		}
		return prev(s, d)
	}
	t.Cleanup(func() { kfRename = prev })

	if err := kfRenameWithRetry(src, dst); err != nil {
		t.Fatalf("kfRenameWithRetry: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("rename attempts = %d, want 3 (two denials then success)", attempts)
	}
	if got := kfReadFile(t, dst); got != "payload" {
		t.Fatalf("renamed content = %q", got)
	}
}

func TestKfRenameWithRetryDoesNotRetryOtherErrors(t *testing.T) {
	attempts := 0
	prev := kfRename
	kfRename = func(src, dst string) error {
		attempts++
		return errors.New("source is gone")
	}
	t.Cleanup(func() { kfRename = prev })

	if err := kfRenameWithRetry(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "dst")); err == nil {
		t.Fatal("kfRenameWithRetry hid a non-retryable error")
	}
	if attempts != 1 {
		t.Fatalf("rename attempts = %d, want 1 (non-retryable errors are returned at once)", attempts)
	}
}

// D4 on a real filesystem: rename refused, copy succeeds. The source cannot be
// deleted while the handle is held, and that must not turn into a failure (P1).
func TestKfMoveOrCopyUsesCopyWhenRenameIsRefused(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.exe")
	dst := filepath.Join(dir, "target.exe")
	kfWriteFile(t, src, kfTestNewBinary)
	kfHoldShareRead(t, src)

	if err := kfMoveOrCopy(src, dst); err != nil {
		t.Fatalf("kfMoveOrCopy: %v", err)
	}
	if got := kfReadFile(t, dst); got != kfTestNewBinary {
		t.Fatalf("copied content = %q", got)
	}
	// Rename would have moved src away; a leftover src proves the copy branch
	// ran, and that a failed delete of the source is tolerated.
	if got := kfReadFile(t, src); got != kfTestNewBinary {
		t.Fatalf("source = %q, want it untouched by the copy branch", got)
	}
}
