package execenv

import (
	"strings"
	"testing"
)

// 仓库描述进入 ## Repositories、Project Context 不再重复列仓库之后的行为。
//
// 判据用标题串而不是 URL：URL 本来就该出现在 ## Repositories，用 Contains(url)
// 证明不了 Project Context 有没有再列一遍。

func TestProjectContextOmitsReposAlreadyInRepositories(t *testing.T) {
	t.Parallel()

	const repoURL = "https://github.com/org/repo.git"
	s := buildMetaSkillContent("claude", TaskContextForEnv{
		IssueID:   "11111111-2222-3333-4444-555555555555",
		ProjectID: "22222222-3333-4444-5555-666666666666",
		Repos:     []RepoContextForEnv{{URL: repoURL, Description: "前端站点"}},
		ProjectResources: []ProjectResourceForEnv{
			{ResourceType: "github_repo", ResourceRef: []byte(`{"url":"` + repoURL + `"}`), Label: "前端站点"},
		},
	})

	if !strings.Contains(s, "## Repositories") {
		t.Fatalf("missing ## Repositories\n---\n%s", s)
	}
	if strings.Contains(s, "Project resources (") {
		t.Fatalf("Project Context opened a resources block whose only member is a repo\n---\n%s", s)
	}
	if strings.Contains(s, "**GitHub repo**") {
		t.Fatalf("repo rendered a second time through formatProjectResource\n---\n%s", s)
	}
	if strings.Contains(s, "This project has no resources attached yet.") {
		t.Fatalf("a repo-only project claimed to have no resources\n---\n%s", s)
	}
}

func TestProjectContextKeepsNonRepoResources(t *testing.T) {
	t.Parallel()

	const repoURL = "https://github.com/org/repo.git"
	const notionURL = "https://notion.so/page-1"
	s := buildMetaSkillContent("claude", TaskContextForEnv{
		IssueID:   "11111111-2222-3333-4444-555555555555",
		ProjectID: "22222222-3333-4444-5555-666666666666",
		Repos:     []RepoContextForEnv{{URL: repoURL}},
		ProjectResources: []ProjectResourceForEnv{
			{ResourceType: "github_repo", ResourceRef: []byte(`{"url":"` + repoURL + `"}`)},
			{ResourceType: "notion_page", ResourceRef: []byte(`{"url":"` + notionURL + `"}`)},
		},
	})

	idx := strings.Index(s, "## Project Context")
	if idx < 0 {
		t.Fatalf("missing ## Project Context\n---\n%s", s)
	}
	tail := s[idx:]
	if !strings.Contains(tail, "Project resources (") {
		t.Fatalf("non-repo resource was dropped from Project Context\n---\n%s", tail)
	}
	if !strings.Contains(tail, notionURL) {
		t.Fatalf("non-repo resource missing its bullet\n---\n%s", tail)
	}
	if strings.Contains(tail, repoURL) {
		t.Fatalf("repo listed again under Project Context\n---\n%s", tail)
	}
}

func TestProjectContextEmptyResourcesKeepsSentence(t *testing.T) {
	t.Parallel()

	s := buildMetaSkillContent("claude", TaskContextForEnv{
		IssueID:   "11111111-2222-3333-4444-555555555555",
		ProjectID: "22222222-3333-4444-5555-666666666666",
	})

	if !strings.Contains(s, "This project has no resources attached yet.") {
		t.Fatalf("genuinely empty project lost its no-resources sentence\n---\n%s", s)
	}
}

func TestRepositoriesRendersLabelAsDescription(t *testing.T) {
	t.Parallel()

	const repoURL = "https://github.com/org/repo.git"
	s := buildMetaSkillContent("claude", TaskContextForEnv{
		IssueID:   "11111111-2222-3333-4444-555555555555",
		ProjectID: "22222222-3333-4444-5555-666666666666",
		Repos:     []RepoContextForEnv{{URL: repoURL, Description: "前端站点"}},
	})

	want := "- " + repoURL + " — 前端站点"
	found := false
	for _, line := range strings.Split(s, "\n") {
		if line == want {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("repo line is not %q\n---\n%s", want, s)
	}

	// `--ref` 的用法说明从 Project Context 搬到了 Repositories；旧位置留着就是
	// 悬空引用——那里的清单已经不再列仓库。
	idx := strings.Index(s, "## Repositories")
	if idx < 0 {
		t.Fatalf("missing ## Repositories\n---\n%s", s)
	}
	if !strings.Contains(s[idx:], "`--ref <branch-or-sha>`") {
		t.Fatalf("Repositories lost the --ref guidance\n---\n%s", s[idx:])
	}
	pc := strings.Index(s, "## Project Context")
	if pc >= 0 && strings.Contains(s[pc:], "`--ref <branch-or-sha>`") {
		t.Fatalf("--ref guidance still repeated in Project Context\n---\n%s", s[pc:])
	}
}

// 每仓 ref 要出现在仓库行上：描述之后、模式标签之前。断言整行到字符级——Contains
// 证明不了顺序，而顺序错了就是在说「描述属于 ref」或者「分支标签属于描述」。
func TestRepositoriesRendersRefAfterDescription(t *testing.T) {
	t.Parallel()

	const repoURL = "https://github.com/org/repo.git"
	cases := []struct {
		name string
		repo RepoContextForEnv
		want string
	}{
		{
			name: "ref sits between description and the mode label",
			repo: RepoContextForEnv{
				URL:               repoURL,
				Description:       "前端站点",
				Ref:               "release/2.1",
				CollaborationMode: "trunk_based",
				TrunkBranch:       "dev",
			},
			want: "- " + repoURL + " — 前端站点 [ref: release/2.1] [trunk-based, shared branch: dev]",
		},
		{
			name: "ref without a description",
			repo: RepoContextForEnv{URL: repoURL, Ref: "abc1234"},
			want: "- " + repoURL + " [ref: abc1234]",
		},
		{
			name: "no ref adds nothing",
			repo: RepoContextForEnv{URL: repoURL, Description: "前端站点", CollaborationMode: "trunk_based"},
			want: "- " + repoURL + " — 前端站点 [trunk-based]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := buildMetaSkillContent("claude", TaskContextForEnv{
				IssueID:   "11111111-2222-3333-4444-555555555555",
				ProjectID: "22222222-3333-4444-5555-666666666666",
				Repos:     []RepoContextForEnv{tc.repo},
			})

			found := false
			for _, line := range strings.Split(s, "\n") {
				if line == tc.want {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("repo line is not %q\n---\n%s", tc.want, s)
			}
		})
	}
}
