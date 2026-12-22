package repoprompt

import "testing"

// golden：这一整段必须是 daemon 写进 AGENTS.md 的原文。任何格式变化
// （标点、空行、标签顺序）都会同时改变预览与注入，必须显式改这里。
func TestSectionGolden(t *testing.T) {
	got := Section([]Repo{
		{URL: "https://github.com/a/a.git", Description: "后端仓库", Mode: "trunk_based", SharedBranch: "dev1"},
		{URL: "https://github.com/b/b.git", Mode: "trunk_based"},
		{URL: "https://github.com/c/c.git", Description: "x", Ref: "release/1", Mode: "feature_branch"},
	})
	want := "## Repositories\n\n" +
		"Available repositories for this task:\n\n" +
		"Fetch one with `xuangene repo checkout <url>` (idempotent). Add `--ref <branch-or-sha>` when a task or handoff names an exact revision.\n\n" +
		"- https://github.com/a/a.git — 后端仓库 [trunk-based, shared branch: dev1]\n" +
		"- https://github.com/b/b.git [trunk-based]\n" +
		"- https://github.com/c/c.git — x [ref: release/1]\n" +
		"\n"
	if got != want {
		t.Fatalf("Section mismatch:\n got=%q\nwant=%q", got, want)
	}
}

func TestSectionEmpty(t *testing.T) {
	if got := Section(nil); got != "" {
		t.Fatalf("Section(nil) = %q, want empty", got)
	}
}
