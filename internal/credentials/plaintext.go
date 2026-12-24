package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"tosub2-go-port/internal/privatefile"
)

const plaintextCredentialType = "plaintext-credentials-v1"
const plaintextStateType = "plaintext-state-v1"
const maxCredentialBytes = 16 << 20

type plaintextCredentials struct {
	Version     int         `json:"version"`
	Type        string      `json:"type"`
	Identity    string      `json:"identity"`
	Credentials Credentials `json:"credentials"`
}

// Binding catches accidental record or path substitution. It is ordinary JSON
// and relies on the private file's access permissions.
type plaintextState struct {
	Version  int             `json:"version"`
	Type     string          `json:"type"`
	Identity string          `json:"identity"`
	Binding  string          `json:"binding"`
	Payload  json.RawMessage `json:"payload"`
}

func readPlainCredentials(ctx context.Context, path, email string) (Credentials, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Credentials{}, err
	}
	if !info.Mode().IsRegular() {
		return Credentials{}, errors.New("credential file must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return Credentials{}, errors.New("credential file could not be opened")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return Credentials{}, errors.New("credential file changed during read")
	}
	if err := privatefile.Verify(file); err != nil {
		return Credentials{}, errors.New("credential file must be private")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxCredentialBytes+1))
	defer clear(raw)
	if err != nil || len(raw) > maxCredentialBytes {
		return Credentials{}, errors.New("credential file is too large or unreadable")
	}
	if err := ctx.Err(); err != nil {
		return Credentials{}, err
	}
	var record struct {
		Version     int          `json:"version"`
		Type        string       `json:"type"`
		Identity    string       `json:"identity"`
		Credentials *Credentials `json:"credentials"`
	}
	if json.Unmarshal(raw, &record) != nil || record.Version != 1 || record.Type != plaintextCredentialType || record.Identity != credentialID(email) || record.Credentials == nil {
		return Credentials{}, errors.New("unsupported or invalid plaintext credential record")
	}
	if err := ctx.Err(); err != nil {
		return Credentials{}, err
	}
	return *record.Credentials, nil
}

func sealPlainState(identity string, plain, aad []byte) ([]byte, error) {
	if !json.Valid(plain) {
		return nil, errors.New("private state must contain JSON")
	}
	return json.Marshal(plaintextState{Version: 1, Type: plaintextStateType, Identity: normalizedEmail(identity), Binding: string(aad), Payload: plain})
}

func openPlainState(identity string, encoded, aad []byte) ([]byte, error) {
	var record plaintextState
	if json.Unmarshal(encoded, &record) != nil || record.Version != 1 || record.Type != plaintextStateType || record.Identity != normalizedEmail(identity) || record.Binding != string(aad) || len(record.Payload) == 0 || !json.Valid(record.Payload) {
		return nil, errors.New("unsupported or invalid plaintext state binding")
	}
	return append([]byte(nil), record.Payload...), nil
}
