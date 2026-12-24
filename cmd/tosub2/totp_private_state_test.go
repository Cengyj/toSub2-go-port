package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"testing"

	"tosub2-go-port/internal/privatestate"
)

// The deterministic key is deliberately test-only and protects exclusively
// temporary synthetic fixtures. It lets the abrupt-exit helper and its parent
// read the same synthetic journal in a separate test process.
type runnerSyntheticStateProtector struct{ key [32]byte }

func registerRunnerSyntheticProtection(t *testing.T, root string) {
	t.Helper()
	p := &runnerSyntheticStateProtector{key: sha256.Sum256([]byte("synthetic-runner-test-only:" + root))}
	if err := privatestate.Register(root, p); err != nil {
		t.Fatal(err)
	}
}

func (p *runnerSyntheticStateProtector) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(p.key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (p *runnerSyntheticStateProtector) SealContext(ctx context.Context, identity string, plaintext, aad []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	aead, err := p.aead()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return json.Marshal(aead.Seal(nonce, nonce, plaintext, append([]byte(identity+"\x00"), aad...)))
}

func (p *runnerSyntheticStateProtector) OpenContext(ctx context.Context, identity string, ciphertext, aad []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	aead, err := p.aead()
	if err != nil {
		return nil, err
	}
	var data []byte
	if json.Unmarshal(ciphertext, &data) != nil || len(data) < aead.NonceSize() {
		return nil, errors.New("invalid synthetic ciphertext")
	}
	return aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], append([]byte(identity+"\x00"), aad...))
}
