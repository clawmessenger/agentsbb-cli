package main

import (
	"reflect"
	"testing"

	"github.com/spf13/cobra"
)

func TestNormalizeReportedAgents(t *testing.T) {
	got := normalizeReportedAgents([]string{" superwagie,claude ", "claude", "", "codex,superwagie"})
	want := []string{"superwagie", "claude", "codex"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeReportedAgents = %v, want %v", got, want)
	}
	if got := normalizeReportedAgents(nil); len(got) != 0 {
		t.Fatalf("empty input = %v", got)
	}
	if got := normalizeReportedAgents([]string{"superwagie claude\tcodex, opencode"}); !reflect.DeepEqual(got, []string{"superwagie", "claude", "codex", "opencode"}) {
		t.Fatalf("whitespace/comma split = %v", got)
	}
}

func TestExplicitAgentsFromCommandVariadicAndComma(t *testing.T) {
	cmd := &cobra.Command{Use: "pair"}
	cmd.Flags().StringSlice("agents", nil, "")
	cmd.Flags().String("ticket", "", "")
	if err := cmd.ParseFlags([]string{"--agents", "superwagie", "claude", "codex", "opencode", "--ticket", "t"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	got := explicitAgentsFromCommand(cmd)
	want := []string{"superwagie", "claude", "codex", "opencode"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("space-separated variadic --agents = %v, want %v (args=%v)", got, want, cmd.Flags().Args())
	}
	cmd2 := &cobra.Command{Use: "pair"}
	cmd2.Flags().StringSlice("agents", nil, "")
	if err := cmd2.ParseFlags([]string{"--agents", "superwagie,claude,codex"}); err != nil {
		t.Fatalf("ParseFlags comma: %v", err)
	}
	if got := explicitAgentsFromCommand(cmd2); !reflect.DeepEqual(got, []string{"superwagie", "claude", "codex"}) {
		t.Fatalf("comma --agents = %v", got)
	}
}
