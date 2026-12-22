package daemon

import (
	"path/filepath"
	"strings"
	"testing"
)

// The "~" prefix must be expanded inside the daemon package because Go's
// filepath.Abs never expands it and PowerShell does not expand it for external
// programs. These tests pin the accepted spellings; the integration test below
// pins that ResolveWorkspacesRoot actually uses the helper.
func TestKfExpandHomePrefixAcceptsTildeForms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	abs := filepath.Join(home, "data")
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"bare tilde", "~", home},
		{"tilde slash", "~/xuangene_workspaces", filepath.Join(home, "xuangene_workspaces")},
		{"tilde backslash (PowerShell)", `~\xuangene_workspaces`, filepath.Join(home, "xuangene_workspaces")},
		{"tilde slash only", "~/", home},
		{"absolute untouched", abs, abs},
		{"relative untouched", "data/ws", "data/ws"},
		{"empty untouched", "", ""},
		// The helper must be a pure passthrough for anything that is not a
		// tilde path: trimming belongs to the callers, so an env value with
		// stray spaces keeps its existing meaning.
		{"leading space is not a tilde", " ~/x", " ~/x"},
		{"whitespace only", "  ", "  "},
		{"absolute with trailing space", abs + " ", abs + " "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := KfExpandHomePrefix(tc.in)
			if err != nil {
				t.Fatalf("KfExpandHomePrefix(%q): %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("KfExpandHomePrefix(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestKfExpandHomePrefixRejectsUserSyntax(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	for _, in := range []string{"~other/x", "~other", `~other\x`} {
		if _, err := KfExpandHomePrefix(in); err == nil {
			t.Fatalf("KfExpandHomePrefix(%q) accepted ~user syntax, want error", in)
		} else if !strings.Contains(err.Error(), "~user") {
			t.Fatalf("KfExpandHomePrefix(%q) error = %v, want it to explain the ~user restriction", in, err)
		}
	}
}

func TestKfExpandHomePrefixWithoutHomeFails(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")

	_, err := KfExpandHomePrefix("~/x")
	if err == nil {
		t.Fatal("KfExpandHomePrefix succeeded without a home directory, want error")
	}
	if !strings.Contains(err.Error(), "XUANGENE_WORKSPACES_ROOT") {
		t.Fatalf("error = %v, want it to point at XUANGENE_WORKSPACES_ROOT", err)
	}
}

// ResolveWorkspacesRoot is the single authority every reader goes through, so
// the expansion has to happen there too — otherwise a "~" coming from the env
// var or a hand-edited config.json would still become <cwd>/~.
func TestKfExpandHomePrefixAppliesInResolveWorkspacesRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XUANGENE_WORKSPACES_ROOT", "")

	got, err := ResolveWorkspacesRoot("", "~/from-override")
	if err != nil {
		t.Fatalf("ResolveWorkspacesRoot: %v", err)
	}
	if want := filepath.Join(home, "from-override"); got != want {
		t.Fatalf("ResolveWorkspacesRoot override = %q, want expanded %q", got, want)
	}

	t.Setenv("XUANGENE_WORKSPACES_ROOT", "~/from-env")
	got, err = ResolveWorkspacesRoot("", "")
	if err != nil {
		t.Fatalf("ResolveWorkspacesRoot: %v", err)
	}
	if want := filepath.Join(home, "from-env"); got != want {
		t.Fatalf("ResolveWorkspacesRoot env = %q, want expanded %q", got, want)
	}
}
