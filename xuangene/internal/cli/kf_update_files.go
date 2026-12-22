package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	kfRcHubBinaryBase    = "agentsbb-rc-hub"
	kfRcBridgeBinaryBase = "agentsbb-rongcloud-bridge"
	kfHubStopTimeout     = 10 * time.Second
)

var (
	kfMoveUpdateFile = kfMoveUpdateFileImpl
	kfRunHubStopAll  = func(hubPath string) error {
		ctx, cancel := context.WithTimeout(context.Background(), kfHubStopTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, hubPath, "stop", "--all")
		cmd.WaitDelay = 2 * time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
)

type kfUpdateFile struct {
	Name string
	Data []byte
}

// kfUpdateArchiveNames returns the xuangene binary name and the whitelist of
// archive entries required for the target platform. rc_hub available platforms
// require all three binaries; other platforms only install xuangene.
func kfUpdateArchiveNames(goos, goarch string) (string, []string) {
	suffix := ""
	if goos == "windows" {
		suffix = ".exe"
	}
	exeName := "xuangene" + suffix
	osName := goos
	if osName == "darwin" {
		osName = "macos"
	}
	required := []string{exeName}
	if kfRcHubAvailability(osName, goarch) == KfRcHubAvailable {
		required = append(required, kfRcHubBinaryBase+suffix, kfRcBridgeBinaryBase+suffix)
	}
	return exeName, required
}

// kfArchiveEntryBase returns the bare file name for an archive entry after
// rejecting absolute paths, drive-qualified paths and any ".." segment.
func kfArchiveEntryBase(name string) (string, bool) {
	if name == "" || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") {
		return "", false
	}
	if len(name) >= 2 && name[1] == ':' {
		return "", false
	}
	if strings.HasSuffix(name, "/") || strings.HasSuffix(name, "\\") {
		return "", false
	}
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) == 0 {
		return "", false
	}
	for _, p := range parts {
		if p == ".." {
			return "", false
		}
	}
	return parts[len(parts)-1], true
}

func kfWantedSet(required []string) map[string]bool {
	wanted := make(map[string]bool, len(required))
	for _, name := range required {
		wanted[name] = true
	}
	return wanted
}

func kfCheckRequired(files map[string][]byte, required []string) error {
	for _, name := range required {
		if _, ok := files[name]; !ok {
			return fmt.Errorf("archive is missing required file %q", name)
		}
	}
	return nil
}

func kfExtractWhitelistedFromTarGz(r io.Reader, required []string) (map[string][]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("gzip reader: %w", err)
	}
	defer gz.Close()

	wanted := kfWantedSet(required)
	files := make(map[string][]byte, len(required))
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeDir || hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		base, ok := kfArchiveEntryBase(hdr.Name)
		if !ok {
			return nil, fmt.Errorf("archive contains unsafe entry %q", hdr.Name)
		}
		if !wanted[base] {
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return nil, fmt.Errorf("archive entry %q is not a regular file", hdr.Name)
		}
		if _, seen := files[base]; seen {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", base, err)
		}
		files[base] = data
	}
	if err := kfCheckRequired(files, required); err != nil {
		return nil, err
	}
	return files, nil
}

func kfExtractWhitelistedFromZip(r io.Reader, required []string) (map[string][]byte, error) {
	buf, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read zip data: %w", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf), int64(len(buf)))
	if err != nil {
		return nil, fmt.Errorf("zip reader: %w", err)
	}

	wanted := kfWantedSet(required)
	files := make(map[string][]byte, len(required))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base, ok := kfArchiveEntryBase(f.Name)
		if !ok {
			return nil, fmt.Errorf("archive contains unsafe entry %q", f.Name)
		}
		if !wanted[base] {
			continue
		}
		if !f.FileInfo().Mode().IsRegular() {
			return nil, fmt.Errorf("archive entry %q is not a regular file", f.Name)
		}
		if _, seen := files[base]; seen {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %q: %w", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", base, err)
		}
		files[base] = data
	}
	if err := kfCheckRequired(files, required); err != nil {
		return nil, err
	}
	return files, nil
}

// kfFindHubBinary looks for agentsbb-rc-hub beside xuangene first, then PATH.
func kfFindHubBinary(dir string) string {
	name := kfRcHubBinaryBase
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	local := filepath.Join(dir, name)
	if info, err := os.Stat(local); err == nil && !info.IsDir() {
		return local
	}
	if p, err := exec.LookPath(kfRcHubBinaryBase); err == nil {
		return p
	}
	return ""
}

func kfStopHubAllBeforeUpdate(dir string) {
	hub := kfFindHubBinary(dir)
	if hub == "" {
		return
	}
	if err := kfRunHubStopAll(hub); err != nil {
		slog.Warn("rc-hub stop --all failed before update", "hub", hub, "error", err)
	}
}

func kfInstallDownloadedArchive(exePath string, archiveData []byte) error {
	exeName, required := kfUpdateArchiveNames(runtime.GOOS, runtime.GOARCH)
	var (
		files map[string][]byte
		err   error
	)
	if runtime.GOOS == "windows" {
		files, err = kfExtractWhitelistedFromZip(bytes.NewReader(archiveData), required)
	} else {
		files, err = kfExtractWhitelistedFromTarGz(bytes.NewReader(archiveData), required)
	}
	if err != nil {
		return fmt.Errorf("extract update files: %w", err)
	}
	installFiles := make([]kfUpdateFile, 0, len(required))
	for _, name := range required {
		installFiles = append(installFiles, kfUpdateFile{Name: name, Data: files[name]})
	}
	dir := filepath.Dir(exePath)
	if err := kfInstallUpdateFiles(dir, exeName, installFiles); err != nil {
		return err
	}
	return nil
}

type kfStagedUpdate struct {
	file       kfUpdateFile
	tmpPath    string
	target     string
	backup     string
	hadOld     bool
	backupDone bool
	replaced   bool
}

func kfInstallUpdateFiles(dir, exeName string, files []kfUpdateFile) error {
	for _, f := range files {
		if f.Name == "" || strings.ContainsAny(f.Name, `/\`) || f.Name == "." || f.Name == ".." {
			return fmt.Errorf("invalid update file name %q", f.Name)
		}
	}

	// Stage all files before touching the installation directory's executables.
	staged := make([]*kfStagedUpdate, 0, len(files))
	cleanupTemps := func() {
		for _, s := range staged {
			if s.tmpPath != "" {
				_ = os.Remove(s.tmpPath)
			}
		}
	}
	for i, f := range files {
		tmpFile, err := os.CreateTemp(dir, "xuangene-update-*")
		if err != nil {
			cleanupTemps()
			return fmt.Errorf("create temp file for %s: %w", f.Name, err)
		}
		tmpPath := tmpFile.Name()
		if _, err := tmpFile.Write(f.Data); err != nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
			cleanupTemps()
			return fmt.Errorf("write temp file for %s: %w", f.Name, err)
		}
		if err := tmpFile.Close(); err != nil {
			_ = os.Remove(tmpPath)
			cleanupTemps()
			return fmt.Errorf("close temp file for %s: %w", f.Name, err)
		}
		target := filepath.Join(dir, f.Name)
		mode := os.FileMode(0o755)
		if f.Name == exeName {
			if info, err := os.Stat(target); err == nil {
				mode = info.Mode()
			}
		}
		if err := os.Chmod(tmpPath, mode); err != nil {
			_ = os.Remove(tmpPath)
			cleanupTemps()
			return fmt.Errorf("chmod temp file for %s: %w", f.Name, err)
		}
		if f.Name == exeName {
			if err := kfPrecheckStagedBinary(tmpPath); err != nil {
				_ = os.Remove(tmpPath)
				cleanupTemps()
				return fmt.Errorf("pre-check new binary: %w", err)
			}
		}
		backup := ""
		if _, err := os.Stat(target); err == nil {
			if runtime.GOOS == "windows" && f.Name == exeName {
				backup = target + ".old"
			} else {
				backup = fmt.Sprintf("%s.kf-old-%d-%d", target, os.Getpid(), i)
			}
		}
		staged = append(staged, &kfStagedUpdate{
			file:    f,
			tmpPath: tmpPath,
			target:  target,
			backup:  backup,
			hadOld:  backup != "",
		})
	}

	kfStopHubAllBeforeUpdate(dir)

	rollback := func() error {
		var firstErr error
		for i := len(staged) - 1; i >= 0; i-- {
			s := staged[i]
			if s.replaced {
				if err := os.Remove(s.target); err != nil && !os.IsNotExist(err) {
					if firstErr == nil {
						firstErr = fmt.Errorf("remove %s for rollback: %w", s.target, err)
					}
				}
			}
			if s.backupDone {
				if err := kfMoveUpdateFile(s.backup, s.target); err != nil {
					if firstErr == nil {
						firstErr = fmt.Errorf("restore %s from %s: %w", s.target, s.backup, err)
					}
				} else {
					s.backupDone = false
				}
			}
		}
		return firstErr
	}

	for _, s := range staged {
		if s.hadOld {
			_ = os.Remove(s.backup)
			if err := kfMoveUpdateFile(s.target, s.backup); err != nil {
				rollbackErr := rollback()
				cleanupTemps()
				if rollbackErr != nil {
					return fmt.Errorf("move %s aside: %v (rollback failed: %v)", s.target, err, rollbackErr)
				}
				return fmt.Errorf("move %s aside: %w", s.target, err)
			}
			s.backupDone = true
		}
		if err := kfMoveUpdateFile(s.tmpPath, s.target); err != nil {
			rollbackErr := rollback()
			// Preserve the staged xuangene download if the executable is gone.
			if s.file.Name == exeName {
				if _, statErr := os.Stat(s.target); statErr != nil {
					s.tmpPath = ""
				}
			}
			cleanupTemps()
			if rollbackErr != nil {
				return fmt.Errorf("install %s: %v (and failed to restore: %v)", s.target, err, rollbackErr)
			}
			return fmt.Errorf("install new binary: %w", err)
		}
		s.tmpPath = ""
		s.replaced = true
	}

	// Success: drop backups (Windows may fail to delete the old running exe;
	// CleanupStaleUpdateArtifacts reclaims xuangene.exe.old on next start).
	for _, s := range staged {
		if s.backupDone && s.backup != "" {
			_ = os.Remove(s.backup)
		}
	}
	return nil
}
