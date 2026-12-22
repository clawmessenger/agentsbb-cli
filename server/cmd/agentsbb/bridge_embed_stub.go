//go:build !agentsbb_embed_bridge

package main

// Non-embedded builds resolve the sidecar from AGENTSBB_RONGCLOUD_BRIDGE, a
// sibling executable, or PATH exactly as before.
