package main

import (
	"strings"
	"testing"
)

func TestKfRemoveMarkedRcBlockUnix(t *testing.T) {
	content := "# existing\n# Added by Xuangene CLI installer\nexport PATH=\"/opt/bin:$PATH\"\n# trailing\n"
	got := kfRemoveMarkedRcBlock(content)
	if strings.Contains(got, "Added by Xuangene CLI installer") {
		t.Fatalf("marker not removed:\n%s", got)
	}
	if !strings.Contains(got, "# existing") || !strings.Contains(got, "# trailing") {
		t.Fatalf("unrelated lines removed:\n%s", got)
	}
}

func TestKfRemoveMarkedRcBlockUnixIdempotent(t *testing.T) {
	content := "# existing\n# trailing\n"
	got := kfRemoveMarkedRcBlock(content)
	if got != content {
		t.Fatalf("idempotent remove changed content:\n%s", got)
	}
}
