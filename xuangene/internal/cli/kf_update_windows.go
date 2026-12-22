//go:build windows

package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Self-update hardening for Windows.
//
// The upstream install sequence relied on two renames: move the running exe
// aside, rename the download into its place. One field machine refused the
// second rename (and the rollback, which repeated the same operation) while
// still allowing a plain copy, which left the user without any executable.
// Everything below exists so that a refused rename degrades instead of losing
// the install.

const (
	kfRenameAttempts = 10
	kfRenameDelay    = 200 * time.Millisecond
)

// kfRename and kfCopyFile are os.Rename / the copy below. The tests replace
// them to reproduce a refusal that cannot be produced on demand (an AV
// blocking one operation but not the other).
var (
	kfRename   = os.Rename
	kfCopyFile = kfCopyFileImpl
)

// kfRenameWithRetry retries the two errors an antivirus / indexer / sync client
// produces while it holds the file open; anything else is returned at once.
func kfRenameWithRetry(src, dst string) error {
	var err error
	for attempt := 0; attempt < kfRenameAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(kfRenameDelay)
		}
		if err = kfRename(src, dst); err == nil {
			return nil
		}
		if !kfRetryableRenameError(err) {
			return err
		}
	}
	return err
}

// kfErrorSharingViolation is Windows ERROR_SHARING_VIOLATION (32); the syscall
// package only exports ERROR_ACCESS_DENIED.
const kfErrorSharingViolation syscall.Errno = 32

func kfRetryableRenameError(err error) bool {
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) || errors.Is(err, kfErrorSharingViolation)
}

// kfMoveOrCopy moves src to dst but falls back to copy + delete, because a copy
// is the one operation the field environment let through. A failed delete of
// the source is ignored: dst is already complete.
func kfMoveOrCopy(src, dst string) error {
	rerr := kfRenameWithRetry(src, dst)
	if rerr == nil {
		return nil
	}
	if cerr := kfCopyFile(src, dst); cerr != nil {
		return fmt.Errorf("rename failed (%v), copy failed: %w", rerr, cerr)
	}
	_ = os.Remove(src)
	return nil
}

func kfCopyFileImpl(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	if copyErr == nil {
		// This path writes the final exe name directly (no rename), so flush the
		// data first: a power cut would otherwise leave a truncated binary.
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		// A half-written exe would look like an installed one; drop it so the
		// failure is unambiguous (and the caller keeps the download).
		_ = os.Remove(dst)
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}
	return nil
}

// kfValidateDownloadedBinary refuses to move the running exe aside unless the
// download looks like a Windows executable: every asset is still in place if it
// does not.
func kfValidateDownloadedBinary(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if info.Size() < 2 {
		return fmt.Errorf("file is %d bytes", info.Size())
	}
	var magic [2]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if magic[0] != 'M' || magic[1] != 'Z' {
		return fmt.Errorf("not a Windows executable (header %q)", magic)
	}
	return nil
}

// kfInstallFailure is the "new binary did not land and the old one could not be
// restored" error. It names every asset and gives the one manual command the
// field environment allows (copy, not rename).
func kfInstallFailure(installErr, restoreErr error, tmpPath, exePath, oldPath string) error {
	oldState := "yes"
	if _, err := os.Stat(oldPath); err != nil {
		oldState = "no"
	}
	// The install copy may have written the exe and then failed to clean up, so
	// the exe can still be there — in that case do not claim it was lost.
	headline := "Could not install the new binary and could not restore the old one."
	if _, err := os.Stat(exePath); err == nil {
		headline = "Could not install the new binary. " + exePath + " is still in place but may be incomplete."
	}
	return fmt.Errorf(`install new binary: %v (and failed to restore: %v)
%s
  install dir : %s
  old binary  : %s (exists: %s)
  new binary  : %s (kept for recovery)
To restore the old binary, run (PowerShell):
  Copy-Item "%s" "%s"`, installErr, restoreErr, headline, filepath.Dir(exePath), oldPath, oldState, tmpPath, oldPath, exePath)
}
