package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type kfTestArchiveEntry struct {
	name string
	typ  byte
	data string
}

func kfTestPlatformNames() (exe, hub, bridge string) {
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	return "xuangene" + suffix, kfRcHubBinaryBase + suffix, kfRcBridgeBinaryBase + suffix
}

func kfTestBinaryBytes(tag string) []byte {
	if runtime.GOOS == "windows" {
		return []byte("MZ-" + tag)
	}
	return []byte(tag)
}

func buildKfTestTarGz(t *testing.T, entries []kfTestArchiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Mode: 0o755, Typeflag: e.typ, Size: int64(len(e.data))}
		if e.typ == tar.TypeDir || e.typ == tar.TypeSymlink {
			hdr.Size = 0
			if e.typ == tar.TypeSymlink {
				hdr.Linkname = "xuangene"
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if e.typ == tar.TypeReg && e.data != "" {
			if _, err := tw.Write([]byte(e.data)); err != nil {
				t.Fatalf("tar write %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func buildKfTestZip(t *testing.T, entries []kfTestArchiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.typ == tar.TypeDir {
			hdr.SetMode(os.ModeDir | 0o755)
		} else if e.typ == tar.TypeSymlink {
			hdr.SetMode(os.ModeSymlink | 0o777)
		} else {
			hdr.SetMode(0o755)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("zip create %s: %v", e.name, err)
		}
		if e.typ == tar.TypeReg && e.data != "" {
			if _, err := w.Write([]byte(e.data)); err != nil {
				t.Fatalf("zip write %s: %v", e.name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestKfUpdateArchiveNames(t *testing.T) {
	cases := []struct {
		goos, goarch string
		want         int
	}{
		{"windows", "amd64", 3},
		{"windows", "arm64", 1},
		{"darwin", "arm64", 3},
		{"darwin", "amd64", 1},
		{"linux", "amd64", 3},
		{"linux", "arm64", 3},
	}
	for _, tc := range cases {
		exe, required := kfUpdateArchiveNames(tc.goos, tc.goarch)
		if len(required) != tc.want || required[0] != exe {
			t.Fatalf("%s/%s: exe=%q required=%v, want %d files", tc.goos, tc.goarch, exe, required, tc.want)
		}
	}
}

func TestKfExtractWhitelistedTarGz(t *testing.T) {
	exe, hub, bridge := kfTestPlatformNames()
	required := []string{exe, hub, bridge}
	archive := buildKfTestTarGz(t, []kfTestArchiveEntry{
		{name: "dist/", typ: tar.TypeDir},
		{name: "nested/" + exe, typ: tar.TypeReg, data: "x"},
		{name: hub, typ: tar.TypeReg, data: "h"},
		{name: bridge, typ: tar.TypeReg, data: "b"},
		{name: "README.txt", typ: tar.TypeReg, data: "ignored"},
	})
	files, err := kfExtractWhitelistedFromTarGz(bytes.NewReader(archive), required)
	if err != nil {
		t.Fatalf("extract valid tar: %v", err)
	}
	if string(files[exe]) != "x" || string(files[hub]) != "h" || string(files[bridge]) != "b" {
		t.Fatalf("extracted = %v", files)
	}

	// Missing a required binary fails.
	partial := buildKfTestTarGz(t, []kfTestArchiveEntry{
		{name: exe, typ: tar.TypeReg, data: "x"},
		{name: hub, typ: tar.TypeReg, data: "h"},
	})
	if _, err := kfExtractWhitelistedFromTarGz(bytes.NewReader(partial), required); err == nil {
		t.Fatal("tar missing bridge must fail on an rc_hub available platform")
	}

	// Path traversal is rejected even when the base name matches.
	traversal := buildKfTestTarGz(t, []kfTestArchiveEntry{
		{name: "../" + exe, typ: tar.TypeReg, data: "x"},
		{name: hub, typ: tar.TypeReg, data: "h"},
		{name: bridge, typ: tar.TypeReg, data: "b"},
	})
	if _, err := kfExtractWhitelistedFromTarGz(bytes.NewReader(traversal), required); err == nil ||
		!strings.Contains(err.Error(), "unsafe entry") {
		t.Fatalf("traversal error = %v, want unsafe entry", err)
	}

	// Non-regular entry carrying a whitelisted name is rejected.
	symlink := buildKfTestTarGz(t, []kfTestArchiveEntry{
		{name: exe, typ: tar.TypeReg, data: "x"},
		{name: hub, typ: tar.TypeSymlink},
		{name: bridge, typ: tar.TypeReg, data: "b"},
	})
	if _, err := kfExtractWhitelistedFromTarGz(bytes.NewReader(symlink), required); err == nil ||
		!strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("symlink error = %v, want not a regular file", err)
	}
}

func TestKfExtractWhitelistedZip(t *testing.T) {
	exe, hub, bridge := kfTestPlatformNames()
	required := []string{exe, hub, bridge}
	archive := buildKfTestZip(t, []kfTestArchiveEntry{
		{name: "dist/", typ: tar.TypeDir},
		{name: exe, typ: tar.TypeReg, data: "x"},
		{name: hub, typ: tar.TypeReg, data: "h"},
		{name: bridge, typ: tar.TypeReg, data: "b"},
	})
	files, err := kfExtractWhitelistedFromZip(bytes.NewReader(archive), required)
	if err != nil {
		t.Fatalf("extract valid zip: %v", err)
	}
	if string(files[exe]) != "x" || string(files[hub]) != "h" || string(files[bridge]) != "b" {
		t.Fatalf("extracted = %v", files)
	}

	traversal := buildKfTestZip(t, []kfTestArchiveEntry{
		{name: "../" + exe, typ: tar.TypeReg, data: "x"},
	})
	if _, err := kfExtractWhitelistedFromZip(bytes.NewReader(traversal), required); err == nil ||
		!strings.Contains(err.Error(), "unsafe entry") {
		t.Fatalf("zip traversal error = %v, want unsafe entry", err)
	}

	missing := buildKfTestZip(t, []kfTestArchiveEntry{
		{name: exe, typ: tar.TypeReg, data: "x"},
	})
	if _, err := kfExtractWhitelistedFromZip(bytes.NewReader(missing), required); err == nil {
		t.Fatal("zip missing hub/bridge must fail")
	}
}

func TestKfInstallDownloadedArchiveEndToEnd(t *testing.T) {
	dir := t.TempDir()
	exeName, required := kfUpdateArchiveNames(runtime.GOOS, runtime.GOARCH)
	exePath := filepath.Join(dir, exeName)
	writeFile(t, exePath, kfTestBinaryBytes("old-exe"), 0o755)

	entries := []kfTestArchiveEntry{
		{name: "dist/", typ: tar.TypeDir},
	}
	for _, name := range required {
		tag := "new-" + name
		data := string(kfTestBinaryBytes(tag))
		if name != exeName {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				t.Fatalf("unexpected pre-existing %s", name)
			}
		}
		entries = append(entries, kfTestArchiveEntry{name: name, typ: tar.TypeReg, data: data})
	}
	var archive []byte
	if runtime.GOOS == "windows" {
		archive = buildKfTestZip(t, entries)
	} else {
		archive = buildKfTestTarGz(t, entries)
	}

	origStop := kfRunHubStopAll
	kfRunHubStopAll = func(string) error { return nil }
	t.Cleanup(func() { kfRunHubStopAll = origStop })

	if err := kfInstallDownloadedArchive(exePath, archive); err != nil {
		t.Fatalf("install downloaded archive: %v", err)
	}
	for _, name := range required {
		got := readFile(t, filepath.Join(dir, name))
		if !bytes.Equal(got, kfTestBinaryBytes("new-"+name)) {
			t.Fatalf("%s content = %q, want new data", name, got)
		}
	}
}

func TestKfInstallUpdateFilesReplacesAllAndStopsHub(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Keep the hook paths exercised on Windows too; validation needs MZ headers.
	}
	dir := t.TempDir()
	exe, hub, bridge := kfTestPlatformNames()
	oldExe := kfTestBinaryBytes("old-exe")
	oldHub := kfTestBinaryBytes("old-hub")
	oldBridge := kfTestBinaryBytes("old-bridge")
	writeFile(t, filepath.Join(dir, exe), oldExe, 0o755)
	writeFile(t, filepath.Join(dir, hub), oldHub, 0o755)
	writeFile(t, filepath.Join(dir, bridge), oldBridge, 0o755)

	var stopCalls []string
	origStop := kfRunHubStopAll
	kfRunHubStopAll = func(hubPath string) error {
		stopCalls = append(stopCalls, hubPath)
		return nil
	}
	t.Cleanup(func() { kfRunHubStopAll = origStop })

	newExe := kfTestBinaryBytes("new-exe")
	newHub := kfTestBinaryBytes("new-hub")
	newBridge := kfTestBinaryBytes("new-bridge")
	err := kfInstallUpdateFiles(dir, exe, []kfUpdateFile{
		{Name: exe, Data: newExe},
		{Name: hub, Data: newHub},
		{Name: bridge, Data: newBridge},
	})
	if err != nil {
		t.Fatalf("install update files: %v", err)
	}
	if len(stopCalls) != 1 || stopCalls[0] != filepath.Join(dir, hub) {
		t.Fatalf("stop --all calls = %v, want [%s]", stopCalls, filepath.Join(dir, hub))
	}
	gotExe := readFile(t, filepath.Join(dir, exe))
	gotHub := readFile(t, filepath.Join(dir, hub))
	gotBridge := readFile(t, filepath.Join(dir, bridge))
	if !bytes.Equal(gotExe, newExe) || !bytes.Equal(gotHub, newHub) || !bytes.Equal(gotBridge, newBridge) {
		t.Fatalf("installed contents = %q/%q/%q", gotExe, gotHub, gotBridge)
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{exe, hub, bridge} {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("stat %s: %v", name, err)
			}
			if info.Mode().Perm() != 0o755 {
				t.Fatalf("%s mode = %o, want 0755", name, info.Mode().Perm())
			}
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".old") || strings.Contains(e.Name(), ".kf-old-") || strings.HasPrefix(e.Name(), "xuangene-update-") {
			t.Fatalf("leftover artifact after successful install: %s", e.Name())
		}
	}

	// stop --all failure is logged but does not block the replace.
	kfRunHubStopAll = func(string) error { return errors.New("stop failed") }
	err = kfInstallUpdateFiles(dir, exe, []kfUpdateFile{{Name: exe, Data: kfTestBinaryBytes("new2")}})
	if err != nil {
		t.Fatalf("install with failing stop: %v", err)
	}
}

func TestKfInstallUpdateFilesRollbackOnFailure(t *testing.T) {
	dir := t.TempDir()
	exe, hub, bridge := kfTestPlatformNames()
	oldExe := kfTestBinaryBytes("old-exe")
	oldHub := kfTestBinaryBytes("old-hub")
	oldBridge := kfTestBinaryBytes("old-bridge")
	writeFile(t, filepath.Join(dir, exe), oldExe, 0o755)
	writeFile(t, filepath.Join(dir, hub), oldHub, 0o755)
	writeFile(t, filepath.Join(dir, bridge), oldBridge, 0o755)

	origStop := kfRunHubStopAll
	kfRunHubStopAll = func(string) error { return nil }
	t.Cleanup(func() { kfRunHubStopAll = origStop })

	origMove := kfMoveUpdateFile
	kfMoveUpdateFile = func(src, dst string) error {
		if strings.HasSuffix(dst, bridge) && strings.HasPrefix(filepath.Base(src), "xuangene-update-") {
			return errors.New("injected bridge replace failure")
		}
		return origMove(src, dst)
	}
	t.Cleanup(func() { kfMoveUpdateFile = origMove })

	err := kfInstallUpdateFiles(dir, exe, []kfUpdateFile{
		{Name: exe, Data: kfTestBinaryBytes("new-exe")},
		{Name: hub, Data: kfTestBinaryBytes("new-hub")},
		{Name: bridge, Data: kfTestBinaryBytes("new-bridge")},
	})
	if err == nil || !strings.Contains(err.Error(), "injected bridge replace failure") {
		t.Fatalf("install error = %v, want injected failure", err)
	}
	if got := readFile(t, filepath.Join(dir, exe)); !bytes.Equal(got, oldExe) {
		t.Fatalf("exe after rollback = %q, want old", got)
	}
	if got := readFile(t, filepath.Join(dir, hub)); !bytes.Equal(got, oldHub) {
		t.Fatalf("hub after rollback = %q, want old", got)
	}
	if got := readFile(t, filepath.Join(dir, bridge)); !bytes.Equal(got, oldBridge) {
		t.Fatalf("bridge after rollback = %q, want old", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".kf-old-") || strings.HasPrefix(e.Name(), "xuangene-update-") {
			t.Fatalf("leftover artifact after rollback: %s", e.Name())
		}
	}
}

func TestKfInstallUpdateFilesRollbackOldSingleFileLayout(t *testing.T) {
	dir := t.TempDir()
	exe, hub, bridge := kfTestPlatformNames()
	oldExe := kfTestBinaryBytes("old-single-exe")
	writeFile(t, filepath.Join(dir, exe), oldExe, 0o755)

	origStop := kfRunHubStopAll
	kfRunHubStopAll = func(string) error { return nil }
	t.Cleanup(func() { kfRunHubStopAll = origStop })

	origMove := kfMoveUpdateFile
	kfMoveUpdateFile = func(src, dst string) error {
		if strings.HasSuffix(dst, bridge) && strings.HasPrefix(filepath.Base(src), "xuangene-update-") {
			return errors.New("injected bridge failure")
		}
		return origMove(src, dst)
	}
	t.Cleanup(func() { kfMoveUpdateFile = origMove })

	err := kfInstallUpdateFiles(dir, exe, []kfUpdateFile{
		{Name: exe, Data: kfTestBinaryBytes("new-exe")},
		{Name: hub, Data: kfTestBinaryBytes("new-hub")},
		{Name: bridge, Data: kfTestBinaryBytes("new-bridge")},
	})
	if err == nil {
		t.Fatal("expected injected failure")
	}
	if got := readFile(t, filepath.Join(dir, exe)); !bytes.Equal(got, oldExe) {
		t.Fatalf("old single-file xuangene not restored: %q", got)
	}
	for _, name := range []string{hub, bridge} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should not remain after rollback (err=%v)", name, err)
		}
	}
}

func TestKfInstallUpdateFilesSkipsStopWhenNoHubBinary(t *testing.T) {
	dir := t.TempDir()
	exe, _, _ := kfTestPlatformNames()
	writeFile(t, filepath.Join(dir, exe), kfTestBinaryBytes("old-exe"), 0o755)
	t.Setenv("PATH", "")

	origStop := kfRunHubStopAll
	called := false
	kfRunHubStopAll = func(string) error {
		called = true
		return nil
	}
	t.Cleanup(func() { kfRunHubStopAll = origStop })

	if err := kfInstallUpdateFiles(dir, exe, []kfUpdateFile{{Name: exe, Data: kfTestBinaryBytes("new-exe")}}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if called {
		t.Fatal("stop --all must not run when no hub binary exists")
	}
}

func TestKfInstallUpdateFilesRejectsUnsafeName(t *testing.T) {
	dir := t.TempDir()
	if err := kfInstallUpdateFiles(dir, "xuangene", []kfUpdateFile{{Name: "../xuangene", Data: []byte("x")}}); err == nil {
		t.Fatal("path traversal name must be rejected")
	}
}

func writeFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}
