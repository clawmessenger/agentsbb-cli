// server/internal/daemon/repocache/kf_cache.go
package repocache

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WorktreeParams extension fields are documented in the design spec.
// They are embedded in the existing WorktreeParams via KF markers in cache.go.

// kfUpdateTrunkBasedWorktree prepares an existing worktree for Trunk-Based
// reuse. It stashes any local changes (including untracked files) when they
// exist, fetches the latest refs from origin, checks out a detached HEAD at
// baseRef, and cleans untracked files/directories.
//
// The stash is deliberately left behind and never popped here: linked worktrees
// of one repository share a single refs/stash stack, so applying an entry could
// land another worktree's changes on this detached HEAD. Callers report the
// stash so a human can recover it.
//
// The bool reports whether this call created a stash entry.
func kfUpdateTrunkBasedWorktree(worktreePath, baseRef string) (bool, error) {
	stashed := false
	// 1. Check if there are local changes (including untracked) before stashing.
	statusOut, err := runGitCombinedOutput("-C", worktreePath, "status", "--porcelain")
	if err != nil {
		return false, fmt.Errorf("check worktree status: %w", err)
	}
	if strings.TrimSpace(string(statusOut)) != "" {
		// 2. Stash current worktree state including untracked files.
		if _, err := runGitCombinedOutput("-C", worktreePath, "stash", "push", "--include-untracked",
			"-m", "auto-stash-trunk-based-reuse"); err != nil {
			return false, fmt.Errorf("stash worktree state: %w", err)
		}
		stashed = true
	}

	// 3. Fetch latest refs from origin in this worktree.
	if _, err := runGitCombinedOutput("-C", worktreePath, "fetch", "origin"); err != nil {
		return false, fmt.Errorf("fetch origin: %w", err)
	}

	// 4. Checkout detached HEAD to the latest baseRef.
	if err := runGit("-C", worktreePath, "checkout", "--detach", baseRef); err != nil {
		return false, fmt.Errorf("checkout detached base ref: %w", err)
	}

	// 5. Clean untracked files and directories (respects .gitignore).
	if err := runGit("-C", worktreePath, "clean", "-fd"); err != nil {
		return false, fmt.Errorf("clean worktree: %w", err)
	}

	// 6. Ensure .agent-worklog.md is excluded from git tracking.
	if err := excludeAgentWorklog(worktreePath); err != nil {
		return false, fmt.Errorf("exclude agent worklog: %w", err)
	}

	return stashed, nil
}

// kfCreateDetachedWorktree creates a new linked worktree at worktreePath from
// the bare cache at barePath, checked out as a detached HEAD at baseRef. The
// caller is responsible for cleaning up the worktree on failure (the shared
// bare cache admin record is modified by git worktree add, so partial failure
// cleanup belongs to the caller's scope).
func kfCreateDetachedWorktree(barePath, worktreePath, baseRef string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(worktreePath), 0o755); err != nil {
		return "", fmt.Errorf("create worktree parent dir: %w", err)
	}
	if out, err := runGitCombinedOutput("-C", barePath, "worktree", "add", "--detach", worktreePath, baseRef); err != nil {
		return "", fmt.Errorf("git worktree add --detach: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if err := excludeAgentWorklog(worktreePath); err != nil {
		return "", fmt.Errorf("exclude agent worklog: %w", err)
	}
	return "", nil
}

func hasExcludePattern(content, pattern string) bool {
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == pattern {
			return true
		}
	}
	return false
}

func excludeAgentWorklog(worktreePath string) error {
	out, err := runGitCombinedOutput("-C", worktreePath, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return fmt.Errorf("resolve exclude path: %w", err)
	}
	excludePath := strings.TrimSpace(string(out))
	if excludePath == "" {
		return fmt.Errorf("empty exclude path")
	}
	// git may return a path relative to the worktree; the daemon is not
	// guaranteed to run from inside the worktree, so resolve it absolutely.
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(worktreePath, excludePath)
	}

	// Ensure the parent directory exists.
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return fmt.Errorf("create exclude dir: %w", err)
	}

	content, err := os.ReadFile(excludePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read exclude file: %w", err)
	}
	if hasExcludePattern(string(content), ".agent-worklog.md") {
		return nil
	}

	f, err := os.OpenFile(excludePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open exclude file: %w", err)
	}
	defer f.Close()

	if len(content) > 0 && !strings.HasSuffix(string(content), "\n") {
		if _, err := f.WriteString("\n"); err != nil {
			return fmt.Errorf("write newline to exclude file: %w", err)
		}
	}
	if _, err := f.WriteString(".agent-worklog.md\n"); err != nil {
		return fmt.Errorf("write exclude pattern: %w", err)
	}
	return nil
}
