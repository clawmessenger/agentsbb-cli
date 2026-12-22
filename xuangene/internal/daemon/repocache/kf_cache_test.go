// server/internal/daemon/repocache/kf_cache_test.go
package repocache

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExcludeAgentWorklog(t *testing.T) {
	t.Parallel()

	repo := createTestRepo(t)
	if err := excludeAgentWorklog(repo); err != nil {
		t.Fatalf("excludeAgentWorklog first call failed: %v", err)
	}

	excludedPath, exclude := kfGitInfoExclude(t, repo)
	if !strings.Contains(exclude, ".agent-worklog.md\n") {
		t.Fatalf("expected %s to contain .agent-worklog.md, got:\n%s", excludedPath, exclude)
	}

	// Second call must be idempotent and not append a duplicate.
	if err := excludeAgentWorklog(repo); err != nil {
		t.Fatalf("excludeAgentWorklog second call failed: %v", err)
	}

	_, exclude = kfGitInfoExclude(t, repo)
	if strings.Count(exclude, ".agent-worklog.md") != 1 {
		t.Fatalf("expected exactly one .agent-worklog.md entry, got:\n%s", exclude)
	}
}

func TestExcludeAgentWorklogLinkedWorktree(t *testing.T) {
	t.Parallel()

	// Build a bare repo and a linked worktree. In a linked worktree, .git is a
	// file pointing into the bare repo's worktrees admin dir, so writing to
	// filepath.Join(worktreePath, ".git", "info", "exclude") would miss the
	// real exclude file. This test guards that regression.
	bareRepo := createTestRepo(t)
	worktreeDir := filepath.Join(t.TempDir(), "worktree")

	runGitAuthored(t, bareRepo, "worktree", "add", "--detach", worktreeDir, "HEAD")
	defer runGitAuthored(t, bareRepo, "worktree", "remove", "--force", worktreeDir)

	if err := excludeAgentWorklog(worktreeDir); err != nil {
		t.Fatalf("excludeAgentWorklog in linked worktree failed: %v", err)
	}

	_, exclude := kfGitInfoExclude(t, worktreeDir)
	if !strings.Contains(exclude, ".agent-worklog.md\n") {
		t.Fatalf("expected linked worktree exclude to contain .agent-worklog.md, got:\n%s", exclude)
	}
}

func TestKfCreateDetachedWorktree(t *testing.T) {
	t.Parallel()

	// Use Cache.Sync to set up a modern bare cache (remote-tracking refspec),
	// then exercise the low-level helper directly.
	sourceRepo := createTestRepo(t)
	cache := New(t.TempDir(), testLogger())
	if err := cache.Sync("ws-1", []RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	barePath := cache.Lookup("ws-1", sourceRepo)
	if barePath == "" {
		t.Fatal("expected cached repo")
	}
	baseRef := getRemoteDefaultBranch(barePath)
	if baseRef == "" {
		t.Fatal("expected default branch in cache")
	}

	worktreePath := filepath.Join(t.TempDir(), "trunk-worktree")
	actualBranch, err := kfCreateDetachedWorktree(barePath, worktreePath, baseRef)
	if err != nil {
		t.Fatalf("kfCreateDetachedWorktree failed: %v", err)
	}
	if actualBranch != "" {
		t.Fatalf("expected empty branch name for detached worktree, got %q", actualBranch)
	}

	if _, err := os.Stat(worktreePath); os.IsNotExist(err) {
		t.Fatalf("worktree path does not exist: %s", worktreePath)
	}

	// Must be detached HEAD.
	out := gitOutput(t, worktreePath, "rev-parse", "--abbrev-ref", "HEAD")
	if out != "HEAD" {
		t.Fatalf("expected detached HEAD, got %q", out)
	}

	_, exclude := kfGitInfoExclude(t, worktreePath)
	if !strings.Contains(exclude, ".agent-worklog.md\n") {
		t.Fatalf("expected .agent-worklog.md exclude, got:\n%s", exclude)
	}
}

func TestKfUpdateTrunkBasedWorktree(t *testing.T) {
	t.Parallel()

	sourceRepo := createTestRepo(t)
	cache := New(t.TempDir(), testLogger())
	if err := cache.Sync("ws-1", []RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	barePath := cache.Lookup("ws-1", sourceRepo)
	baseRef := getRemoteDefaultBranch(barePath)
	if baseRef == "" {
		t.Fatal("expected default branch in cache")
	}

	// Create initial detached worktree.
	worktreePath := filepath.Join(t.TempDir(), "trunk-worktree")
	if _, err := kfCreateDetachedWorktree(barePath, worktreePath, baseRef); err != nil {
		t.Fatalf("kfCreateDetachedWorktree failed: %v", err)
	}

	// Dirty the worktree with tracked changes, untracked files, and directories.
	if err := os.WriteFile(filepath.Join(worktreePath, "tracked.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktreePath, "untracked.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatalf("write untracked file: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(worktreePath, "untracked-dir"), 0o755); err != nil {
		t.Fatalf("mkdir untracked-dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktreePath, "untracked-dir", "nested.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatalf("write nested file: %v", err)
	}
	runGitAuthored(t, worktreePath, "add", "tracked.txt")

	// Add a new commit upstream so the update actually moves HEAD.
	addEmptyCommit(t, sourceRepo, "upstream advance")
	wantHead := gitHead(t, sourceRepo)
	if err := cache.Sync("ws-1", []RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatalf("refresh sync failed: %v", err)
	}
	baseRef = getRemoteDefaultBranch(barePath)

	stashed, err := kfUpdateTrunkBasedWorktree(worktreePath, baseRef)
	if err != nil {
		t.Fatalf("kfUpdateTrunkBasedWorktree failed: %v", err)
	}
	// 返回值就是调用点用来打 WARN 的信号：脏 worktree 必须报告已 stash，
	// 否则留下的条目永远没人知道。
	if !stashed {
		t.Fatal("expected the caller to be told a stash was created")
	}

	if got := gitHead(t, worktreePath); got != wantHead {
		t.Fatalf("worktree HEAD = %s, want refreshed upstream %s", got, wantHead)
	}

	for _, name := range []string{"tracked.txt", "untracked.txt", "untracked-dir"} {
		if _, err := os.Stat(filepath.Join(worktreePath, name)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be cleaned, but it still exists", name)
		}
	}

	// Verify the stash was created and captures the tracked change.
	stashList := gitOutput(t, worktreePath, "stash", "list")
	if !strings.Contains(stashList, "auto-stash-trunk-based-reuse") {
		t.Fatalf("expected auto-stash entry, got:\n%s", stashList)
	}

	_, exclude := kfGitInfoExclude(t, worktreePath)
	if !strings.Contains(exclude, ".agent-worklog.md\n") {
		t.Fatalf("expected .agent-worklog.md exclude, got:\n%s", exclude)
	}
}

func TestKfUpdateTrunkBasedWorktreeCleanNoChanges(t *testing.T) {
	t.Parallel()

	sourceRepo := createTestRepo(t)
	cache := New(t.TempDir(), testLogger())
	if err := cache.Sync("ws-1", []RepoInfo{{URL: sourceRepo}}); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	barePath := cache.Lookup("ws-1", sourceRepo)
	baseRef := getRemoteDefaultBranch(barePath)
	if baseRef == "" {
		t.Fatal("expected default branch in cache")
	}

	worktreePath := filepath.Join(t.TempDir(), "trunk-worktree")
	if _, err := kfCreateDetachedWorktree(barePath, worktreePath, baseRef); err != nil {
		t.Fatalf("kfCreateDetachedWorktree failed: %v", err)
	}

	// Update with no local changes must not fail and must not create a stash.
	stashed, err := kfUpdateTrunkBasedWorktree(worktreePath, baseRef)
	if err != nil {
		t.Fatalf("kfUpdateTrunkBasedWorktree failed: %v", err)
	}
	if stashed {
		t.Fatal("clean worktree must not report a stash")
	}

	stashList := gitOutput(t, worktreePath, "stash", "list")
	if strings.TrimSpace(stashList) != "" {
		t.Fatalf("expected no stash entries for clean worktree, got:\n%s", stashList)
	}
}

// gitOutput runs `git -C repoPath args...` and returns trimmed stdout. It fails
// the test if the command errors.
func gitOutput(t *testing.T, repoPath string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", repoPath}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
	)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, repoPath, err)
	}
	return strings.TrimSpace(string(out))
}

// kfGitInfoExclude returns the resolved path and content of the git exclude
// file for repoPath. It uses the same --git-path resolution as
// excludeAgentWorklog so it correctly handles linked worktrees where the
// exclude file lives in the common git dir.
func kfGitInfoExclude(t *testing.T, repoPath string) (string, string) {
	t.Helper()
	out, err := exec.Command("git", "-C", repoPath, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		t.Fatalf("git rev-parse --git-path info/exclude in %s: %v", repoPath, err)
	}
	excludePath := strings.TrimSpace(string(out))
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(repoPath, excludePath)
	}
	data, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("read exclude file %s: %v", excludePath, err)
	}
	return excludePath, string(data)
}
