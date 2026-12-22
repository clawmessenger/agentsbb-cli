//go:build windows

package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/xuangene/xuangene/server/internal/selfexec"
)

// oldBinarySuffix is appended to the previous executable while a new one is
// being installed. Windows refuses to overwrite a running .exe but allows
// renaming it, so we shuffle the running binary out of the way first.
const oldBinarySuffix = ".old"

// replaceBinary swaps the running executable for the freshly-downloaded one.
// Windows holds an exclusive handle on a running .exe, so the rename-over
// pattern used on Unix fails with "Access is denied". Instead:
//  1. Clear any stale leftover from a previous update.
//  2. Move the running executable aside to exePath+".old".
//  3. Rename the new binary into place.
//  4. If step 3 fails, restore the original so the user isn't stranded.
//
// The leftover .old file is cleaned up on next startup via
// CleanupStaleUpdateArtifacts.
func replaceBinary(tmpPath, exePath string) error {
	oldPath := exePath + oldBinarySuffix

	// === KF-BEGIN (3f9b1d47-6a2c-4e58-9d31-b7c05e8a24f1) ===
	// KF: never touch the running exe unless the download is a usable one.
	if err := kfValidateDownloadedBinary(tmpPath); err != nil {
		return fmt.Errorf("pre-check new binary: %w", err)
	}
	// === KF-END (c2d47a90-5b13-4f68-8e27-9a1fd63c5b80) ===

	// Best-effort cleanup; if this fails (file still locked) the next Rename
	// will surface a useful error.
	_ = os.Remove(oldPath)

	// === KF-BEGIN (8e5a2c91-4d7f-4b36-a0c8-1f72d9be6405) ===
	// KF: every step may fall back to a copy (see kfMoveOrCopy), and the restore
	// must not repeat the operation that was just refused. The error carries the
	// paths needed to recover by hand.
	if err := kfMoveOrCopy(exePath, oldPath); err != nil {
		return fmt.Errorf("move running binary aside: %w", err)
	}

	if err := kfMoveOrCopy(tmpPath, exePath); err != nil {
		// Restore so the user isn't left without a xuangene.exe.
		if rerr := kfMoveOrCopy(oldPath, exePath); rerr != nil {
			return kfInstallFailure(err, rerr, tmpPath, exePath, oldPath)
		}
		return fmt.Errorf("install new binary: %w", err)
	}
	// === KF-END (5c81f3d6-9a47-42e5-b30f-8d6a1c47e9b2) ===

	return nil
}

// CleanupStaleUpdateArtifacts removes leftover `.old` binaries from previous
// updates. Windows can't delete a running .exe, so a prior update may have
// left one behind; once the user restarts, this call reclaims the space.
func CleanupStaleUpdateArtifacts() {
	exePath, err := selfexec.Resolve()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	_ = os.Remove(exePath + oldBinarySuffix)
	// === KF-BEGIN (2c7e4b9a-6d1f-4a83-9e52-7b0d3f61c8a4) ===
	// KF: multi-file updates also leave sidecar backups if a running hub/bridge
	// could not be removed on success; reclaim any same-directory leftovers.
	kfCleanupStaleUpdateArtifactsInDir(filepath.Dir(exePath))
	// === KF-END (9a41d6e3-1b58-4c72-8f03-5e9c2d7a6b18) ===
}

// === KF-BEGIN (41f5c8a9-3d72-4b16-9e05-6c8a2f4d7b31) ===
func kfCleanupStaleUpdateArtifactsInDir(dir string) {
	matches, err := filepath.Glob(filepath.Join(dir, "*.kf-old-*"))
	if err != nil {
		return
	}
	for _, match := range matches {
		_ = os.Remove(match)
	}
}

// === KF-END (8d2b7e64-5a19-4c83-b7f0-1e4a6c9d3f57) ===
