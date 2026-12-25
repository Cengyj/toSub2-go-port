//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func linuxPersistenceConfig(t *testing.T, base string) config.Config {
	t.Helper()
	root := t.TempDir()
	cfg := sessionAuditConfig(filepath.Join(root, "data"), base)
	return cfg
}

// Use the production factory rather than injecting a vault or setting its
// durable flag. This catches the Linux constructor's former memory fallback.
func linuxPersistenceManager(t *testing.T, cfg config.Config) (*jobs.Manager, jobs.Runner) {
	t.Helper()
	st, err := store.New(cfg.OutputRoot)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := jobs.NewManager(t.Context(), 1, st, logger)
	configureAccountOperationLease(cfg, m)
	runner, err := makeJobRunner(cfg, m, logger)
	if err != nil {
		t.Fatal("construct production runner:", err)
	}
	m.SetRunner(runner)
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	return m, runner
}

func linuxPersistenceVault(t *testing.T, cfg config.Config) *credentials.SecureFileStore {
	t.Helper()
	vault, err := credentials.NewSecureFileStore(filepath.Join(cfg.OutputRoot, "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	return vault
}

func linuxPersistencePlainJournal(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var envelope struct {
		Format  string          `json:"private_state"`
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Format != privatestate.Format || len(envelope.Payload) == 0 {
		return errors.New("TOTP journal is missing its plaintext state payload")
	}
	if !bytes.Contains(envelope.Payload, []byte(sessionAuditNew)) || bytes.Contains(raw, []byte(`"ciphertext"`)) {
		return errors.New("TOTP journal did not save the pending factor as readable JSON")
	}
	if bytes.Contains(raw, []byte(sessionAuditCookie)) {
		return errors.New("TOTP journal persisted an authentication session Cookie")
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		return errors.New("TOTP journal permissions allow another user to read it")
	}
	return nil
}

func linuxPersistenceChild(t *testing.T, cfg config.Config, mode string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLinuxPersistenceProcessHelper$", "-test.timeout=25s")
	child.Env = append(os.Environ(), "TOSUB2_LINUX_PERSISTENCE_HELPER="+mode,
		"TOSUB2_LINUX_PERSISTENCE_ROOT="+cfg.OutputRoot, "TOSUB2_LINUX_PERSISTENCE_BASE="+cfg.ChatGPTBase)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("fresh process %s failed: %v\n%s", mode, err, output)
	}
}

func TestLinuxPersistenceProductionTOTP(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	for _, operation := range []string{"reset-2fa", "setup-2fa"} {
		t.Run(operation, func(t *testing.T) {
			factor := "old-factor"
			if operation == "setup-2fa" {
				factor = ""
			}
			remote := &sessionAuditRemote{t: t, sessionValid: true, factor: factor}
			var cfg config.Config
			var vault *credentials.SecureFileStore
			var persistedActivation atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/backend-api/accounts/mfa/user/activate_enrollment" {
					pending, err := vault.Load(sessionAuditEmail)
					if err != nil || pending.PendingTOTPSecret != sessionAuditNew {
						t.Error("activation preceded durable pending credential readback")
					} else if err := linuxPersistencePlainJournal(filepath.Join(cfg.OutputRoot, sessionAuditJobID, "totp-setup-result.json")); err != nil {
						t.Error(err)
					} else {
						persistedActivation.Store(true)
					}
				}
				remote.serveHTTP(w, r)
			}))
			defer server.Close()
			cfg = linuxPersistenceConfig(t, server.URL)
			m, _ := linuxPersistenceManager(t, cfg)
			vault = linuxPersistenceVault(t, cfg)
			sessionAuditImport(t, cfg, m)
			if _, err := m.QueueOperation(sessionAuditJobID, operation, nil); err != nil {
				t.Fatal(err)
			}
			m.Start()
			if err := sessionAuditWait(t, m); err != nil {
				t.Fatal("production Linux TOTP operation failed:", err)
			}
			if !persistedActivation.Load() {
				t.Fatal("activation never observed durable plaintext recovery material")
			}
			state := remote.snapshot()
			wantDisable := 0
			if operation == "reset-2fa" {
				wantDisable = 1
				sessionAuditAssertCommitted(t, cfg, m, vault, remote)
			}
			if state.disableCalls != wantDisable || state.enrollCalls != 1 || state.activateCalls != 1 || state.loginRequests != 1 {
				t.Fatal("unexpected authentication or repeated remote mutation", state)
			}
			if err := m.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			linuxPersistenceChild(t, cfg, "verify-"+operation)
			if remote.snapshot() != state {
				t.Fatal("restarting the manager repeated a remote operation")
			}
		})
	}
}

func TestLinuxPersistenceLocalCompletionAfterProcessRestart(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "local completion must not contact this endpoint", http.StatusInternalServerError)
	}))
	defer server.Close()
	cfg := linuxPersistenceConfig(t, server.URL)
	m, _ := linuxPersistenceManager(t, cfg)
	vault := linuxPersistenceVault(t, cfg)
	job := sessionAuditPrepare(t, cfg, m)
	const operation = "linux-completion-operation"
	runnerResetIntentJournal(t, cfg.OutputRoot, job.ID, job.Email, operation)
	intentPath := filepath.Join(cfg.OutputRoot, job.ID, "totp-setup-result.json")
	intent, err := protocol.ReadTOTPResetJournal(intentPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatestate.WriteJSON(t.Context(), intentPath, "totp-reset", job.Email, operation, intent); err != nil {
		t.Fatal(err)
	}
	if err := m.BeginTOTPReset(t.Context(), job.ID, operation); err != nil {
		t.Fatal(err)
	}
	path := runnerCompletionJournal(t, cfg.OutputRoot, job.ID, job.Email, operation, sessionAuditNew, "not_requested")
	journal, err := protocol.ReadTOTPResetJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	journal["credential_persisted"], journal["reset_totp_phase"] = false, "activation_verified"
	if err := privatestate.WriteJSON(t.Context(), path, "totp-reset", job.Email, operation, journal); err != nil {
		t.Fatal(err)
	}
	pending, err := vault.Load(job.Email)
	if err != nil {
		t.Fatal(err)
	}
	pending.PendingTOTPSecret, pending.PendingTOTPFactorID = sessionAuditNew, runnerCompletionFactor
	if err := vault.Save(job.Email, pending); err != nil {
		t.Fatal(err)
	}
	if err := linuxPersistencePlainJournal(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	linuxPersistenceChild(t, cfg, "complete")
	linuxPersistenceChild(t, cfg, "verify-reset-2fa")
	if requests.Load() != 0 {
		t.Fatal("local completion or restore contacted the remote service")
	}
}

func TestLinuxPersistenceSetupAlreadyEnabledPreservesFactor(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	remote := &sessionAuditRemote{t: t, sessionValid: true, factor: "old-factor"}
	server := httptest.NewServer(http.HandlerFunc(remote.serveHTTP))
	defer server.Close()
	cfg := linuxPersistenceConfig(t, server.URL)
	m, _ := linuxPersistenceManager(t, cfg)
	sessionAuditImport(t, cfg, m)
	if _, err := m.QueueOperation(sessionAuditJobID, "setup-2fa", nil); err != nil {
		t.Fatal(err)
	}
	m.Start()
	if err := sessionAuditWait(t, m); err != nil {
		t.Fatal("already-enabled setup could not save its private result:", err)
	}
	saved, err := linuxPersistenceVault(t, cfg).Load(sessionAuditEmail)
	if err != nil || saved.TOTPSecret != sessionAuditOld || saved.PendingTOTPSecret != "" || saved.TOTPResetPending {
		t.Fatal("already-enabled setup changed existing credentials", err)
	}
	state := remote.snapshot()
	if state.factor != "old-factor" || state.disableCalls != 0 || state.enrollCalls != 0 || state.activateCalls != 0 || state.loginRequests != 1 {
		t.Fatal("already-enabled setup changed the remote factor", state)
	}
}

// A child process inherits only private file paths and normal environment,
// never an in-memory credential record or live authentication session.
func TestLinuxPersistenceProcessHelper(t *testing.T) {
	mode := os.Getenv("TOSUB2_LINUX_PERSISTENCE_HELPER")
	if mode == "" {
		return
	}
	root, base := os.Getenv("TOSUB2_LINUX_PERSISTENCE_ROOT"), os.Getenv("TOSUB2_LINUX_PERSISTENCE_BASE")
	if root == "" || base == "" || mode != "complete" && mode != "verify-reset-2fa" && mode != "verify-setup-2fa" {
		t.Fatal("invalid isolated process fixture")
	}
	cfg := sessionAuditConfig(root, base)
	// Confirm restore and local completion never construct an authentication
	// transport even when its configuration would be invalid.
	cfg.TLSProfile = "invalid-for-local-completion"
	m, _ := linuxPersistenceManager(t, cfg)
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal("restore private operation evidence:", err)
	}
	vault := linuxPersistenceVault(t, cfg)
	if mode == "complete" {
		pending, err := vault.Load(sessionAuditEmail)
		job, ok := m.Get(sessionAuditJobID)
		if err != nil || !ok || !pending.TOTPResetPending || pending.PendingTOTPSecret != sessionAuditNew || pending.TOTPSecret != sessionAuditOld || !job.TOTPRecoveryPending {
			t.Fatal("fresh process did not retain pending activated credentials")
		}
		if _, err := m.QueueOperation(sessionAuditJobID, "complete-2fa", nil); err != nil {
			t.Fatal("queue explicit local completion:", err)
		}
		m.Start()
		if err := sessionAuditWait(t, m); err != nil {
			t.Fatal("complete private recovery in a fresh process:", err)
		}
	}
	saved, err := vault.Load(sessionAuditEmail)
	job, ok := m.Get(sessionAuditJobID)
	if err != nil || !ok || saved.TOTPSecret != sessionAuditNew || saved.PendingTOTPSecret != "" || saved.PendingTOTPURI != "" || saved.TOTPResetPending || !job.HasTOTPKey || job.TOTPRecoveryPending {
		t.Fatal("persisted factor was not available after process restart")
	}
	if mode != "verify-setup-2fa" {
		path := filepath.Join(root, sessionAuditJobID, "totp-setup-result.json")
		journal, err := protocol.ReadTOTPResetCompletion(path, sessionAuditEmail)
		if err != nil || !job.TOTPResetCommitted || journal["credential_persisted"] != true || journal["operation_id"] != saved.TOTPResetOperationID {
			t.Fatal("fresh process lost durable completion evidence", err)
		}
		if err := linuxPersistencePlainJournal(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLinuxPersistenceStoresCredentialsInIsolatedFiles(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	cfg := sessionAuditConfig(t.TempDir(), server.URL)
	m, _ := linuxPersistenceManager(t, cfg)
	sessionAuditImport(t, cfg, m)
	// A second factory must read the private file rather than the first
	// manager's in-memory credential cache.
	saved, err := linuxPersistenceVault(t, cfg).Load(sessionAuditEmail)
	if err != nil || saved.Password != "synthetic-password" || saved.TOTPSecret != sessionAuditOld {
		t.Fatal("fresh file store could not read the persisted credentials", err)
	}
	if requests.Load() != 0 {
		t.Fatal("runner initialization or import contacted the authentication service")
	}
}

func TestLinuxPersistenceConsoleStartsWithIsolatedFiles(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := sessionAuditConfig(t.TempDir(), server.URL)
	cfg.Host, cfg.Port = "127.0.0.1", port
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var ready bool
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err = runConsole(ctx, cfg, logger, func() {
		ready = true
		cancel()
	})
	if err != nil || !ready {
		t.Fatal("empty console could not start with its private file root", err)
	}
	if requests.Load() != 0 {
		t.Fatal("empty console startup contacted the authentication service")
	}
	listener, err = net.Listen("tcp", cfg.Addr())
	if err != nil {
		t.Fatal("console shutdown retained its listener:", err)
	}
	_ = listener.Close()
}
