package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionAndPlatformHelpers(t *testing.T) {
	cases := map[string]string{
		"agentsbb-v1.3.93":     "1.3.93",
		"clawmessenger-v1.2.3": "1.2.3",
		"release-2.0.1-hotfix": "2.0.1",
		"agentsbb-v10.20.30":   "10.20.30",
	}
	for tag, want := range cases {
		if got := VersionFromTag(tag); got != want {
			t.Fatalf("VersionFromTag(%q) = %q, want %q", tag, got, want)
		}
	}
	if CompareVersions("1.3.10", "1.3.9") != 1 {
		t.Fatal("1.3.10 should be newer than 1.3.9")
	}
	if CompareVersions("1.3.0-rc.1", "1.3.0") != 0 {
		t.Fatal("prerelease suffix should be ignored")
	}
	if CompareVersions("1.2.0", "1.3.0") != -1 {
		t.Fatal("1.2.0 should be older than 1.3.0")
	}
	if got := AssetNameForPlatform("win32", "x64"); got != "agentsbb-windows-x64.exe" {
		t.Fatalf("windows asset = %q", got)
	}
	if got := AssetNameForPlatform("linux", "arm64"); got != "agentsbb-linux-arm64" {
		t.Fatalf("linux arm asset = %q", got)
	}
	if got := AssetNameForPlatform("darwin", "amd64"); got != "" {
		t.Fatalf("unsupported platform should have no asset, got %q", got)
	}
}

func TestParseSha256Sums(t *testing.T) {
	sums := "  " + strings.Repeat("A", 64) + "  agentsbb-windows-x64.exe\n" +
		strings.Repeat("b", 64) + " *agentsbb-linux-x64\ninvalid line\n"
	parsed := ParseSha256Sums(sums)
	if parsed["agentsbb-linux-x64"] != strings.Repeat("b", 64) {
		t.Fatalf("linux sum = %q", parsed["agentsbb-linux-x64"])
	}
	if parsed["agentsbb-windows-x64.exe"] != strings.Repeat("a", 64) {
		t.Fatalf("windows sum = %q", parsed["agentsbb-windows-x64.exe"])
	}
	if len(parsed) != 2 {
		t.Fatalf("unexpected parsed entries: %v", parsed)
	}
}

func TestFetchLatestReleaseFallsBackToCDN(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/"+ReleasesRepo+"/releases/latest" {
			http.Error(w, "rate limited", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/"+ReleasesRepo+"/releases/latest/download/") {
			w.Header().Set("Location", server.URL+"/"+ReleasesRepo+"/releases/download/agentsbb-v9.9.9/"+filepath.Base(r.URL.Path))
			w.WriteHeader(http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	t.Setenv("AGENTSBB_UPDATE_API", server.URL)
	t.Setenv("AGENTSBB_UPDATE_WEB", server.URL)
	release, err := FetchLatestRelease(context.Background(), server.Client(), "win32", "x64")
	if err != nil {
		t.Fatalf("FetchLatestRelease: %v", err)
	}
	if release.Version != "9.9.9" || release.Tag != "agentsbb-v9.9.9" || release.Source != "cdn" {
		t.Fatalf("unexpected release: %+v", release)
	}
	if len(release.Assets) == 0 {
		t.Fatal("CDN fallback should populate the known asset list")
	}
}

func TestStageApplyHealAndCleanup(t *testing.T) {
	newBytes := []byte("new-binary-image")
	sum := sha256.Sum256(newBytes)
	sumHex := hex.EncodeToString(sum[:])
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/"+ReleasesRepo+"/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "agentsbb-v2.0.0",
				"assets": []map[string]any{
					{"name": "agentsbb-windows-x64.exe", "browser_download_url": server.URL + "/bin", "size": len(newBytes)},
					{"name": "SHA256SUMS", "browser_download_url": server.URL + "/sums", "size": 80},
				},
			})
		case r.URL.Path == "/sums":
			_, _ = w.Write([]byte(sumHex + "  agentsbb-windows-x64.exe\n"))
		case r.URL.Path == "/bin":
			_, _ = w.Write(newBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("AGENTSBB_UPDATE_API", server.URL)
	t.Setenv("AGENTSBB_UPDATE_WEB", server.URL)
	dir := t.TempDir()
	target := filepath.Join(dir, "agentsbb.exe")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := CheckForUpdate(context.Background(), server.Client(), "1.0.0", "win32", "x64")
	if err != nil {
		t.Fatalf("CheckForUpdate: %v", err)
	}
	if !plan.UpdateAvailable || plan.LatestVersion != "2.0.0" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	staged, err := StageUpdate(context.Background(), server.Client(), plan.Release, target, "win32", "x64")
	if err != nil {
		t.Fatalf("StageUpdate: %v", err)
	}
	if data, err := os.ReadFile(staged.Path); err != nil || string(data) != string(newBytes) {
		t.Fatalf("staged content = %q, err=%v", data, err)
	}
	applied := ApplyStagedUpdate(target, "win32")
	if !applied.Applied || applied.Version != "2.0.0" {
		t.Fatalf("apply failed: %+v", applied)
	}
	if data, _ := os.ReadFile(target); string(data) != string(newBytes) {
		t.Fatalf("target content = %q", data)
	}
	oldBackup := target + BackupSuffix + "1000"
	if err := os.WriteFile(oldBackup, []byte("older"), 0o755); err != nil {
		t.Fatal(err)
	}
	removed := CleanupStaleBackups(target, 1)
	if len(removed) != 1 || removed[0] != filepath.Base(oldBackup) {
		t.Fatalf("cleanup removed %v", removed)
	}
	if _, err := os.Stat(oldBackup); !os.IsNotExist(err) {
		t.Fatal("older backup should have been removed")
	}
	// Simulate a crash between the two renames: target missing, staged present.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	recovery := target + StagedSuffix + "3.0.0"
	if err := os.WriteFile(recovery, []byte("recovery-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	healed := HealInstall(target)
	if !healed.Healed || healed.Staged != recovery {
		t.Fatalf("heal result: %+v", healed)
	}
	if data, _ := os.ReadFile(target); string(data) != "recovery-binary" {
		t.Fatalf("healed content = %q", data)
	}
	// A zero-byte staged file must not be trusted; fall back to the backup.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target+StagedSuffix+"4.0.0", nil, 0o755); err != nil {
		t.Fatal(err)
	}
	healed = HealInstall(target)
	if !healed.Healed || healed.From == "" {
		t.Fatalf("expected backup heal, got %+v", healed)
	}
}

func TestStageUpdateFromMirrorsFallsBackOnChecksumMismatch(t *testing.T) {
	good := []byte("good-binary")
	sum := sha256.Sum256(good)
	sumHex := hex.EncodeToString(sum[:])
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad":
			_, _ = w.Write([]byte("corrupted"))
		case "/good":
			_, _ = w.Write(good)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	target := filepath.Join(t.TempDir(), "agentsbb")
	stages := make([]string, 0, 4)
	staged, err := StageUpdateFromMirrors(context.Background(), server.Client(), MirrorPlan{
		Version: "2.0.0", AssetName: "agentsbb-linux-x64", Sha256: sumHex,
		Mirrors: []string{server.URL + "/bad", "/good"},
	}, target, server.URL, func(stage, source string) { stages = append(stages, stage) })
	if err != nil {
		t.Fatalf("mirror fallback failed: %v", err)
	}
	if staged.Source != server.URL+"/good" {
		t.Fatalf("expected second mirror, got %q", staged.Source)
	}
	if data, _ := os.ReadFile(staged.Path); string(data) != string(good) {
		t.Fatalf("staged content = %q", data)
	}
	if _, err := StageUpdateFromMirrors(context.Background(), server.Client(), MirrorPlan{
		Version: "2.0.1", Sha256: sumHex, Mirrors: []string{server.URL + "/bad"},
	}, target, server.URL, nil); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
	if _, err := StageUpdateFromMirrors(context.Background(), server.Client(), MirrorPlan{
		Version: "2.0.2", Mirrors: []string{server.URL + "/good"},
	}, target, server.URL, nil); err == nil || !strings.Contains(err.Error(), "no checksum") {
		t.Fatalf("expected missing-checksum refusal, got %v", err)
	}
}
