// Command agentsbb-rc-hub is the shared RongCloud sidecar hub (rc-hub protocol v1).
package main

import (
	"fmt"
	"os"
)

// version is overridden at release build time with -ldflags "-X main.version=...".
// It must print a bare semver so older clients can parse it.
var version = "0.0.0"

const usage = `usage:
  agentsbb-rc-hub serve --dir <account-dir> [--bridge-path <path>] [--idle-timeout 60s]
  agentsbb-rc-hub status --dir <account-dir> [--output json]
  agentsbb-rc-hub stop --dir <account-dir> | --all [--hub-dir <root>]
  agentsbb-rc-hub --version
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "--version", "version":
		fmt.Println(version)
	case "serve":
		os.Exit(runServe(os.Args[2:]))
	case "status":
		os.Exit(runStatus(os.Args[2:]))
	case "stop":
		os.Exit(runStop(os.Args[2:]))
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}
