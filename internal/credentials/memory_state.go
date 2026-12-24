package credentials

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
)

type memoryStateEnvelope struct {
	Version int    `json:"version"`
	Type    string `json:"type"`
	Nonce   []byte `json:"nonce"`
	Data    []byte `json:"data"`
}

func memoryStateAAD(identity string, aad []byte) []byte {
	encoded, _ := json.Marshal(struct {
		Type     string `json:"type"`
		Identity string `json:"identity"`
		AAD      []byte `json:"aad"`
	}{"tosub2-private-state-v1", normalizedEmail(identity), aad})
	return encoded
}

func memoryStateGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealMemoryState(key []byte, identity string, plain, aad []byte, envelope memoryStateEnvelope) ([]byte, error) {
	gcm, err := memoryStateGCM(key)
	if err != nil {
		return nil, err
	}
	envelope.Version = 1
	envelope.Nonce = make([]byte, gcm.NonceSize())
	if _, err := rand.Read(envelope.Nonce); err != nil {
		return nil, err
	}
	envelope.Data = gcm.Seal(nil, envelope.Nonce, plain, memoryStateAAD(identity, aad))
	return json.Marshal(envelope)
}

func openMemoryState(key []byte, identity string, envelope memoryStateEnvelope, aad []byte) ([]byte, error) {
	gcm, err := memoryStateGCM(key)
	if err != nil || len(envelope.Nonce) != 12 {
		return nil, errors.New("invalid memory state encryption")
	}
	plain, err := gcm.Open(nil, envelope.Nonce, envelope.Data, memoryStateAAD(identity, aad))
	if err != nil {
		return nil, errors.New("memory state authentication failed")
	}
	return plain, nil
}

// MemoryStateProtector is an ephemeral protector for tests and process-local
// buffers. Its random key is lost at exit and is never stored by the file store.
type MemoryStateProtector struct{ key [32]byte }

func NewMemoryStateProtector() (*MemoryStateProtector, error) {
	p := &MemoryStateProtector{}
	_, err := rand.Read(p.key[:])
	return p, err
}

func (p *MemoryStateProtector) SealContext(ctx context.Context, identity string, plaintext, aad []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return sealMemoryState(p.key[:], identity, plaintext, aad, memoryStateEnvelope{Type: "memory-test+aes-256-gcm"})
}

func (p *MemoryStateProtector) OpenContext(ctx context.Context, identity string, ciphertext, aad []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var envelope memoryStateEnvelope
	if json.Unmarshal(ciphertext, &envelope) != nil || envelope.Version != 1 || envelope.Type != "memory-test+aes-256-gcm" {
		return nil, errors.New("invalid memory recovery state envelope")
	}
	return openMemoryState(p.key[:], identity, envelope, aad)
}
