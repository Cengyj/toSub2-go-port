package config

import (
	"strings"
	"testing"
)

func TestRemovedEncryptedCredentialImportFlagsAreRejected(t *testing.T) {
	for _, flag := range []string{"--import-legacy-credentials=private-source", "--credential-emails-file=private-selection"} {
		if _, err := Parse([]string{flag}); err == nil || strings.Contains(err.Error(), "private-") {
			t.Fatal("removed storage flag was accepted or disclosed its value")
		}
	}
}
