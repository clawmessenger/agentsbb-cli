package cli

import "testing"

func TestKFReleaseAPIBaseFromEnv(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "http://releases.test/api/kf/cli/releases/")
	if got := KFReleaseAPIBase(); got != "http://releases.test/api/kf/cli/releases" {
		t.Fatalf("KFReleaseAPIBase() = %q, want trailing slash trimmed", got)
	}
}

func TestKFReleaseAPIBaseEmptyByDefault(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "")
	if got := KFReleaseAPIBase(); got != "" {
		t.Fatalf("KFReleaseAPIBase() = %q, want empty (official behaviour)", got)
	}
}

func TestKFReleaseAPIBaseBakedDefaultUsedWhenEnvUnset(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "")
	orig := kfReleaseBaseDefault
	kfReleaseBaseDefault = "http://srv.test/api/kf/cli/releases/"
	t.Cleanup(func() { kfReleaseBaseDefault = orig })

	if got := KFReleaseAPIBase(); got != "http://srv.test/api/kf/cli/releases" {
		t.Fatalf("KFReleaseAPIBase() = %q, want baked default with trailing slash trimmed", got)
	}
}

func TestKFReleaseAPIBaseEnvOverridesBakedDefault(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "http://override.test/api/kf/cli/releases")
	orig := kfReleaseBaseDefault
	kfReleaseBaseDefault = "http://srv.test/api/kf/cli/releases"
	t.Cleanup(func() { kfReleaseBaseDefault = orig })

	if got := KFReleaseAPIBase(); got != "http://override.test/api/kf/cli/releases" {
		t.Fatalf("KFReleaseAPIBase() = %q, want env to win over baked default", got)
	}
}

// 输出字段 channel 用的是这个函数：只裁尾部斜杠，大小写/端口/scheme 原样。
func TestKfReleaseChannel(t *testing.T) {
	t.Run("env wins and keeps case and port", func(t *testing.T) {
		t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://Channel.Example:8443/api/kf/cli/releases//")
		kfStubValue(t, &kfReleaseBaseDefault, "https://baked.example")
		if got := KfReleaseChannel(); got != "https://Channel.Example:8443/api/kf/cli/releases" {
			t.Fatalf("KfReleaseChannel() = %q, want the env value with trailing slashes trimmed", got)
		}
	})

	t.Run("baked default when env is empty", func(t *testing.T) {
		t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "")
		kfStubValue(t, &kfReleaseBaseDefault, "https://baked.example/")
		if got := KfReleaseChannel(); got != "https://baked.example" {
			t.Fatalf("KfReleaseChannel() = %q, want the baked default", got)
		}
	})

	t.Run("official base when nothing is configured", func(t *testing.T) {
		t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "")
		kfStubValue(t, &kfReleaseBaseDefault, "")
		if got := KfReleaseChannel(); got != OfficialReleaseAPIBase {
			t.Fatalf("KfReleaseChannel() = %q, want the official base (never empty)", got)
		}
	})
}
