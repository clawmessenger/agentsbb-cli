package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xuangene/xuangene/server/internal/cli"
)

const kfCmdGhBase = "https://api.github.com/repos/clawmessenger/agentsbb-cli/releases"

type kfCmdRewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *kfCmdRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	u := *req.URL
	u.Scheme = rt.target.Scheme
	u.Host = rt.target.Host
	clone.URL = &u
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func kfCmdFakeTransport(t *testing.T, srv *httptest.Server) {
	t.Helper()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse test server url: %v", err)
	}
	orig := http.DefaultTransport
	http.DefaultTransport = &kfCmdRewriteTransport{target: target, base: orig}
	t.Cleanup(func() { http.DefaultTransport = orig })
}

func TestKfUpdateCheckAgainstFakeGithubAPI(t *testing.T) {
	releaseBody := `{"tag_name":"agentsbb-v2.0.0","html_url":"https://github.com/clawmessenger/agentsbb-cli/releases/tag/agentsbb-v2.0.0","assets":[]}`
	var hits atomic.Int32
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.URL.Path != "/repos/clawmessenger/agentsbb-cli/releases/latest" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, releaseBody)
	}))
	defer srv.Close()
	kfCmdFakeTransport(t, srv)
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfCmdGhBase)
	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", "")

	cases := []struct {
		name            string
		current         string
		wantOK          bool
		wantBuild       string
		wantCurrent     string
		wantLatest      any
		wantAvailable   bool
		wantReason      string
		wantRequestHits int32
	}{
		{"older current sees update", "1.1.22", true, "release", "1.1.22", "2.0.0", true, "newer-available", 1},
		{"same version is up to date", "2.0.0", true, "release", "2.0.0", "2.0.0", false, "up-to-date", 1},
		{"dev build skips network", "dev", true, "dev", "dev", nil, false, "dev-build", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits.Store(0)
			kfStub(t, &version, tc.current)
			kfStub(t, &fetchLatestRelease, cli.FetchLatestRelease)
			kfStub(t, &updateViaDownload, func(string, time.Duration) (string, error) {
				t.Fatal("--check must never call the downloader")
				return "", nil
			})
			out, err := captureStdout(t, func() error { return kfRunUpdateCheck("json") })
			if err != nil {
				t.Fatalf("kfRunUpdateCheck: %v", err)
			}
			var doc map[string]any
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("invalid JSON output: %v\n%s", err, out)
			}
			if doc["ok"] != tc.wantOK || doc["build"] != tc.wantBuild || doc["current"] != tc.wantCurrent || doc["latest"] != tc.wantLatest || doc["update_available"] != tc.wantAvailable || doc["reason"] != tc.wantReason || doc["channel"] != kfCmdGhBase {
				t.Fatalf("doc = %v, want build=%s current=%s latest=%v available=%v reason=%s channel=%s", doc, tc.wantBuild, tc.wantCurrent, tc.wantLatest, tc.wantAvailable, tc.wantReason, kfCmdGhBase)
			}
			if got := hits.Load(); got != tc.wantRequestHits {
				t.Fatalf("HTTP request count = %d, want %d (paths=%v)", got, tc.wantRequestHits, paths)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range paths {
		if p != "/repos/clawmessenger/agentsbb-cli/releases/latest" {
			t.Fatalf("unexpected path requested: %s", p)
		}
	}
}

func TestKfUpdateManifestAgainstFakeGithubAPI(t *testing.T) {
	const version = "2.0.0"
	const tag = "agentsbb-v" + version
	targets := []struct{ os, arch, ext string }{
		{"windows", "amd64", "zip"}, {"windows", "arm64", "zip"},
		{"linux", "amd64", "tar.gz"}, {"linux", "arm64", "tar.gz"},
		{"darwin", "amd64", "tar.gz"}, {"darwin", "arm64", "tar.gz"},
	}
	downloadBase := "https://github.com/clawmessenger/agentsbb-cli/releases/download/" + tag + "/"
	assets := make([]map[string]string, 0, 8)
	artifacts := make([]map[string]string, 0, 6)
	for i, target := range targets {
		name := fmt.Sprintf("xuangene-cli-%s-%s-%s.%s", version, target.os, target.arch, target.ext)
		assets = append(assets, map[string]string{"name": name, "browser_download_url": downloadBase + name})
		osName := target.os
		if osName == "darwin" {
			osName = "macos"
		}
		rcHub := "unavailable"
		switch osName {
		case "windows":
			if target.arch == "amd64" {
				rcHub = "available"
			}
		case "linux":
			rcHub = "available"
		case "macos":
			if target.arch == "arm64" {
				rcHub = "available"
			}
		}
		artifacts = append(artifacts, map[string]string{
			"os": osName, "arch": target.arch, "format": target.ext, "file": name,
			"sha256": fmt.Sprintf("%064x", i+1), "rc_hub": rcHub,
		})
	}
	assets = append(assets,
		map[string]string{"name": "checksums.txt", "browser_download_url": downloadBase + "checksums.txt"},
		map[string]string{"name": "manifest.json", "browser_download_url": downloadBase + "manifest.json"},
	)
	releaseBody, err := json.Marshal(map[string]any{"tag_name": tag, "assets": assets})
	if err != nil {
		t.Fatalf("marshal release: %v", err)
	}
	manifestBody, err := json.Marshal(map[string]any{"version": version, "artifacts": artifacts})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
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
	kfCmdFakeTransport(t, srv)
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", kfCmdGhBase)
	t.Setenv("XUANGENE_KF_CLOUD_CONFIG_BASE", "")
	kfStub(t, &kfReleaseManifest, cli.KfBuildReleaseManifest)

	out, err := captureStdout(t, func() error { return kfRunUpdateManifest("json") })
	if err != nil {
		t.Fatalf("kfRunUpdateManifest: %v", err)
	}
	var doc cli.KfReleaseManifest
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out)
	}
	if !doc.OK || doc.Version != version || doc.Channel != kfCmdGhBase || doc.Source != "assets" || len(doc.Artifacts) != 6 {
		t.Fatalf("manifest doc = %+v, want ok=true version=%s channel=%s source=assets artifacts=6", doc, version, kfCmdGhBase)
	}
	available := 0
	for _, a := range doc.Artifacts {
		if a.RcHub == cli.KfRcHubAvailable {
			available++
		}
		if !strings.HasPrefix(a.URL, downloadBase) {
			t.Fatalf("artifact URL = %q, want GitHub download URL", a.URL)
		}
	}
	if available != 4 {
		t.Fatalf("rc_hub available = %d, want 4", available)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, p := range paths {
		if strings.Contains(p, "/releases/"+tag+"/manifest.json") {
			t.Fatalf("GitHub mode must skip static manifest probe, got paths %v", paths)
		}
	}
}
