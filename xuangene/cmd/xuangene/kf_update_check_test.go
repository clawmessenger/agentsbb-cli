package main

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// kfRunCheckJSON 跑一次 `update --check --output json`，返回解析后的文档和
// runUpdate 的错误。下载器永远不许被调用——这是只读的全部意义。
func kfRunCheckJSON(t *testing.T, ver string, release *cli.GitHubRelease, fetchErr error) (map[string]any, error) {
	t.Helper()
	kfStub(t, &version, ver)
	kfStub(t, &fetchLatestRelease, func() (*cli.GitHubRelease, error) { return release, fetchErr })
	kfStub(t, &updateViaDownload, func(string, time.Duration) (string, error) {
		t.Fatal("--check must never call the downloader")
		return "", nil
	})

	out, err := captureStdout(t, func() error { return kfRunUpdateCheck("json") })
	if out == "" {
		return nil, err
	}
	var doc map[string]any
	if jsonErr := json.Unmarshal([]byte(out), &doc); jsonErr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jsonErr, out)
	}
	return doc, err
}

func TestUpdateCheckNewerRelease(t *testing.T) {
	doc, err := kfRunCheckJSON(t, "1.1.7", &cli.GitHubRelease{TagName: "v1.2.0"}, nil)
	if err != nil {
		t.Fatalf("runUpdate --check = %v, want nil", err)
	}
	want := map[string]any{
		"ok":               true,
		"build":            "release",
		"current":          "1.1.7",
		"latest":           "1.2.0",
		"update_available": true,
		"reason":           "newer-available",
	}
	for k, v := range want {
		if doc[k] != v {
			t.Fatalf("%s = %v, want %v (doc %v)", k, doc[k], v, doc)
		}
	}
}

func TestUpdateCheckUpToDate(t *testing.T) {
	doc, err := kfRunCheckJSON(t, "1.1.7", &cli.GitHubRelease{TagName: "v1.1.7"}, nil)
	if err != nil {
		t.Fatalf("runUpdate --check = %v, want nil", err)
	}
	if doc["update_available"] != false {
		t.Fatalf("update_available = %v, want false", doc["update_available"])
	}
	if doc["reason"] != "up-to-date" {
		t.Fatalf("reason = %v, want up-to-date", doc["reason"])
	}
}

func TestUpdateCheckFetchFailure(t *testing.T) {
	doc, err := kfRunCheckJSON(t, "1.1.7", nil, errors.New("release API returned 503"))
	if err == nil {
		t.Fatal("runUpdate --check = nil, want a non-zero exit")
	}
	if doc["ok"] != false {
		t.Fatalf("ok = %v, want false", doc["ok"])
	}
	if doc["code"] != "release-check-failed" {
		t.Fatalf("code = %v, want release-check-failed", doc["code"])
	}
	if doc["reason"] != "check-failed" {
		t.Fatalf("reason = %v, want check-failed", doc["reason"])
	}
	if msg, _ := doc["message"].(string); msg == "" {
		t.Fatal("message must be present on a failed check")
	}
}

func TestUpdateCheckDevBuildSkipsNetwork(t *testing.T) {
	for _, ver := range []string{"dev", "1.2.0-rc1"} {
		t.Run(ver, func(t *testing.T) {
			kfStub(t, &version, ver)
			called := false
			kfStub(t, &fetchLatestRelease, func() (*cli.GitHubRelease, error) {
				called = true
				return nil, nil
			})
			kfStub(t, &updateViaDownload, func(string, time.Duration) (string, error) {
				t.Fatal("--check must never call the downloader")
				return "", nil
			})

			out, err := captureStdout(t, func() error { return kfRunUpdateCheck("json") })
			if err != nil {
				t.Fatalf("runUpdate --check = %v, want nil", err)
			}
			if called {
				t.Fatal("a dev build must not touch the network")
			}
			var doc map[string]any
			if jsonErr := json.Unmarshal([]byte(out), &doc); jsonErr != nil {
				t.Fatalf("stdout is not valid JSON: %v\n%s", jsonErr, out)
			}
			if doc["ok"] != true || doc["build"] != "dev" || doc["reason"] != "dev-build" {
				t.Fatalf("doc = %v, want ok:true build:dev reason:dev-build", doc)
			}
			if doc["update_available"] != false {
				t.Fatalf("update_available = %v, want false", doc["update_available"])
			}
			if latest, exists := doc["latest"]; !exists || latest != nil {
				t.Fatalf("latest = %v (exists %v), want JSON null", latest, exists)
			}
		})
	}
}

// 两种段数是故意并存的：缺段补 0 之后必须判等/判落后，不能因字符串不等
// 提示可更新（点下去就是降级）。
func TestUpdateCheckComparesNumerically(t *testing.T) {
	cases := []struct {
		name          string
		current       string
		latest        string
		wantAvailable bool
		wantReason    string
	}{
		{"three vs four equal", "0.4.37", "0.4.37.0", false, "up-to-date"},
		{"four is newer", "0.4.37", "0.4.37.1", true, "newer-available"},
		{"local four is ahead", "0.4.37.1", "0.4.37", false, "up-to-date"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := kfRunCheckJSON(t, tc.current, &cli.GitHubRelease{TagName: "v" + tc.latest}, nil)
			if err != nil {
				t.Fatalf("runUpdate --check = %v, want nil", err)
			}
			if doc["update_available"] != tc.wantAvailable {
				t.Fatalf("update_available = %v, want %v (doc %v)", doc["update_available"], tc.wantAvailable, doc)
			}
			if doc["reason"] != tc.wantReason {
				t.Fatalf("reason = %v, want %v", doc["reason"], tc.wantReason)
			}
		})
	}
}

func TestKfCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.4.37", "0.4.37.0", 0},
		{"0.4.37.1", "0.4.37", 1},
		{"0.4.37", "0.4.37.1", -1},
		{"1.10.0", "1.9.9", 1},
	}
	for _, tc := range cases {
		if got := kfCompareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("kfCompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
