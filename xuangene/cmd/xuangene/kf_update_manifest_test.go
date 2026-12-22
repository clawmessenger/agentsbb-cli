package main

import (
	"encoding/json"
	"testing"

	"github.com/xuangene/xuangene/server/internal/cli"
)

func kfStubManifestDoc(t *testing.T, doc cli.KfReleaseManifest) {
	t.Helper()
	kfStub(t, &kfReleaseManifest, func() cli.KfReleaseManifest { return doc })
}

func TestUpdateManifestPrintsOneJSONDocument(t *testing.T) {
	kfStubManifestDoc(t, cli.KfReleaseManifest{
		OK:      true,
		Version: "0.4.37.1",
		Channel: "https://channel.example",
		Artifacts: []cli.KfReleaseArtifact{
			{OS: "linux", Arch: "amd64", Format: "tar.gz", URL: "https://channel.example/x.tar.gz", SHA256: "abc"},
		},
	})

	out, err := captureStdout(t, func() error { return kfRunUpdateManifest("json") })
	if err != nil {
		t.Fatalf("kfRunUpdateManifest = %v, want nil", err)
	}
	var doc map[string]any
	if jsonErr := json.Unmarshal([]byte(out), &doc); jsonErr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jsonErr, out)
	}
	if doc["ok"] != true || doc["version"] != "0.4.37.1" {
		t.Fatalf("doc = %v, want ok:true version:0.4.37.1", doc)
	}
	artifacts, _ := doc["artifacts"].([]any)
	if len(artifacts) != 1 {
		t.Fatalf("artifacts = %v, want one", doc["artifacts"])
	}
	first, _ := artifacts[0].(map[string]any)
	for _, key := range []string{"os", "arch", "format", "url", "sha256"} {
		if v, _ := first[key].(string); v == "" {
			t.Fatalf("artifact.%s is missing: %v", key, first)
		}
	}
}

func TestUpdateManifestFailsWithNonZeroExit(t *testing.T) {
	kfStubManifestDoc(t, cli.KfReleaseManifest{
		OK:      false,
		Code:    "checksums-incomplete",
		Message: "checksum for \"x\" not found in manifest",
	})

	out, err := captureStdout(t, func() error { return kfRunUpdateManifest("json") })
	if err == nil {
		t.Fatal("kfRunUpdateManifest = nil, want a non-zero exit")
	}
	var doc map[string]any
	if jsonErr := json.Unmarshal([]byte(out), &doc); jsonErr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jsonErr, out)
	}
	if doc["ok"] != false || doc["code"] != "checksums-incomplete" {
		t.Fatalf("doc = %v, want ok:false code:checksums-incomplete", doc)
	}
	if _, exists := doc["artifacts"]; exists {
		t.Fatalf("doc = %v, a failed manifest must not carry a partial artifact list", doc)
	}
}
