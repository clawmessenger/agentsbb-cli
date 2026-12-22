package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/xuangene/xuangene/server/pkg/agent"
)

// TestDefaultAgentCommandNamesCoversAllProbes guards the invariant documented
// on defaultAgentCommandNames: the shell-fallback resolver only pre-fetches
// canonical paths for the bare command names in that list, so every agent the
// probe loop tries must appear there. A GUI/Launchpad-started daemon does not
// inherit the interactive shell PATH, so an agent missing from this list is
// undetectable when its binary lives only on the login-shell PATH (e.g. an
// `npm install -g` global). This test parses the probe(...) calls so a new
// probe can't silently diverge from the fallback list.
//
// It parses agents_probe.go, which is where probeAgentCLIs now lives. It used
// to parse config.go and silently degraded into a no-op when the probe loop
// moved out of that file — which is how the missing "qodercli" entry survived
// (MUL-5524). probeSourceFile is asserted to actually contain probe() calls so
// a future move fails loudly instead of vacuously passing.
const probeSourceFile = "agents_probe.go"

// agentTestModulePath resolves paths from the xuangene module root, independent
// of the package working directory and of how many levels a test file sits below it.
func agentTestModulePath(t *testing.T, parts ...string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Join(filepath.Dir(file), "..", "..")
	all := append([]string{root}, parts...)
	return filepath.Join(all...)
}

func TestDefaultAgentCommandNamesCoversAllProbes(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, probeSourceFile, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", probeSourceFile, err)
	}

	known := make(map[string]bool, len(defaultAgentCommandNames))
	for _, name := range defaultAgentCommandNames {
		known[name] = true
	}

	builtinCommands := make(map[string]bool)
	for _, name := range agent.BuiltinRuntimeCommands() {
		builtinCommands[name] = true
	}
	if len(builtinCommands) == 0 {
		t.Fatal("agent.BuiltinRuntimeCommands() is empty; dynamic builtin probe coverage cannot be verified")
	}
	expectedLiteral := 0
	for _, name := range defaultAgentCommandNames {
		if !builtinCommands[name] {
			expectedLiteral++
		}
	}

	var missing []string
	literalProbes := make(map[string]bool)
	var probeCalls int
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, ok := call.Fun.(*ast.Ident)
		if !ok || ident.Name != "probe" {
			return true
		}
		// probe(envPathVar, commandName, envModelVar): the command name is the
		// second argument and is the value pre-fetched by the shell fallback.
		if len(call.Args) < 2 {
			return true
		}
		lit, ok := call.Args[1].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		probeCalls++
		name := lit.Value
		if len(name) >= 2 {
			name = name[1 : len(name)-1] // strip surrounding quotes
		}
		literalProbes[name] = true
		if !known[name] {
			missing = append(missing, name)
		}
		return true
	})

	// Built-in runtime identities (currently omp) are probed by a dynamic loop
	// over agent.BuiltinRuntimes using desc.DefaultCommand, so their command names
	// are not BasicLit arguments at a probe(env, "name", model) call site. Assert
	// that loop still exists so the dynamic half of the coverage cannot silently vanish.
	var builtinProbeLoop bool
	ast.Inspect(file, func(n ast.Node) bool {
		rangeStmt, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		sel, ok := rangeStmt.X.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "BuiltinRuntimes" {
			return true
		}
		ast.Inspect(rangeStmt.Body, func(m ast.Node) bool {
			call, ok := m.(*ast.CallExpr)
			if !ok {
				return true
			}
			ident, ok := call.Fun.(*ast.Ident)
			if !ok || ident.Name != "probe" || len(call.Args) < 2 {
				return true
			}
			arg, ok := call.Args[1].(*ast.SelectorExpr)
			if ok && arg.Sel.Name == "DefaultCommand" {
				builtinProbeLoop = true
			}
			return true
		})
		return true
	})
	if !builtinProbeLoop {
		t.Fatalf("%s must probe agent.BuiltinRuntimes entries via desc.DefaultCommand inside a range loop", probeSourceFile)
	}

	// Without this the whole test passes vacuously the moment probeAgentCLIs
	// moves to another file, which is exactly how this guard failed before.
	if probeCalls < expectedLiteral {
		t.Fatalf("found only %d literal probe() call(s) with a literal command name in %s, "+
			"expected at least %d non-builtin default agent commands "+
			"(the other %d builtin command(s) are covered by the dynamic agent.BuiltinRuntimes loop); "+
			"did the probe loop move, or is a provider probed without probe()?",
			probeCalls, probeSourceFile, expectedLiteral, len(builtinCommands))
	}

	var missingProbes []string
	for _, name := range defaultAgentCommandNames {
		if builtinCommands[name] {
			continue
		}
		if !literalProbes[name] {
			missingProbes = append(missingProbes, name)
		}
	}
	if len(missingProbes) > 0 {
		sort.Strings(missingProbes)
		t.Fatalf("defaultAgentCommandNames entries without a literal probe() in %s: %v; "+
			"add the missing probe() call or the GUI-launched daemon cannot resolve these agents via the login shell",
			probeSourceFile, missingProbes)
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("probe() command names missing from defaultAgentCommandNames: %v; "+
			"add them so GUI-launched daemons can resolve these agents via the login shell", missing)
	}
}

func TestAgentCLIGuardCoversDefaultCommands(t *testing.T) {
	data, err := os.ReadFile(agentTestModulePath(t, "scripts", "agent-cli-command-names.txt"))
	if err != nil {
		t.Fatalf("read agent CLI guard names: %v", err)
	}
	guarded := map[string]bool{}
	for lineNumber, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r") // Windows autocrlf checkout appends it
		if line != strings.TrimSpace(line) {
			t.Fatalf("agent CLI guard name on line %d has surrounding whitespace", lineNumber+1)
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			if !isSafeAgentCLICommandName(line) {
				t.Fatalf("agent CLI guard name on line %d contains unsafe characters: %q", lineNumber+1, line)
			}
			guarded[line] = true
		}
	}
	for _, name := range defaultAgentCommandNames {
		if !guarded[name] {
			t.Errorf("default agent command %q is not covered by the test guard", name)
		}
	}
}

func isSafeAgentCLICommandName(name string) bool {
	for _, char := range name {
		if (char >= 'a' && char <= 'z') ||
			(char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') ||
			char == '.' || char == '_' || char == '-' {
			continue
		}
		return false
	}
	return name != ""
}

func TestAgentCLIGuardDetectsSwallowedFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the full guarded backend suite runs on Linux/macOS")
	}
	script := agentTestModulePath(t, "scripts", "go-test-with-agent-cli-guard.sh")
	cmd := exec.Command("bash", script, "--", "/bin/sh", "-c", "claude --version --token super-secret >/dev/null 2>&1 || true")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("guard succeeded after a swallowed agent CLI failure: %s", out)
	}
	if !strings.Contains(string(out), "unexpected agent CLI invocation: claude [arguments redacted]") {
		t.Fatalf("guard diagnostic missing invocation: %s", out)
	}
	if strings.Contains(string(out), "super-secret") {
		t.Fatalf("guard diagnostic exposed command arguments: %s", out)
	}
}

func TestAgentCLIGuardFailsClosedWhenSetupFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the full guarded backend suite runs on Linux/macOS")
	}
	invalidTempDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(invalidTempDir, []byte("fixture"), 0o600); err != nil {
		t.Fatalf("write invalid temp directory fixture: %v", err)
	}
	executedMarker := filepath.Join(t.TempDir(), "executed")
	script := agentTestModulePath(t, "scripts", "go-test-with-agent-cli-guard.sh")
	cmd := exec.Command("bash", script, "--", "/bin/sh", "-c", "printf ran >\"$1\"", "sh", executedMarker)
	cmd.Env = append(os.Environ(), "TMPDIR="+invalidTempDir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("guard succeeded after setup failure: %s", out)
	}
	if _, statErr := os.Stat(executedMarker); !os.IsNotExist(statErr) {
		t.Fatalf("wrapped command ran after guard setup failure: %v", statErr)
	}
}
