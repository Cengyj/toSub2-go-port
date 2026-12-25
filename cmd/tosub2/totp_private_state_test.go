package main

import (
	"testing"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatestate"
)

// Use the same private JSON files as the console, including when an abrupt
// exit leaves a journal for a different test process to finish reading.
func registerRunnerSyntheticProtection(t *testing.T, root string) *credentials.SecureFileStore {
	t.Helper()
	if err := privatestate.Require(root); err != nil {
		t.Fatal(err)
	}
	vault := lifecycleVault(t, config.Config{OutputRoot: root})
	if err := privatestate.Register(root, vault); err != nil {
		t.Fatal(err)
	}
	return vault
}
