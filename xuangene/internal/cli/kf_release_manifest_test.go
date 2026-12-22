package cli

// 全局不变量：artifacts[].url 绝不直接来自明文的 asset URL——要么是 https 的
// asset URL，要么由配置的 base 拼出（联调时是回环/私网 http）。新增取 URL 的
// 分支必须走 kfManifestURL，不能自己拼。
import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func kfStubValue[T any](t *testing.T, target *T, value T) {
	t.Helper()
	old := *target
	*target = value
	t.Cleanup(func() { *target = old })
}

// kfManifestFixture 造一个渠道上的 release：checksums.txt 恒在，另有给定产物。
func kfManifestFixture(t *testing.T, version string, names ...string) *GitHubRelease {
	t.Helper()
	assets := []GitHubReleaseAsset{{
		Name:               ChecksumManifestName,
		BrowserDownloadURL: "https://channel.example/v" + version + "/" + ChecksumManifestName,
	}}
	for _, name := range names {
		assets = append(assets, GitHubReleaseAsset{
			Name:               name,
			BrowserDownloadURL: "https://channel.example/v" + version + "/" + name,
		})
	}
	return &GitHubRelease{TagName: "v" + version, Assets: assets}
}

func kfChecksums(names ...string) []byte {
	var b strings.Builder
	for i, name := range names {
		fmt.Fprintf(&b, "%064x  %s\n", i+1, name)
	}
	return []byte(b.String())
}

// kfNotFound 模拟渠道的 404：这是「明确不存在」，允许回落。
func kfNotFound(url string) error {
	return &kfHTTPStatusError{StatusCode: http.StatusNotFound, URL: url}
}

func kfStubManifest(t *testing.T, release *GitHubRelease, releaseErr error, checksums []byte) {
	t.Helper()
	kfStubValue(t, &kfManifestRelease, func() (*GitHubRelease, error) { return release, releaseErr })
	kfStubValue(t, &kfManifestFetchURL, func(url string, _ time.Duration) ([]byte, error) {
		// 没有静态清单的旧 release：静态路径 404，走 checksums。
		if strings.HasSuffix(url, "/"+kfStaticManifestName) {
			return nil, kfNotFound(url)
		}
		if checksums == nil {
			return nil, fmt.Errorf("dial tcp 127.0.0.1: connection refused")
		}
		return checksums, nil
	})
}

// kfStubManifestBodies 按 URL 返回内容：未列出的 URL 一律 404，用来区分
// manifest.json 和 checksums.txt 两条路径。
func kfStubManifestBodies(t *testing.T, release *GitHubRelease, bodies map[string][]byte) {
	t.Helper()
	kfStubValue(t, &kfManifestRelease, func() (*GitHubRelease, error) { return release, nil })
	kfStubValue(t, &kfManifestFetchURL, func(url string, _ time.Duration) ([]byte, error) {
		if body, ok := bodies[url]; ok {
			return body, nil
		}
		return nil, kfNotFound(url)
	})
}

func kfStaticJSON(artifacts ...kfStaticArtifact) []byte {
	body, _ := json.Marshal(kfStaticManifest{Version: "0.4.37.1", Artifacts: artifacts})
	return body
}

func kfStaticManifestURL() string {
	return "https://channel.example/v0.4.37.1/manifest.json"
}

func TestKfReleaseManifestListsEveryPlatformItHas(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	names := []string{
		"xuangene-cli-0.4.37.1-windows-amd64.zip",
		"xuangene-cli-0.4.37.1-darwin-arm64.tar.gz",
		"xuangene-cli-0.4.37.1-linux-amd64.tar.gz",
	}
	kfStubManifest(t, kfManifestFixture(t, "0.4.37.1", names...), nil, kfChecksums(names...))

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	if got.Version != "0.4.37.1" {
		t.Fatalf("version = %q, want 0.4.37.1", got.Version)
	}
	if got.Channel != "https://channel.example" {
		t.Fatalf("channel = %q, want the configured base", got.Channel)
	}
	if len(got.Artifacts) != 3 {
		t.Fatalf("artifacts = %d, want 3 (got %v)", len(got.Artifacts), got.Artifacts)
	}
	want := []KfReleaseArtifact{
		{OS: "windows", Arch: "amd64", Format: "zip", RcHub: "available"},
		{OS: "macos", Arch: "arm64", Format: "tar.gz", RcHub: "available"},
		{OS: "linux", Arch: "amd64", Format: "tar.gz", RcHub: "available"},
	}
	for i, w := range want {
		a := got.Artifacts[i]
		if a.OS != w.OS || a.Arch != w.Arch || a.Format != w.Format || a.RcHub != w.RcHub {
			t.Errorf("artifact[%d] = %s/%s (%s, %s), want %s/%s (%s, %s)", i, a.OS, a.Arch, a.Format, a.RcHub, w.OS, w.Arch, w.Format, w.RcHub)
		}
		if a.SHA256 == "" {
			t.Errorf("artifact[%d] has an empty sha256", i)
		}
		if a.URL == "" {
			t.Errorf("artifact[%d] has an empty url", i)
		}
	}
}

func TestKfReleaseManifestFailsOnIncompleteChecksums(t *testing.T) {
	names := []string{
		"xuangene-cli-0.4.37.1-windows-amd64.zip",
		"xuangene-cli-0.4.37.1-linux-amd64.tar.gz",
	}
	// checksums.txt 只有第一条：第二条不可校验，整个答案不能是 ok。
	kfStubManifest(t, kfManifestFixture(t, "0.4.37.1", names...), nil, kfChecksums(names[0]))

	got := KfBuildReleaseManifest()
	if got.OK {
		t.Fatal("ok = true, want false when an artifact has no checksum entry")
	}
	if got.Code != "checksums-incomplete" {
		t.Fatalf("code = %q, want checksums-incomplete", got.Code)
	}
	if len(got.Artifacts) != 0 {
		t.Fatalf("artifacts = %v, want none on failure", got.Artifacts)
	}
}

func TestKfReleaseManifestFailsWithoutChecksumManifest(t *testing.T) {
	release := kfManifestFixture(t, "0.4.37.1", "xuangene-cli-0.4.37.1-linux-amd64.tar.gz")
	release.Assets = release.Assets[1:] // 只剩产物，没有 checksums.txt
	kfStubManifest(t, release, nil, nil)

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "checksums-incomplete" {
		t.Fatalf("manifest = %+v, want checksums-incomplete", got)
	}
}

func TestKfReleaseManifestFailsWhenChecksumsUnreadable(t *testing.T) {
	names := []string{"xuangene-cli-0.4.37.1-linux-amd64.tar.gz"}
	kfStubManifest(t, kfManifestFixture(t, "0.4.37.1", names...), nil, nil)

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "checksums-incomplete" {
		t.Fatalf("manifest = %+v, want checksums-incomplete", got)
	}
}

func TestKfReleaseManifestFailsWhenChannelUnreachable(t *testing.T) {
	kfStubManifest(t, nil, fmt.Errorf("release API returned 503"), kfChecksums())

	got := KfBuildReleaseManifest()
	if got.OK {
		t.Fatal("ok = true, want false when the channel fails")
	}
	if got.Code != "release-check-failed" {
		t.Fatalf("code = %q, want release-check-failed", got.Code)
	}
	// 没走到任何来源：source 必须是「键不存在」。写成 assets 会把「渠道挂了」
	// 记成「资产说了算」，排障时指向错误的方向。
	body, _ := json.Marshal(got)
	if strings.Contains(string(body), `"source"`) {
		t.Fatalf("json = %s, source must be absent when no source answered", body)
	}
}

func TestKfReleaseManifestFailsWhenNoKnownPlatform(t *testing.T) {
	names := []string{"xuangene-plan9-mips.bin"}
	kfStubManifest(t, kfManifestFixture(t, "0.4.37.1", names...), nil, kfChecksums(names...))

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "release-check-failed" {
		t.Fatalf("manifest = %+v, want release-check-failed with no supported platform", got)
	}
}

// 产物必须真实出现在 release 的 assets 里：按命名规则拼出来就返回，面板会
// 拿到一个 404 的 URL 才失败。
func TestKfReleaseManifestNeverInventsAssets(t *testing.T) {
	names := []string{
		"xuangene-cli-0.4.37.1-windows-amd64.zip",
		"xuangene-cli-0.4.37.1-linux-amd64.tar.gz",
	}
	release := kfManifestFixture(t, "0.4.37.1", names[0]) // 只有 windows 上传了
	kfStubManifest(t, release, nil, kfChecksums(names...))

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].OS != "windows" {
		t.Fatalf("artifacts = %v, want only the uploaded windows asset", got.Artifacts)
	}
}

// 老命名（xuangene_{os}_{arch}.ext）也必须能被找到——命名规则只有
// releaseAssetCandidates 一份，manifest 只是复用。
func TestKfReleaseManifestMatchesLegacyAssetNames(t *testing.T) {
	names := []string{"xuangene_windows_amd64.zip"}
	kfStubManifest(t, kfManifestFixture(t, "0.4.37.1", names...), nil, kfChecksums(names...))

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].OS != "windows" {
		t.Fatalf("artifacts = %v, want the legacy windows asset", got.Artifacts)
	}
}

// 有静态 manifest.json 就照它回答，而且不碰 checksums.txt —— 下面根本没给
// checksums 内容，一旦回落就会 checksums-incomplete。
func TestKfReleaseManifestPrefersStaticManifest(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(kfStaticArtifact{
			OS: "linux", Arch: "amd64", Format: "tar.gz", File: name, SHA256: strings.Repeat("a", 64),
		}),
	})

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 {
		t.Fatalf("artifacts = %v, want one", got.Artifacts)
	}
	a := got.Artifacts[0]
	if a.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("sha256 = %q, want the manifest's value", a.SHA256)
	}
	if a.URL != "https://channel.example/v0.4.37.1/"+name {
		t.Fatalf("url = %q, want the asset's absolute url", a.URL)
	}
	if got.Source != "manifest" {
		t.Fatalf("source = %q, want %q for the static manifest", got.Source, "manifest")
	}
}

// 部分 file 对不上 assets 比全部对不上更隐蔽：如果只输出对得上的那几条，用户
// 会以为「本平台暂不提供」，而不是渠道数据坏了。所以一条不对就整份拒绝。
func TestKfReleaseManifestRejectsPartialArtifactMismatch(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	listed := "xuangene-cli-0.4.37.1-windows-amd64.zip"
	missing := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	// 渠道上只有 windows；清单里还有一条 linux。checksums 也备好，若回落会
	// 返回 ok:true —— 断言 ok:false 就能证明没有回落。
	release := kfManifestFixture(t, "0.4.37.1", listed)
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(
			kfStaticArtifact{OS: "windows", Arch: "amd64", Format: "zip", File: listed, SHA256: strings.Repeat("a", 64)},
			kfStaticArtifact{OS: "linux", Arch: "amd64", Format: "tar.gz", File: missing, SHA256: strings.Repeat("b", 64)},
		),
		"https://channel.example/v0.4.37.1/checksums.txt": kfChecksums(listed),
	})

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "checksums-incomplete" {
		t.Fatalf("manifest = %+v, want checksums-incomplete (no partial list, no fallback)", got)
	}
	if !strings.Contains(got.Message, missing) {
		t.Fatalf("message = %q, want it to name the first missing file %q", got.Message, missing)
	}
}

// 全部 file 都不在 assets 里：同样硬失败，不回落。
func TestKfReleaseManifestRejectsStaticManifestWithNoRealArtifacts(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-windows-amd64.zip"
	ghost := "xuangene-cli-0.4.37.1-linux-arm64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(kfStaticArtifact{
			OS: "linux", Arch: "arm64", Format: "tar.gz", File: ghost, SHA256: strings.Repeat("c", 64),
		}),
		"https://channel.example/v0.4.37.1/checksums.txt": kfChecksums(name),
	})

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "checksums-incomplete" {
		t.Fatalf("manifest = %+v, want checksums-incomplete", got)
	}
	if !strings.Contains(got.Message, ghost) {
		t.Fatalf("message = %q, want it to name %q", got.Message, ghost)
	}
}

// 清单里写 darwin 也归一化成 macos（生成方写 macos，消费方仍防御）。
func TestKfReleaseManifestStaticNormalizesDarwin(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-darwin-arm64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(kfStaticArtifact{
			OS: "darwin", Arch: "arm64", Format: "tar.gz", File: name, SHA256: strings.Repeat("d", 64),
		}),
	})

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].OS != "macos" {
		t.Fatalf("artifacts = %v, want os macos", got.Artifacts)
	}
}

// asset 列表没给下载地址时，用 channel + tag + 裸文件名拼绝对 url。
func TestKfReleaseManifestStaticBuildsURLFromBareFile(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-arm64.tar.gz"
	release := &GitHubRelease{
		TagName: "v0.4.37.1",
		Assets:  []GitHubReleaseAsset{{Name: name}},
	}
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(kfStaticArtifact{
			OS: "linux", Arch: "arm64", Format: "tar.gz", File: name, SHA256: strings.Repeat("e", 64),
		}),
	})

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].URL != "https://channel.example/v0.4.37.1/"+name {
		t.Fatalf("artifacts = %v, want the url joined from the bare file name", got.Artifacts)
	}
}

// 没有 manifest.json 的旧 release 仍要能装：回落到 assets + checksums。
func TestKfReleaseManifestFallsBackWithoutStaticManifest(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubManifestBodies(t, release, map[string][]byte{
		"https://channel.example/v0.4.37.1/checksums.txt": kfChecksums(name),
	})

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want the assets+checksums fallback to succeed", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].OS != "linux" {
		t.Fatalf("artifacts = %v, want one linux artifact from the fallback", got.Artifacts)
	}
	if got.Source != "assets" {
		t.Fatalf("source = %q, want %q for the assets+checksums fallback", got.Source, "assets")
	}
}

// 官方渠道：静态路径 404，但 release assets 里有 manifest.json，就用它。
func TestKfReleaseManifestUsesManifestAsset(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	assetURL := "https://objects.example/v0.4.37.1/manifest.json"
	release := kfManifestFixture(t, "0.4.37.1", name)
	release.Assets = append(release.Assets, GitHubReleaseAsset{
		Name:               kfStaticManifestName,
		BrowserDownloadURL: assetURL,
	})
	kfStubManifestBodies(t, release, map[string][]byte{
		assetURL: kfStaticJSON(kfStaticArtifact{
			OS: "linux", Arch: "amd64", Format: "tar.gz", File: name, SHA256: strings.Repeat("f", 64),
		}),
	})

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].SHA256 != strings.Repeat("f", 64) {
		t.Fatalf("artifacts = %v, want the manifest asset's entry", got.Artifacts)
	}
	if got.Source != "assets" {
		t.Fatalf("source = %q, want %q for a manifest delivered as a release asset", got.Source, "assets")
	}
}

// assets 里没有精确名为 manifest.json 的条目就回落；名字相近的诱饵不能拿。
func TestKfReleaseManifestIgnoresLookalikeManifestAsset(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-windows-amd64.zip"
	release := kfManifestFixture(t, "0.4.37.1", name)
	decoyURL := "https://objects.example/v0.4.37.1/manifest-old.json"
	release.Assets = append(release.Assets, GitHubReleaseAsset{
		Name:               "manifest-old.json",
		BrowserDownloadURL: decoyURL,
	})
	kfStubManifestBodies(t, release, map[string][]byte{
		decoyURL: kfStaticJSON(kfStaticArtifact{
			OS: "linux", Arch: "arm64", Format: "tar.gz", File: "xuangene-cli-0.4.37.1-linux-arm64.tar.gz", SHA256: strings.Repeat("1", 64),
		}),
		"https://channel.example/v0.4.37.1/checksums.txt": kfChecksums(name),
	})

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want the checksums fallback", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].OS != "windows" {
		t.Fatalf("artifacts = %v, want the checksums fallback (windows), not the lookalike asset", got.Artifacts)
	}
}

// 渠道 JSON 里的 asset URL 可能是明文内网地址：只信任 https，其余用 base 拼。
func TestKfReleaseManifestStaticIgnoresPlainHTTPAssetURL(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-windows-amd64.zip"
	release := kfManifestFixture(t, "0.4.37.1", name)
	release.Assets = []GitHubReleaseAsset{
		{Name: name, BrowserDownloadURL: "http://113.249.120.24:8981/v0.4.37.1/" + name},
	}
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(kfStaticArtifact{
			OS: "windows", Arch: "amd64", Format: "zip", File: name, SHA256: strings.Repeat("a", 64),
		}),
	})

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	want := "https://channel.example/v0.4.37.1/" + name
	if len(got.Artifacts) != 1 || got.Artifacts[0].URL != want {
		t.Fatalf("url = %+v, want %q", got.Artifacts, want)
	}
	if strings.Contains(got.Artifacts[0].URL, "113.249.120.24") {
		t.Fatalf("url leaked the plaintext asset host: %q", got.Artifacts[0].URL)
	}
}

// https 的 asset URL（GitHub 形状）继续用它，不要退回 base 拼。
func TestKfReleaseManifestStaticKeepsHTTPSAssetURL(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	assetURL := "https://objects.githubusercontent.example/releases/" + name
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL(): kfStaticJSON(kfStaticArtifact{
			OS: "linux", Arch: "amd64", Format: "tar.gz", File: name, SHA256: strings.Repeat("b", 64),
		}),
	})
	for i := range release.Assets {
		if release.Assets[i].Name == name {
			release.Assets[i].BrowserDownloadURL = assetURL
		}
	}

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	if len(got.Artifacts) != 1 || got.Artifacts[0].URL != assetURL {
		t.Fatalf("artifacts = %+v, want the https asset url", got.Artifacts)
	}
}

// 回环 http 不能被一起拒掉：fixture 的 base 就是 http://127.0.0.1:...，
// 这里即使 asset 也是 http 回环，仍走 base 拼（不是「保留回环 asset URL」）。
func TestKfReleaseManifestStaticFallsBackToBaseForLoopbackHTTP(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "http://127.0.0.1:19800")
	name := "xuangene-cli-0.4.37.1-linux-arm64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name) // asset URL 也是 http 回环
	kfStubManifestBodies(t, release, map[string][]byte{
		"http://127.0.0.1:19800/v0.4.37.1/manifest.json": kfStaticJSON(kfStaticArtifact{
			OS: "linux", Arch: "arm64", Format: "tar.gz", File: name, SHA256: strings.Repeat("c", 64),
		}),
	})
	release.Assets = []GitHubReleaseAsset{
		{Name: name, BrowserDownloadURL: "http://127.0.0.1:19800/elsewhere/" + name},
	}

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	want := "http://127.0.0.1:19800/v0.4.37.1/" + name
	if len(got.Artifacts) != 1 || got.Artifacts[0].URL != want {
		t.Fatalf("url = %+v, want %q", got.Artifacts, want)
	}
}

// 静态路径超时/连接断（不是 404）：渠道答了但读不到，硬失败且不回落。
func TestKfReleaseManifestFailsWhenStaticManifestUnreadable(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubValue(t, &kfManifestRelease, func() (*GitHubRelease, error) { return release, nil })
	kfStubValue(t, &kfManifestFetchURL, func(url string, _ time.Duration) ([]byte, error) {
		if strings.HasSuffix(url, "/"+kfStaticManifestName) {
			return nil, fmt.Errorf("dial tcp 10.0.0.1: i/o timeout")
		}
		return kfChecksums(name), nil // 回落本来能成功，正是要证明它没发生
	})

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "release-check-failed" {
		t.Fatalf("manifest = %+v, want release-check-failed (must not fall back)", got)
	}
}

// 非 404 的状态码是「渠道答了但读不到」，属于可重试失败，不能回落。
// 这条表守的是 kfFetchStaticManifest 里的正向白名单：放宽成「404 和 502 都
// 算不存在」时，这里必须红。
func TestKfReleaseManifestFailsOnNonNotFoundStatus(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)

	for _, status := range []int{403, 429, 500, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			kfStubValue(t, &kfManifestRelease, func() (*GitHubRelease, error) { return release, nil })
			kfStubValue(t, &kfManifestFetchURL, func(url string, _ time.Duration) ([]byte, error) {
				if strings.HasSuffix(url, "/"+kfStaticManifestName) {
					return nil, &kfHTTPStatusError{StatusCode: status, URL: url}
				}
				return kfChecksums(name), nil // 回落本来能成功，断言 ok:false 即证明没回落
			})

			got := KfBuildReleaseManifest()
			if got.OK || got.Code != "release-check-failed" {
				t.Fatalf("manifest = %+v, want release-check-failed for HTTP %d (must not fall back)", got, status)
			}
		})
	}
}

// 拿到了但 JSON 坏：硬失败，不回落。
func TestKfReleaseManifestRejectsMalformedStaticManifest(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL():                             []byte(`{"version": "0.4.37.1", `),
		"https://channel.example/v0.4.37.1/checksums.txt": kfChecksums(name),
	})

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "checksums-incomplete" {
		t.Fatalf("manifest = %+v, want checksums-incomplete (must not fall back)", got)
	}
}

// 解析成功但 artifacts 为空（典型：字段改名）：硬失败，不回落。
func TestKfReleaseManifestRejectsEmptyStaticManifest(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubManifestBodies(t, release, map[string][]byte{
		kfStaticManifestURL():                             []byte(`{"version":"0.4.37.1","artifacts":[]}`),
		"https://channel.example/v0.4.37.1/checksums.txt": kfChecksums(name),
	})

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "checksums-incomplete" {
		t.Fatalf("manifest = %+v, want checksums-incomplete (must not fall back)", got)
	}
}

// 回落路径：https 的 asset URL 原样保留（GitHub 渠道靠它）。
func TestKfReleaseManifestFallbackKeepsHTTPSAssetURL(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	name := "xuangene-cli-0.4.37.1-linux-amd64.tar.gz"
	release := kfManifestFixture(t, "0.4.37.1", name)
	kfStubManifest(t, release, nil, kfChecksums(name))

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	want := "https://channel.example/v0.4.37.1/" + name
	if len(got.Artifacts) != 1 || got.Artifacts[0].URL != want {
		t.Fatalf("url = %+v, want the https asset url %q", got.Artifacts, want)
	}
}

// 回落路径：生产渠道的 asset URL 是明文 IP，必须用 base 重拼。
func TestKfReleaseManifestFallbackRebuildsPlainHTTPAssetURL(t *testing.T) {
	base := "https://xuangene.quukk.com/api/kf/cli/releases"
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", base)
	name := "xuangene-cli-1.1.5-windows-amd64.zip"
	release := &GitHubRelease{
		TagName: "v1.1.5",
		Assets: []GitHubReleaseAsset{
			{Name: name, BrowserDownloadURL: "http://113.249.120.24:8981/api/kf/cli/releases/v1.1.5/" + name},
			{Name: ChecksumManifestName, BrowserDownloadURL: "https://channel.example/v1.1.5/" + ChecksumManifestName},
		},
	}
	kfStubManifestBodies(t, release, map[string][]byte{
		"https://channel.example/v1.1.5/checksums.txt": kfChecksums(name),
	})

	got := KfBuildReleaseManifest()
	if !got.OK {
		t.Fatalf("ok = false (%s: %s), want true", got.Code, got.Message)
	}
	want := base + "/v1.1.5/" + name
	if len(got.Artifacts) != 1 || got.Artifacts[0].URL != want {
		t.Fatalf("url = %+v, want %q", got.Artifacts, want)
	}
	if strings.Contains(got.Artifacts[0].URL, "113.249.120.24") {
		t.Fatalf("url leaked the plaintext asset host: %q", got.Artifacts[0].URL)
	}
}

// 回落路径：asset 是明文且没有 base 可拼 → 硬失败，绝不放出 http URL。
func TestKfReleaseManifestFallbackFailsWithoutBaseForPlainHTTP(t *testing.T) {
	name := "xuangene-cli-1.1.5-linux-amd64.tar.gz"
	release := &GitHubRelease{
		TagName: "v1.1.5",
		Assets: []GitHubReleaseAsset{
			{Name: name, BrowserDownloadURL: "http://113.249.120.24:8981/v1.1.5/" + name},
			{Name: ChecksumManifestName, BrowserDownloadURL: "https://channel.example/v1.1.5/" + ChecksumManifestName},
		},
	}
	kfStubManifestBodies(t, release, map[string][]byte{
		"https://channel.example/v1.1.5/checksums.txt": kfChecksums(name),
	})
	kfStubValue(t, &kfManifestChannel, func() string { return "" })

	got := KfBuildReleaseManifest()
	if got.OK || got.Code != "release-check-failed" {
		t.Fatalf("manifest = %+v, want release-check-failed", got)
	}
	if !strings.Contains(got.Message, "non-https") {
		t.Fatalf("message = %q, want it to explain the non-https asset url", got.Message)
	}
}

// 清单是外部输入：file 必须是裸文件名，不合格整份拒绝。
func TestKfReleaseManifestStaticRejectsNonBareFile(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	for _, file := range []string{"../evil.zip", "sub/evil.zip", `sub\evil.zip`, "..", ""} {
		t.Run(file, func(t *testing.T) {
			kfStubManifestBodies(t, kfManifestFixture(t, "0.4.37.1"), map[string][]byte{
				kfStaticManifestURL(): kfStaticJSON(kfStaticArtifact{
					OS: "linux", Arch: "amd64", Format: "tar.gz", File: file, SHA256: strings.Repeat("a", 64),
				}),
			})

			got := KfBuildReleaseManifest()
			if got.OK || got.Code != "checksums-incomplete" {
				t.Fatalf("manifest = %+v, want checksums-incomplete", got)
			}
		})
	}
}

// sha256 必须是 64 位小写 hex，不合格整份拒绝。
func TestKfReleaseManifestStaticRejectsBadSHA256(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://channel.example")
	for _, sum := range []string{"", strings.Repeat("A", 64), strings.Repeat("a", 63), "zz" + strings.Repeat("a", 62)} {
		t.Run(sum, func(t *testing.T) {
			kfStubManifestBodies(t, kfManifestFixture(t, "0.4.37.1"), map[string][]byte{
				kfStaticManifestURL(): kfStaticJSON(kfStaticArtifact{
					OS: "linux", Arch: "amd64", Format: "tar.gz",
					File: "xuangene-cli-0.4.37.1-linux-amd64.tar.gz", SHA256: sum,
				}),
			})

			got := KfBuildReleaseManifest()
			if got.OK || got.Code != "checksums-incomplete" {
				t.Fatalf("manifest = %+v, want checksums-incomplete", got)
			}
		})
	}
}
