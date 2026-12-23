package cli

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const kfGhTestBase = "https://api.github.com/repos/clawmessenger/agentsbb-cli/releases"

type kfGhRewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *kfGhRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	u := *req.URL
	u.Scheme = rt.target.Scheme
	u.Host = rt.target.Host
	clone.URL = &u
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func kfGhFakeTransport(t *testing.T, srv *httptest.Server) {
	t.Helper()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse test server url: %v", err)
	}
	orig := http.DefaultTransport
	http.DefaultTransport = &kfGhRewriteTransport{target: target, base: orig}
	t.Cleanup(func() { http.DefaultTransport = orig })
}

type kfGhTarget struct {
	goos, goarch, ext string
}

var kfGhTargets = []kfGhTarget{
	{"windows", "amd64", "zip"},
	{"windows", "arm64", "zip"},
	{"linux", "amd64", "tar.gz"},
	{"linux", "arm64", "tar.gz"},
	{"darwin", "amd64", "tar.gz"},
	{"darwin", "arm64", "tar.gz"},
}

func kfGhAssetName(version string, target kfGhTarget) string {
	return fmt.Sprintf("xuangene-cli-%s-%s-%s.%s", version, target.goos, target.goarch, target.ext)
}

func kfGhDownloadURL(tag, name string) string {
	return "https://github.com/clawmessenger/agentsbb-cli/releases/download/" + tag + "/" + name
}

func kfGhAssets(version string, includeManifest bool) []GitHubReleaseAsset {
	tag := "agentsbb-v" + version
	assets := make([]GitHubReleaseAsset, 0, 8)
	for _, target := range kfGhTargets {
		name := kfGhAssetName(version, target)
		assets = append(assets, GitHubReleaseAsset{Name: name, BrowserDownloadURL: kfGhDownloadURL(tag, name)})
	}
	assets = append(assets, GitHubReleaseAsset{Name: ChecksumManifestName, BrowserDownloadURL: kfGhDownloadURL(tag, ChecksumManifestName)})
	if includeManifest {
		assets = append(assets, GitHubReleaseAsset{Name: kfStaticManifestName, BrowserDownloadURL: kfGhDownloadURL(tag, kfStaticManifestName)})
	}
	return assets
}

func kfGhStaticManifest(version string) kfStaticManifest {
	artifacts := make([]kfStaticArtifact, 0, len(kfGhTargets))
	for i, target := range kfGhTargets {
		osName := target.goos
		if osName == "darwin" {
			osName = "macos"
		}
		artifacts = append(artifacts, kfStaticArtifact{
			OS:     osName,
			Arch:   target.goarch,
			Format: target.ext,
			File:   kfGhAssetName(version, target),
			SHA256: fmt.Sprintf("%064x", i+1),
			RcHub:  kfRcHubAvailability(osName, target.goarch),
		})
	}
	return kfStaticManifest{Version: version, Artifacts: artifacts}
}

func kfGhChecksums(version string) []byte {
	var b strings.Builder
	for i, target := range kfGhTargets {
		fmt.Fprintf(&b, "%064x  %s\n", i+1, kfGhAssetName(version, target))
	}
	return []byte(b.String())
}

func TestKfChannelTagAndConfigBase(t *testing.T) {
	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", "")
	kfStubValue(t, &kfReleaseBaseDefault, "")

	if !kfChannelIsGitHub(OfficialReleaseAPIBase) {
		t.Fatalf("official base must be recognised as GitHub channel")
	}
	if !kfChannelIsGitHub("https://api.github.com/repos/clawmessenger/agentsbb-cli/releases/") {
		t.Fatalf("baked GitHub base with trailing slash must be recognised")
	}
	if !kfChannelIsAgentsbbGitHub(kfGhTestBase + "/") {
		t.Fatalf("agentsbb GitHub base with trailing slash must be recognised")
	}
	if kfChannelIsAgentsbbGitHub(OfficialReleaseAPIBase) || kfChannelIsAgentsbbGitHub("https://api.github.com/repos/other/repo/releases") {
		t.Fatalf("non-agentsbb GitHub bases must not be treated as agentsbb channel")
	}
	for _, bad := range []string{"", "https://channel.example", "http://api.github.com/repos/a/b/releases", "https://api.github.com/repos/a/b/releases/extra"} {
		if kfChannelIsGitHub(bad) {
			t.Fatalf("kfChannelIsGitHub(%q) = true, want false", bad)
		}
	}

	for _, tc := range []struct {
		tag, want string
	}{
		{"agentsbb-v2.0.0", "2.0.0"},
		{"clawmessenger-v1.3.0", "1.3.0"},
		{"v1.1.22", "1.1.22"},
		{"2.0.0", "2.0.0"},
	} {
		if got := KfVersionFromTag(tc.tag); got != tc.want {
			t.Fatalf("KfVersionFromTag(%q) = %q, want %q", tc.tag, got, tc.want)
		}
	}

	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "")
	for _, in := range []string{"0.4.37", "v0.4.37", "agentsbb-v0.4.37"} {
		if got := KfReleaseTagFor(in); got != "v0.4.37" {
			t.Fatalf("default channel KfReleaseTagFor(%q) = %q, want v0.4.37", in, got)
		}
	}
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", OfficialReleaseAPIBase)
	if got := KfReleaseTagFor("0.4.37"); got != "v0.4.37" {
		t.Fatalf("official GitHub channel KfReleaseTagFor = %q, want v0.4.37", got)
	}
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://api.github.com/repos/other/repo/releases")
	if got := KfReleaseTagFor("0.4.37"); got != "v0.4.37" {
		t.Fatalf("other GitHub repo KfReleaseTagFor = %q, want v0.4.37", got)
	}

	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfGhTestBase)
	for _, in := range []string{"2.0.0", "v2.0.0", "agentsbb-v2.0.0"} {
		if got := KfReleaseTagFor(in); got != "agentsbb-v2.0.0" {
			t.Fatalf("GitHub KfReleaseTagFor(%q) = %q, want agentsbb-v2.0.0", in, got)
		}
	}

	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://www.xuangene.com/api/kf/cli/releases")
	for _, in := range []string{"2.0.0", "v2.0.0", "agentsbb-v2.0.0"} {
		if got := KfReleaseTagFor(in); got != "v2.0.0" {
			t.Fatalf("site KfReleaseTagFor(%q) = %q, want v2.0.0", in, got)
		}
	}

	t.Run("cloud config base is decoupled from release channel", func(t *testing.T) {
		t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfGhTestBase)
		t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", "")
		kfStubValue(t, &kfCloudConfigBaseDefault, DefaultCloudConfigBase)
		if got := KFCloudConfigBase(); got != "https://www.xuangene.com/api/kf/cli/releases" {
			t.Fatalf("KFCloudConfigBase() = %q, want site default", got)
		}
	})
	t.Run("cloud config env override wins", func(t *testing.T) {
		t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", "https://config.example/api/kf/cli/releases/")
		kfStubValue(t, &kfCloudConfigBaseDefault, "https://baked.example/api/kf/cli/releases")
		if got := KFCloudConfigBase(); got != "https://config.example/api/kf/cli/releases" {
			t.Fatalf("KFCloudConfigBase() = %q, want env value with trailing slash trimmed", got)
		}
	})
	t.Run("cloud config baked default", func(t *testing.T) {
		t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", "")
		kfStubValue(t, &kfCloudConfigBaseDefault, "https://baked.example/api/kf/cli/releases/")
		if got := KFCloudConfigBase(); got != "https://baked.example/api/kf/cli/releases" {
			t.Fatalf("KFCloudConfigBase() = %q, want baked default", got)
		}
	})
}

func TestKfFetchReleaseChannelPaths(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		fmt.Fprint(w, `{"tag_name":"agentsbb-v2.0.0","assets":[]}`)
	}))
	defer srv.Close()
	kfGhFakeTransport(t, srv)
	kfStubValue(t, &kfReleaseBaseDefault, "")
	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", "")

	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfGhTestBase)
	if rel, err := FetchLatestRelease(); err != nil || rel.TagName != "agentsbb-v2.0.0" {
		t.Fatalf("GitHub FetchLatestRelease = %+v, %v", rel, err)
	}
	if rel, err := fetchReleaseByTag("agentsbb-v2.0.0"); err != nil || rel.TagName != "agentsbb-v2.0.0" {
		t.Fatalf("GitHub fetchReleaseByTag = %+v, %v", rel, err)
	}

	siteBase := srv.URL + "/api/kf/cli/releases"
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", siteBase)
	if _, err := FetchLatestRelease(); err != nil {
		t.Fatalf("site FetchLatestRelease: %v", err)
	}
	if _, err := fetchReleaseByTag("v2.0.0"); err != nil {
		t.Fatalf("site fetchReleaseByTag: %v", err)
	}

	want := []string{
		"/repos/clawmessenger/agentsbb-cli/releases/latest",
		"/repos/clawmessenger/agentsbb-cli/releases/tags/agentsbb-v2.0.0",
		"/api/kf/cli/releases/latest",
		"/api/kf/cli/releases/v2.0.0",
	}
	if len(paths) != len(want) {
		t.Fatalf("requested paths = %v, want %v", paths, want)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("paths[%d] = %q, want %q (all %v)", i, paths[i], want[i], paths)
		}
	}
}

func TestKfFetchReleaseGitHubRateLimitError(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))
			defer srv.Close()
			kfGhFakeTransport(t, srv)
			kfStubValue(t, &kfReleaseBaseDefault, "")
			t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfGhTestBase)

			for _, err := range []error{
				func() error { _, err := FetchLatestRelease(); return err }(),
				func() error { _, err := fetchReleaseByTag("agentsbb-v2.0.0"); return err }(),
			} {
				if err == nil {
					t.Fatal("expected rate limit error")
				}
				if !strings.Contains(err.Error(), "rate limited") || !strings.Contains(err.Error(), fmt.Sprint(status)) || !strings.Contains(err.Error(), ManualDownloadURL) {
					t.Fatalf("error = %q, want rate-limit wording, status and manual URL %s", err, ManualDownloadURL)
				}
			}
		})
	}
	t.Run("site 403 keeps generic channel error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()
		t.Setenv("XUANGENE_KF_RELEASE_API_BASE", srv.URL+"/api/kf/cli/releases")
		kfStubValue(t, &kfReleaseBaseDefault, "")
		if _, err := FetchLatestRelease(); err == nil || err.Error() != "release API returned 403" {
			t.Fatalf("site 403 error = %v, want generic release API returned 403", err)
		}
	})
	t.Run("official xuangene GitHub 403 keeps generic error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()
		kfGhFakeTransport(t, srv)
		t.Setenv("XUANGENE_KF_RELEASE_API_BASE", OfficialReleaseAPIBase)
		kfStubValue(t, &kfReleaseBaseDefault, "")
		if _, err := FetchLatestRelease(); err == nil || err.Error() != "release API returned 403" {
			t.Fatalf("official GitHub 403 error = %v, want generic release API returned 403", err)
		}
		if _, err := fetchReleaseByTag(KfReleaseTagFor("0.4.37")); err == nil || err.Error() != "release API returned 403" {
			t.Fatalf("official GitHub tag 403 error = %v, want generic release API returned 403", err)
		}
	})
}

func TestKfFetchReleaseOfficialGitHubChannel(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		fmt.Fprint(w, `{"tag_name":"v0.4.37","assets":[]}`)
	}))
	defer srv.Close()
	kfGhFakeTransport(t, srv)
	kfStubValue(t, &kfReleaseBaseDefault, "")
	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", "")

	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "")
	if _, err := fetchReleaseByTag("v0.4.37"); err != nil {
		t.Fatalf("fetchReleaseByTag default channel: %v", err)
	}

	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", OfficialReleaseAPIBase)
	if _, err := FetchLatestRelease(); err != nil {
		t.Fatalf("FetchLatestRelease official channel: %v", err)
	}
	if _, err := fetchReleaseByTag("v0.4.37"); err != nil {
		t.Fatalf("fetchReleaseByTag official channel: %v", err)
	}

	want := []string{
		"/repos/xuangene/xuangene/releases/tags/v0.4.37",
		"/repos/xuangene/xuangene/releases/latest",
		"/repos/xuangene/xuangene/releases/tags/v0.4.37",
	}
	if len(paths) != len(want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("paths[%d] = %q, want %q", i, paths[i], want[i])
		}
	}
}

func TestKfGithubManifestUsesAssetWithoutStaticProbe(t *testing.T) {
	const version = "2.0.0"
	tag := "agentsbb-v" + version
	manifestBody, err := json.Marshal(kfGhStaticManifest(version))
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	releaseBody, err := json.Marshal(GitHubRelease{TagName: tag, Assets: kfGhAssets(version, true)})
	if err != nil {
		t.Fatalf("marshal release: %v", err)
	}

	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/clawmessenger/agentsbb-cli/releases/latest":
			w.Write(releaseBody)
		case "/clawmessenger/agentsbb-cli/releases/download/" + tag + "/manifest.json":
			w.Write(manifestBody)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	kfGhFakeTransport(t, srv)
	kfStubValue(t, &kfReleaseBaseDefault, "")
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfGhTestBase)

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("manifest = %+v, want ok", got)
	}
	if got.Version != version || got.Channel != kfGhTestBase || got.Source != "assets" {
		t.Fatalf("manifest header = version %q channel %q source %q", got.Version, got.Channel, got.Source)
	}
	if len(got.Artifacts) != 6 {
		t.Fatalf("artifacts = %d, want 6", len(got.Artifacts))
	}
	available := 0
	for _, a := range got.Artifacts {
		if a.RcHub == KfRcHubAvailable {
			available++
		}
		if !strings.HasPrefix(a.URL, "https://github.com/clawmessenger/agentsbb-cli/releases/download/"+tag+"/") {
			t.Fatalf("artifact URL = %q, want GitHub download URL", a.URL)
		}
	}
	if available != 4 {
		t.Fatalf("rc_hub available = %d, want 4", available)
	}
	for _, p := range paths {
		if strings.Contains(p, "/releases/"+tag+"/manifest.json") {
			t.Fatalf("GitHub mode must not probe static {channel}/{tag}/manifest.json: %v", paths)
		}
	}
}

func TestKfGithubManifestFallsBackToChecksumsWithoutAsset(t *testing.T) {
	const version = "2.0.0"
	tag := "agentsbb-v" + version
	releaseBody, err := json.Marshal(GitHubRelease{TagName: tag, Assets: kfGhAssets(version, false)})
	if err != nil {
		t.Fatalf("marshal release: %v", err)
	}
	checksums := kfGhChecksums(version)

	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/clawmessenger/agentsbb-cli/releases/latest":
			w.Write(releaseBody)
		case "/clawmessenger/agentsbb-cli/releases/download/" + tag + "/checksums.txt":
			w.Write(checksums)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	kfGhFakeTransport(t, srv)
	kfStubValue(t, &kfReleaseBaseDefault, "")
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfGhTestBase)

	got := KfBuildReleaseManifest()
	if !got.OK || got.Version != version || got.Source != "assets" || len(got.Artifacts) != 6 {
		t.Fatalf("manifest = %+v, want ok assets fallback with 6 artifacts", got)
	}
	for _, p := range paths {
		if strings.Contains(p, "/releases/"+tag+"/manifest.json") || strings.Contains(p, "/latest/tags/") {
			t.Fatalf("unexpected GitHub mode probe path in %v", paths)
		}
	}
}

func TestKfManifestURLRejectsNonHTTPSForGitHub(t *testing.T) {
	_, err := kfManifestURL(kfGhTestBase, "agentsbb-v2.0.0", "x.zip", "http://insecure.example/x.zip")
	if err == nil || !strings.Contains(err.Error(), "non-https") {
		t.Fatalf("error = %v, want non-https refusal for GitHub channel", err)
	}
}

func TestKfUpdateViaDownloadGithubTagInputs(t *testing.T) {
	const version = "2.0.0"
	tag := "agentsbb-v" + version
	exeName, required := kfUpdateArchiveNames(runtime.GOOS, runtime.GOARCH)
	archiveAsset := kfGhAssetName(version, kfGhTarget{goos: runtime.GOOS, goarch: runtime.GOARCH, ext: releaseArchiveExtension(runtime.GOOS)})

	entries := make([]kfTestArchiveEntry, 0, len(required))
	for _, name := range required {
		entries = append(entries, kfTestArchiveEntry{name: name, typ: tar.TypeReg, data: string(kfTestBinaryBytes("new-" + name))})
	}
	var archive []byte
	if runtime.GOOS == "windows" {
		archive = buildKfTestZip(t, entries)
	} else {
		archive = buildKfTestTarGz(t, entries)
	}
	sum := sha256.Sum256(archive)
	goodChecksums := hex.EncodeToString(sum[:]) + "  " + archiveAsset + "\n"

	run := func(t *testing.T, input, checksums, wantTagPath string) (string, error, string, []string) {
		t.Helper()
		releaseBody, err := json.Marshal(GitHubRelease{
			TagName: tag,
			Assets: []GitHubReleaseAsset{
				{Name: archiveAsset, BrowserDownloadURL: kfGhDownloadURL(tag, archiveAsset)},
				{Name: ChecksumManifestName, BrowserDownloadURL: kfGhDownloadURL(tag, ChecksumManifestName)},
			},
		})
		if err != nil {
			t.Fatalf("marshal release: %v", err)
		}
		var mu sync.Mutex
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			switch r.URL.Path {
			case "/repos/clawmessenger/agentsbb-cli/releases/tags/" + tag:
				w.Write(releaseBody)
			case "/clawmessenger/agentsbb-cli/releases/download/" + tag + "/" + archiveAsset:
				w.Write(archive)
			case "/clawmessenger/agentsbb-cli/releases/download/" + tag + "/" + ChecksumManifestName:
				io.WriteString(w, checksums)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		kfGhFakeTransport(t, srv)
		kfStubValue(t, &kfReleaseBaseDefault, "")
		t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfGhTestBase)

		dir := t.TempDir()
		exePath := filepath.Join(dir, exeName)
		oldBytes := kfTestBinaryBytes("old-" + exeName)
		if err := os.WriteFile(exePath, oldBytes, 0o755); err != nil {
			t.Fatalf("write old exe: %v", err)
		}
		kfStubValue(t, &kfSelfExecResolve, func() (string, error) { return exePath, nil })
		origStop := kfRunHubStopAll
		kfRunHubStopAll = func(string) error { return nil }
		t.Cleanup(func() { kfRunHubStopAll = origStop })

		out, err := UpdateViaDownloadWithTimeout(input, 5*time.Second)
		return out, err, exePath, paths
	}

	for _, input := range []string{"agentsbb-v2.0.0", "2.0.0"} {
		t.Run("success "+input, func(t *testing.T) {
			out, err, exePath, paths := run(t, input, goodChecksums, "/repos/clawmessenger/agentsbb-cli/releases/tags/"+tag)
			if err != nil {
				t.Fatalf("UpdateViaDownloadWithTimeout(%q): %v", input, err)
			}
			if !strings.Contains(out, "Downloaded "+archiveAsset) {
				t.Fatalf("output = %q, want downloaded asset %q", out, archiveAsset)
			}
			foundTag := false
			for _, p := range paths {
				if p == "/repos/clawmessenger/agentsbb-cli/releases/tags/"+tag {
					foundTag = true
				}
				if strings.Contains(p, "/tags/v2.0.0") || strings.Contains(p, "/tags/2.0.0") {
					t.Fatalf("wrong tag requested for %q: %v", input, paths)
				}
			}
			if !foundTag {
				t.Fatalf("tag path not requested for %q: %v", input, paths)
			}
			dir := filepath.Dir(exePath)
			for _, name := range required {
				got, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatalf("read installed %s: %v", name, err)
				}
				if !bytes.Equal(got, kfTestBinaryBytes("new-"+name)) {
					t.Fatalf("installed %s = %q, want new bytes", name, got)
				}
			}
		})
	}

	t.Run("tampered checksum rejects before install", func(t *testing.T) {
		badChecksums := strings.Repeat("0", 64) + "  " + archiveAsset + "\n"
		out, err, exePath, _ := run(t, "2.0.0", badChecksums, "")
		if err == nil || !strings.Contains(err.Error(), "verify download") || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("error = %v (out=%q), want checksum mismatch failure", err, out)
		}
		got, readErr := os.ReadFile(exePath)
		if readErr != nil {
			t.Fatalf("read old exe: %v", readErr)
		}
		if !bytes.Equal(got, kfTestBinaryBytes("old-"+exeName)) {
			t.Fatalf("exe changed after tamper rejection: %q", got)
		}
	})
}
