// Package credentials persists private account records as local JSON files.
package credentials

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"tosub2-go-port/internal/privatefile"
)

var ErrUnavailable = errors.New("credential storage unavailable")
var credentialAccess = make(chan struct{}, 1)

func lockCredentialStore(ctx context.Context) error {
	select {
	case credentialAccess <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func unlockCredentialStore() { <-credentialAccess }

type Credentials struct {
	PendingPassword     string `json:"pendingPassword,omitempty"`
	PendingTOTPSecret   string `json:"pendingTotpSecret,omitempty"`
	PendingTOTPURI      string `json:"pendingTotpUri,omitempty"`
	PendingTOTPFactorID string `json:"pendingTotpFactorId,omitempty"`
	Password            string `json:"password,omitempty"`
	TOTPSecret          string `json:"totpSecret,omitempty"`
	// TOTPFactorID binds this exact seed to its server-advertised factor. Older
	// vaults omit it and acquire a binding only from enrollment or verification.
	TOTPFactorID string `json:"totpFactorId,omitempty"`
	// TOTPResetPending quarantines the stored seed after a reset intent. The
	// saved seed remains recoverable but must not be used or exported.
	TOTPResetPending bool `json:"totpResetPending,omitempty"`
	// TOTPResetOperationID binds a pending or committed seed to its private journal.
	TOTPResetOperationID string            `json:"totpResetOperationId,omitempty"`
	ProxyURL             string            `json:"proxyUrl,omitempty"`
	MailAPIURL           string            `json:"mailApiUrl,omitempty"`
	MailMethod           string            `json:"mailMethod,omitempty"`
	MailBody             string            `json:"mailBody,omitempty"`
	MailHeaders          map[string]string `json:"mailHeaders,omitempty"`
}
type Store interface {
	Save(string, Credentials) error
	Load(string) (Credentials, error)
	Delete(string) error
}

// EqualReadback treats only the omitted empty JSON header map as equivalent.
// Compare complete records so future credential fields are checked as well.
func EqualReadback(a, b Credentials) bool {
	if len(a.MailHeaders) == 0 {
		a.MailHeaders = nil
	}
	if len(b.MailHeaders) == 0 {
		b.MailHeaders = nil
	}
	return reflect.DeepEqual(a, b)
}

type ContextStore interface {
	SaveContext(context.Context, string, Credentials) error
	LoadContext(context.Context, string) (Credentials, error)
	DeleteContext(context.Context, string) error
}

// SecureFileStore retains its API name; every record is ordinary JSON in a
// private file. The only configured storage location is Root.
type SecureFileStore struct{ Root string }

func NewSecureFileStore(root string) (*SecureFileStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("credential root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil || filepath.Dir(absolute) == absolute {
		return nil, errors.New("invalid credential root")
	}
	store := &SecureFileStore{Root: absolute}
	if _, err := store.credentialPath("root-check"); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *SecureFileStore) PlaintextStorage() bool { return s != nil }
func normalizedEmail(email string) string         { return strings.ToLower(strings.TrimSpace(email)) }
func credentialID(email string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(normalizedEmail(email))))
}
func (s *SecureFileStore) path(email string) string {
	return filepath.Join(s.Root, credentialID(email)+".cred")
}

func (s *SecureFileStore) credentialPath(email string) (string, error) {
	if s == nil || strings.TrimSpace(s.Root) == "" {
		return "", ErrUnavailable
	}
	root, err := filepath.Abs(s.Root)
	if err != nil || filepath.Dir(root) == root {
		return "", errors.New("invalid credential root")
	}
	info, err := os.Lstat(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return "", errors.New("credential root must be a real directory")
	}
	return filepath.Join(root, credentialID(email)+".cred"), nil
}

func (s *SecureFileStore) Save(email string, value Credentials) error {
	return s.SaveContext(context.Background(), email, value)
}
func (s *SecureFileStore) Load(email string) (Credentials, error) {
	return s.LoadContext(context.Background(), email)
}
func (s *SecureFileStore) Delete(email string) error {
	return s.DeleteContext(context.Background(), email)
}

func boundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, 15*time.Second)
}

func (s *SecureFileStore) SaveContext(ctx context.Context, email string, value Credentials) error {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if normalizedEmail(email) == "" {
		return errors.New("credential email is required")
	}
	if err := lockCredentialStore(ctx); err != nil {
		return err
	}
	defer unlockCredentialStore()
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := s.credentialPath(email)
	if err != nil {
		return err
	}
	if _, err := readPlainCredentials(ctx, path, email); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("existing credentials cannot be read; original file preserved")
	}
	raw, err := json.MarshalIndent(plaintextCredentials{Version: 1, Type: plaintextCredentialType, Identity: credentialID(email), Credentials: value}, "", "  ")
	if err != nil {
		return errors.New("invalid credentials")
	}
	defer clear(raw)
	if len(raw)+1 > maxCredentialBytes {
		return errors.New("credential record exceeds maximum size")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := privatefile.EnsureDir(filepath.Dir(path)); err != nil {
		return err
	}
	return privatefile.Write(ctx, path, append(raw, '\n'))
}

func (s *SecureFileStore) LoadContext(ctx context.Context, email string) (Credentials, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if normalizedEmail(email) == "" {
		return Credentials{}, errors.New("credential email is required")
	}
	if err := lockCredentialStore(ctx); err != nil {
		return Credentials{}, err
	}
	defer unlockCredentialStore()
	if err := ctx.Err(); err != nil {
		return Credentials{}, err
	}
	path, err := s.credentialPath(email)
	if err != nil {
		return Credentials{}, err
	}
	value, err := readPlainCredentials(ctx, path, email)
	if err := ctx.Err(); err != nil {
		return Credentials{}, err
	}
	return value, err
}

func (s *SecureFileStore) DeleteContext(ctx context.Context, email string) error {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	if normalizedEmail(email) == "" {
		return errors.New("credential email is required")
	}
	if err := lockCredentialStore(ctx); err != nil {
		return err
	}
	defer unlockCredentialStore()
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := s.credentialPath(email)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	} else if err == nil && !info.Mode().IsRegular() {
		return errors.New("credential file must be a regular file")
	}
	return privatefile.Remove(ctx, path)
}
