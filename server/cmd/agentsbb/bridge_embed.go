//go:build agentsbb_embed_bridge

package main

import (
	_ "embed"

	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/rongcloudbridge"
)

// The release pipeline copies the platform's agentsbb-rongcloud-bridge binary
// here before running `go build -tags agentsbb_embed_bridge`.
//
//go:embed bridgeblobs/agentsbb-rongcloud-bridge.bin
var embeddedBridgeData []byte

var embeddedBridgeVersion = version

func init() {
	// RegisterEmbedded extracts lazily on first Start via the normal resolver.
	rongcloudbridge.RegisterEmbedded(embeddedBridgeData, embeddedBridgeVersion)
}
