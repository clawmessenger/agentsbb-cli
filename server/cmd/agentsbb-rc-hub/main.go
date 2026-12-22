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
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) < 1 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "--version", "version":
		fmt.Println(version)
		return 0
	case "serve":
		return runServe(args[1:])
	case "status":
		return runStatus(args[1:])
	case "stop":
		return runStop(args[1:])
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
}
