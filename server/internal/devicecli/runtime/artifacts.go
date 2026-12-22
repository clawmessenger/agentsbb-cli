package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/artifacts"
)

// UploadedArtifact is a file that already landed on the server. Mirrors
// UploadedArtifact in im.ts.
type UploadedArtifact struct {
	URL  string `json:"url"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`
}

func (d *Dispatcher) snapshotArtifacts() artifacts.WorkdirSnapshot {
	if d.deps.ArtifactDir == "" || d.deps.UploadArtifact == nil {
		return nil
	}
	return artifacts.SnapshotWorkdir(d.deps.ArtifactDir, artifacts.DefaultCollectOptions())
}

func (d *Dispatcher) collectArtifacts(ctx context.Context, snapshot artifacts.WorkdirSnapshot) []UploadedArtifact {
	dir := d.deps.ArtifactDir
	upload := d.deps.UploadArtifact
	if dir == "" || snapshot == nil || upload == nil {
		return nil
	}
	produced := artifacts.CollectProducedArtifacts(dir, snapshot, artifacts.DefaultCollectOptions())
	uploaded := make([]UploadedArtifact, 0, len(produced))
	for _, artifact := range produced {
		result, err := upload(ctx, artifact)
		if err != nil {
			d.logf("artifact upload failed (%s): %v", artifact.Name, err)
			continue
		}
		if result != nil {
			uploaded = append(uploaded, *result)
		}
	}
	if len(uploaded) > 0 {
		d.logf("artifacts: uploaded %d file(s) for this turn", len(uploaded))
	}
	return uploaded
}

func (d *Dispatcher) sendArtifactMessages(ctx context.Context, conversationType int, conversationID string, uploaded []UploadedArtifact) {
	if d.deps.SendStream == nil || len(uploaded) == 0 {
		return
	}
	for _, file := range uploaded {
		payload, _ := json.Marshal(map[string]interface{}{
			"msg_type":         "file_message",
			"protocol_version": 1,
			"node_id":          d.nodeID(),
			"file":             file,
		})
		if err := d.deps.SendStream(ctx, conversationType, conversationID, "file_message", string(payload)); err != nil {
			d.logf("artifact message send failed: %v", err)
		}
	}
}

func (d *Dispatcher) ensureVisibleReply(text string, uploaded []UploadedArtifact) string {
	if strings.TrimSpace(text) != "" {
		return text
	}
	if len(uploaded) > 0 {
		names := make([]string, 0, len(uploaded))
		for _, file := range uploaded {
			names = append(names, file.Name)
		}
		return fmt.Sprintf("已生成 %d 个文件：%s", len(uploaded), strings.Join(names, "、"))
	}
	return "（本轮没有产出内容）"
}
