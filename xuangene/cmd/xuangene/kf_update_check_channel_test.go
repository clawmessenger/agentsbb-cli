package main

import (
	"errors"
	"testing"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// channel 是「从哪儿查的」唯一可见性来源：dev、失败、成功三条分支都必须带，
// 且值来自实际生效的 base（env 覆盖后），不是常量。baked / official 的解析
// 在 cli.KfReleaseChannel 的表里有测试，这里验证命令层确实用了它。
func TestUpdateCheckCarriesChannel(t *testing.T) {
	t.Setenv("XUANGENE_KF_RELEASE_API_BASE", "https://Channel.Example:8443/api/kf/cli/releases/")
	want := "https://Channel.Example:8443/api/kf/cli/releases"

	cases := []struct {
		name     string
		version  string
		release  *cli.GitHubRelease
		fetchErr error
	}{
		{"newer-available", "1.1.7", &cli.GitHubRelease{TagName: "v1.2.0"}, nil},
		{"failed", "1.1.7", nil, errors.New("release API returned 503")},
		{"dev-build", "dev", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, _ := kfRunCheckJSON(t, tc.version, tc.release, tc.fetchErr)
			if doc["channel"] != want {
				t.Fatalf("channel = %v, want %q (doc %v)", doc["channel"], want, doc)
			}
		})
	}
}
