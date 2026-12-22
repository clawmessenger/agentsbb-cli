package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// KfExpandHomePrefix expands a leading "~" to the current user's home
// directory.
//
// It exists because two things that look like they would handle "~" do not:
// Go's filepath.Abs never expands it, and PowerShell passes "~" through to
// external programs unexpanded (unlike bash/zsh). Without this, a user who
// follows the download page and runs `xuangene set workdir ~/data/xuangene_workspaces`
// from PowerShell would get a directory literally named "~" under the cwd.
//
// Accepted spellings: "~", "~/...", and "~\\..." (the PowerShell form).
// "~user/..." is rejected explicitly: Go has no portable way to resolve another
// user's home, and silently treating it as a relative path is the exact trap
// this helper exists to prevent.
func KfExpandHomePrefix(p string) (string, error) {
	var rest string
	expand := false
	switch {
	case p == "~":
		expand = true
	case strings.HasPrefix(p, "~/"), strings.HasPrefix(p, `~\`):
		expand, rest = true, p[2:]
	case strings.HasPrefix(p, "~"):
		return "", fmt.Errorf("~user form is not supported (%q); use ~ or an absolute path", p)
	}
	if !expand {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w (set XUANGENE_WORKSPACES_ROOT to override)", err)
	}
	if rest == "" {
		return home, nil
	}
	return filepath.Join(home, rest), nil
}
