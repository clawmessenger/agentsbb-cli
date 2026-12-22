package stores

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPerNodeStatePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AGENTSBB_HOME", home)

	if got := DefaultUserModelsPath(""); got != filepath.Join(home, "user-models.json") {
		t.Fatalf("unsuffixed user models = %q", got)
	}
	if got := DefaultUserModelsPath("rc_node/abc def"); got != filepath.Join(home, "user-models-rc_node_abc_def.json") {
		t.Fatalf("sanitised user models = %q", got)
	}
	for name, got := range map[string]string{
		"default-model": DefaultAgentDefaultModelPath("node-1"),
		"sessions":      DefaultAgentSessionsPath("node-1"),
		"processed":     DefaultProcessedUIDsPath("node-1"),
		"answered":      DefaultAnsweredTurnsPath("node-1"),
	} {
		if !strings.Contains(filepath.Base(got), "node-1.json") {
			t.Fatalf("%s path = %q", name, got)
		}
	}
	if got := DefaultAgentSessionsPath("../../etc"); !strings.HasPrefix(got, home) {
		t.Fatalf("path escaped home: %q", got)
	}
}
