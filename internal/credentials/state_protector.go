package credentials

import (
	"context"
	"errors"
)

// StateProtector encodes private operation evidence. The production file store
// uses readable JSON and checks the supplied identity and operation binding.
type StateProtector interface {
	SealContext(context.Context, string, []byte, []byte) ([]byte, error)
	OpenContext(context.Context, string, []byte, []byte) ([]byte, error)
}

func (s *SecureFileStore) SealContext(ctx context.Context, identity string, plaintext, aad []byte) ([]byte, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if normalizedEmail(identity) == "" {
		return nil, errors.New("private state identity is required")
	}
	encoded, err := sealPlainState(identity, plaintext, aad)
	if err := ctx.Err(); err != nil {
		clear(encoded)
		return nil, err
	}
	return encoded, err
}

func (s *SecureFileStore) OpenContext(ctx context.Context, identity string, encoded, aad []byte) ([]byte, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if normalizedEmail(identity) == "" {
		return nil, errors.New("private state identity is required")
	}
	plaintext, err := openPlainState(identity, encoded, aad)
	if err := ctx.Err(); err != nil {
		clear(plaintext)
		return nil, err
	}
	return plaintext, err
}
