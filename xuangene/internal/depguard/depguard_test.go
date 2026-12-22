package depguard

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The xuangene CLI is an independent module under agentsbb_cli/xuangene. It
// must only depend on the packages migrated into this module, never on the
// multica server packages that share the module path prefix by coincidence.
var allowedServerPackages = map[string]bool{
	"github.com/xuangene/xuangene/server/cmd/xuangene":                true,
	"github.com/xuangene/xuangene/server/internal/agentconfig":        true,
	"github.com/xuangene/xuangene/server/internal/auth":               true,
	"github.com/xuangene/xuangene/server/internal/cli":                true,
	"github.com/xuangene/xuangene/server/internal/daemon":             true,
	"github.com/xuangene/xuangene/server/internal/daemon/execenv":     true,
	"github.com/xuangene/xuangene/server/internal/daemon/processtree": true,
	"github.com/xuangene/xuangene/server/internal/daemon/repocache":   true,
	"github.com/xuangene/xuangene/server/internal/depguard":           true,
	"github.com/xuangene/xuangene/server/internal/logger":             true,
	"github.com/xuangene/xuangene/server/internal/rchub":              true,
	"github.com/xuangene/xuangene/server/internal/repoprompt":         true,
	"github.com/xuangene/xuangene/server/internal/resumecheck":        true,
	"github.com/xuangene/xuangene/server/internal/runtimeapps":        true,
	"github.com/xuangene/xuangene/server/internal/selfexec":           true,
	"github.com/xuangene/xuangene/server/internal/shellguard":         true,
	"github.com/xuangene/xuangene/server/internal/skill":              true,
	"github.com/xuangene/xuangene/server/internal/sourcecontext":      true,
	"github.com/xuangene/xuangene/server/internal/util":               true,
	"github.com/xuangene/xuangene/server/internal/util/secretbox":     true,
	"github.com/xuangene/xuangene/server/pkg/agent":                   true,
	"github.com/xuangene/xuangene/server/pkg/protocol":                true,
	"github.com/xuangene/xuangene/server/pkg/redact":                  true,
	"github.com/xuangene/xuangene/server/pkg/remotemcp":               true,
	"github.com/xuangene/xuangene/server/pkg/remotemcp/remotemcptest": true,
	"github.com/xuangene/xuangene/server/pkg/skillbundle":             true,
	"github.com/xuangene/xuangene/server/pkg/taskfailure":             true,
}

func TestCLIDependenciesStayInsideXuangeneModule(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	moduleRoot := filepath.Join(filepath.Dir(file), "..", "..")
	cmd := exec.Command("go", "list", "-test", "-deps", "./...")
	cmd.Dir = moduleRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -test -deps ./...: %v\n%s", err, out)
	}
	const prefix = "github.com/xuangene/xuangene/server/"
	seen := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		pkg := strings.TrimSpace(line)
		// `go list -test` emits test variants as "pkg [pkg.test]" and synthetic
		// test main packages as "pkg.test"; both belong to their base package.
		if idx := strings.Index(pkg, " ["); idx > 0 {
			pkg = pkg[:idx]
		}
		pkg = strings.TrimSuffix(pkg, ".test")
		if !strings.HasPrefix(pkg, prefix) {
			continue
		}
		seen[pkg] = true
		if !allowedServerPackages[pkg] {
			t.Errorf("unexpected server package dependency: %s", pkg)
		}
	}
	if len(seen) < len(allowedServerPackages) {
		t.Fatalf("go list -test -deps ./... saw %d xuangene server packages but whitelist has %d; dependency scan did not cover the whole module",
			len(seen), len(allowedServerPackages))
	}
}
