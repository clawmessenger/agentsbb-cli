package daemon

import (
	"strings"
	"testing"
)

// 老服务端的 SOP 已不在仓库里（A-1 Task 1 重写了服务端文本），所以这里固化一份
// 等价样本：shim 要杀的是历史版本，样本不能跟着实现漂移。
const kfLegacySOPSample = `## Trunk-Based Git 协作规范

本项目采用 **Trunk-Based 协作模式**，所有开发者在 "dev" 分支上协作。
最大连续 rebase+push 重试次数：不限（留空/不填表示不限制）。

### 每次执行前（必做）

# 0. 如果 daemon 在复用 worktree 时保存了未提交的修改，先恢复
git stash list | grep -q "auto-stash-trunk-based-reuse" && git stash pop

# 1. 确保本地有共享分支
git fetch origin
git checkout -B dev origin/dev
git pull --rebase origin dev

### 修改完成后（节点结束前必做）

git add -A
git commit -m "{type}: {description}"
git push origin HEAD:dev

无论哪种情况，都不要等待人工介入。`

func TestStripLegacyTrunkSOP(t *testing.T) {
	tests := []struct {
		name         string
		instructions string
		gitGuide     string
		want         string
	}{
		{
			// 最常见的形态：agent 没配 instructions，老服务端直接整段追加，
			// 于是块从偏移 0 开始，前面没有空行。锚点若要求 "\n\n" 前缀就会漏。
			name:         "old SOP alone starts at offset zero",
			instructions: kfLegacySOPSample,
			want:         "",
		},
		{
			name:         "old SOP appended after agent body",
			instructions: "Be a careful engineer.\n\n" + kfLegacySOPSample,
			want:         "Be a careful engineer.",
		},
		{
			name:         "new heading is never stripped",
			instructions: "Preamble.\n\n## Git Collaboration\n\nFetch, commit, push.\n\n无论哪种情况，都不要等待人工介入。",
			want:         "Preamble.\n\n## Git Collaboration\n\nFetch, commit, push.\n\n无论哪种情况，都不要等待人工介入。",
		},
		{
			// 新服务端会用 git_guide 下发新文本；它若还带老块，那也是服务端自己的
			// 判断，daemon 在这里截断只可能是误伤。
			name:         "git_guide wins over any text match",
			instructions: "Be a careful engineer.\n\n" + kfLegacySOPSample,
			gitGuide:     "## Git Collaboration\n\nfresh policy",
			want:         "Be a careful engineer.\n\n" + kfLegacySOPSample,
		},
		{
			name:         "heading not at a line start is left alone",
			instructions: "notes: ## Trunk-Based Git 协作规范\n\n最大连续 rebase+push 重试次数\n\n无论哪种情况，都不要等待人工介入。",
			want:         "notes: ## Trunk-Based Git 协作规范\n\n最大连续 rebase+push 重试次数\n\n无论哪种情况，都不要等待人工介入。",
		},
		{
			// 标题和标记都在、长度也够，但结尾不是那句收尾 —— 说明这不是老 SOP
			// 的尾部，截断会删掉它之后的内容。
			name:         "block without the closing sentence is left alone",
			instructions: strings.TrimSuffix(kfLegacySOPSample, kfLegacySOPEnd) + "结束。",
			want:         strings.TrimSuffix(kfLegacySOPSample, kfLegacySOPEnd) + "结束。",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, cut := stripLegacyTrunkSOP(tc.instructions, tc.gitGuide)
			if got != tc.want {
				t.Fatalf("stripLegacyTrunkSOP:\n got %q\nwant %q", got, tc.want)
			}
			if got == tc.instructions && cut != 0 {
				t.Fatalf("untouched input must report cut 0, got %d", cut)
			}
		})
	}
}

// 诱饵之后还跟着真指令：只靠「标题 + 自我标识」会把后面的任务要求一起删掉。
// 这条用例必须长到能过长度闸门，否则它会因为「块太短」而通过，测不到收尾句那道闸。
func TestStripLegacyTrunkSOPKeepsInstructionsAfterDecoy(t *testing.T) {
	decoy := "Preamble.\n\n" +
		strings.TrimSuffix(kfLegacySOPSample, kfLegacySOPEnd) +
		"以上为历史片段。\n\n## Task\n\nDo the work, then report."

	block := decoy[strings.LastIndex(decoy, kfLegacySOPHeading):]
	if len(block) < 200 {
		t.Fatalf("decoy fixture is only %d bytes; it must clear the length gate to exercise the closing-sentence gate", len(block))
	}

	got, cut := stripLegacyTrunkSOP(decoy, "")
	if got != decoy {
		t.Fatalf("decoy must not be stripped:\n got %q", got)
	}
	if cut != 0 {
		t.Fatalf("cut = %d, want 0", cut)
	}
}

func TestStripLegacyTrunkSOPReportsCutLength(t *testing.T) {
	in := "Body.\n\n" + kfLegacySOPSample
	got, cut := stripLegacyTrunkSOP(in, "")
	if got != "Body." {
		t.Fatalf("got %q, want %q", got, "Body.")
	}
	if cut != len(in)-len("Body.") {
		t.Fatalf("cut = %d, want %d", cut, len(in)-len("Body."))
	}
}
