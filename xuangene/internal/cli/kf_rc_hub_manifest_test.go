package cli

import (
	"strings"
	"testing"
)

func TestKfReleaseManifestRcHubValues(t *testing.T) {
	if got := kfRcHubAvailability("windows", "amd64"); got != KfRcHubAvailable {
		t.Fatalf("windows/amd64 = %q", got)
	}
	for _, tc := range []struct{ osName, arch, want string }{
		{"windows", "arm64", KfRcHubUnavailable},
		{"macos", "amd64", KfRcHubUnavailable},
		{"linux", "amd64", KfRcHubAvailable},
		{"linux", "arm64", KfRcHubAvailable},
		{"macos", "arm64", KfRcHubAvailable},
	} {
		if got := kfRcHubAvailability(tc.osName, tc.arch); got != tc.want {
			t.Errorf("%s/%s = %q, want %q", tc.osName, tc.arch, got, tc.want)
		}
	}

	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	win := "xuangene-cli-0.4.37.1-windows-amd64.zip"
	arm := "xuangene-cli-0.4.37.1-windows-arm64.zip"
	release := kfManifestFixture(t, "0.4.37.1", win, arm)
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(
			kfStaticArtifact{OS: "windows", Arch: "amd64", Format: "zip", File: win, SHA256: strings.Repeat("a", 64), RcHub: "available"},
			kfStaticArtifact{OS: "windows", Arch: "arm64", Format: "zip", File: arm, SHA256: strings.Repeat("b", 64)},
		),
	})
	got := KfBuildReleaseManifest()
	if !got.OK || len(got.Artifacts) != 2 {
		t.Fatalf("manifest = %+v, want ok with 2 artifacts", got)
	}
	byArch := map[string]string{}
	for _, a := range got.Artifacts {
		byArch[a.Arch] = a.RcHub
	}
	if byArch["amd64"] != "available" || byArch["arm64"] != "unavailable" {
		t.Fatalf("rc_hub by arch = %v, want amd64=available arm64=unavailable", byArch)
	}

	// Unrecognized static value falls back to unavailable (conservative).
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(
			kfStaticArtifact{OS: "windows", Arch: "amd64", Format: "zip", File: win, SHA256: strings.Repeat("a", 64), RcHub: "included"},
		),
	})
	got = KfBuildReleaseManifest()
	if !got.OK || len(got.Artifacts) != 1 || got.Artifacts[0].RcHub != "unavailable" {
		t.Fatalf("manifest with unknown rc_hub = %+v, want unavailable", got)
	}
}
