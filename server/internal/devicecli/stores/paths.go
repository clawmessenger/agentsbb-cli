// Package stores holds the per-node JSON state files used by the agent run
// loop: user model preferences, device default model, resumable agent
// sessions, answered turns, and processed RongCloud message UIDs.
package stores

import (
	"os"
	"path/filepath"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

func sanitizeNodeSuffix(nodeID string) string {
	if nodeID == "" {
		return ""
	}
	out := make([]rune, 0, len(nodeID))
	for _, r := range nodeID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-' {
			out = append(out, r)
		} else {
			out = append(out, '_')
		}
	}
	return "-" + string(out)
}

func nodeStatePath(base, nodeID string) string {
	return filepath.Join(state.StateHome(), base+sanitizeNodeSuffix(nodeID)+".json")
}

func DefaultUserModelsPath(nodeID string) string {
	return nodeStatePath("user-models", nodeID)
}

func DefaultAgentDefaultModelPath(nodeID string) string {
	return nodeStatePath("agent-default-model", nodeID)
}

func DefaultAgentSessionsPath(nodeID string) string {
	return nodeStatePath("agent-sessions", nodeID)
}

func DefaultProcessedUIDsPath(nodeID string) string {
	return nodeStatePath("processed-uids", nodeID)
}

func DefaultAnsweredTurnsPath(nodeID string) string {
	return nodeStatePath("answered-turns", nodeID)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
