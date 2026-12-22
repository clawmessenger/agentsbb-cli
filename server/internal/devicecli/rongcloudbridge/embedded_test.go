package rongcloudbridge

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEmbeddedBinaryExtractionLifecycle(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("AGENTSBB_BRIDGE_CACHE_DIR", cacheDir)
	t.Setenv("AGENTSBB_RONGCLOUD_BRIDGE", "")

	v1 := &EmbeddedBinary{Data: []byte("#!/bin/sh\necho v1\n"), Version: "1.2.3"}
	path1, err := resolveBinaryWithEmbedded("", v1)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path1) != cacheDir || !strings.HasPrefix(filepath.Base(path1), "agentsbb-rongcloud-bridge-1.2.3-") {
		t.Fatalf("extracted path = %q", path1)
	}
	if runtime.GOOS == "windows" {
		if !strings.HasSuffix(path1, ".exe") {
			t.Fatalf("windows sidecar should have .exe: %q", path1)
		}
	} else {
		if strings.HasSuffix(path1, ".exe") {
			t.Fatalf("non-windows sidecar should not have .exe: %q", path1)
		}
	}
	data, err := os.ReadFile(path1)
	if err != nil || string(data) != string(v1.Data) {
		t.Fatalf("extracted data = %q err=%v", data, err)
	}
	info, err := os.Stat(path1)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("extracted sidecar is not executable: %v", info.Mode())
	}

	path1Again, err := resolveBinaryWithEmbedded("", v1)
	if err != nil || path1Again != path1 {
		t.Fatalf("second resolve = %q err=%v", path1Again, err)
	}
	entries, _ := os.ReadDir(cacheDir)
	if len(entries) != 1 {
		t.Fatalf("cache entries after reuse = %v", entries)
	}

	v2 := &EmbeddedBinary{Data: []byte("#!/bin/sh\necho v2\n"), Version: "1.2.4"}
	path2, err := resolveBinaryWithEmbedded("", v2)
	if err != nil || path2 == path1 {
		t.Fatalf("upgraded path = %q err=%v", path2, err)
	}
	if _, err := os.Stat(path1); !os.IsNotExist(err) {
		t.Fatalf("old embedded sidecar should be cleaned up: %v", err)
	}
	data, _ = os.ReadFile(path2)
	if string(data) != string(v2.Data) {
		t.Fatalf("upgraded data = %q", data)
	}
	entries, _ = os.ReadDir(cacheDir)
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path2) {
		t.Fatalf("cache entries after upgrade = %v", entries)
	}

	if got, err := resolveBinaryWithEmbedded("explicit-bridge", v2); err != nil || got != "explicit-bridge" {
		t.Fatalf("explicit override = %q err=%v", got, err)
	}
	t.Setenv("AGENTSBB_RONGCLOUD_BRIDGE", "env-bridge")
	if got, err := resolveBinaryWithEmbedded("", v2); err != nil || got != "env-bridge" {
		t.Fatalf("env override = %q err=%v", got, err)
	}
}

func TestEmbeddedBinaryExtractionErrorAndRegistration(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTSBB_BRIDGE_CACHE_DIR", blocker)
	t.Setenv("AGENTSBB_RONGCLOUD_BRIDGE", "")
	t.Setenv("PATH", "")
	if _, err := resolveBinaryWithEmbedded("", &EmbeddedBinary{Data: []byte("x"), Version: "1"}); err == nil ||
		!strings.Contains(err.Error(), "extract embedded sidecar") {
		t.Fatalf("extraction error = %v", err)
	}

	previous := embeddedBinary.Load()
	defer embeddedBinary.Store(previous)
	RegisterEmbedded(nil, "ignored")
	if embeddedBinary.Load() != previous {
		t.Fatal("empty embedded data should be ignored")
	}
	RegisterEmbedded([]byte("bundle"), "9.9.9")
	if !EmbeddedRegistered() || embeddedBinary.Load().Version != "9.9.9" {
		t.Fatalf("registered embedded = %+v", embeddedBinary.Load())
	}
}
