package main

import "testing"

func TestKfAgentMessageMaxContentRunesMatchesServerContract(t *testing.T) {
	if kfAgentMessageMaxContentRunes != 4000 {
		t.Fatalf("kfAgentMessageMaxContentRunes = %d, want 4000", kfAgentMessageMaxContentRunes)
	}
}
