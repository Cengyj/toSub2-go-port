package jobs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/protocol"
)

// Only the active attempt retains these comparisons. A different export
// timestamp, plan, formatting or account label does not issue a new grant.
type replenishMaterial struct {
	access, refresh [sha256.Size]byte
}

func readReplenishMaterial(data []byte) (replenishMaterial, bool) {
	var doc struct {
		Type     string           `json:"type"`
		Accounts []map[string]any `json:"accounts"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if authmaterial.ValidateUnambiguousJSON(data) != nil || decoder.Decode(&doc) != nil ||
		doc.Type != "sub2api-data" || len(doc.Accounts) != 1 {
		return replenishMaterial{}, false
	}
	// Use the same exact field names as the sender. Case-insensitive struct
	// matching can confuse an unrelated extension with a replacement token.
	credentials, _ := doc.Accounts[0]["credentials"].(map[string]any)
	access, _ := credentials["access_token"].(string)
	access = strings.TrimSpace(access)
	if access == "" {
		return replenishMaterial{}, false
	}
	material := replenishMaterial{access: sha256.Sum256([]byte(access))}
	refresh, ok := credentials["refresh_token"].(string)
	if !ok && credentials["refresh_token"] != nil {
		return replenishMaterial{}, false
	}
	if refresh = strings.TrimSpace(refresh); refresh != "" {
		material.refresh = sha256.Sum256([]byte(refresh))
	}
	return material, true
}

// Both ends must belong to the same worker even when the job ID is reused.
// Progress events between them may legitimately advance the display version.
func (m *Manager) replenishAttemptLocked(worker *Job) (*Job, *executionAttempt) {
	job, attempt := m.jobs[worker.ID], m.active[worker.ID]
	if attempt == nil || attempt.finalizing || !job.SameAccountAttempt(worker) || job.Email != worker.Email ||
		job.Automation != worker.Automation || job.OAuthResultID != worker.OAuthResultID {
		return nil, nil
	}
	return job, attempt
}

// BeginReplenishExport records the runner's validated pre-login export while
// it owns the OS account lease. Only an explicitly absent export is nil.
func (m *Manager) BeginReplenishExport(worker *Job, before []byte) error {
	if worker == nil || worker.Automation.Purpose != AutomaticPurposeReplenishAccount || worker.Operation != "relogin" {
		return ErrAutomaticChildInvalid
	}
	var previous replenishMaterial
	if before != nil {
		var ok bool
		previous, ok = readReplenishMaterial(before)
		if !ok {
			return ErrAutomaticChildInvalid
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	job, attempt := m.replenishAttemptLocked(worker)
	if job == nil || attempt.canceled() || attempt.replenishBefore != nil || job.AutomationResultSaved || before == nil && job.ResultSaved {
		return ErrAutomaticChildChanged
	}
	attempt.replenishBefore = &previous
	return nil
}

// The private receipt is scoped to this exact operation and file, so it
// cannot be copied onto another admission or reconstructed during recovery.
func (j *Job) replenishBinding(digest [sha256.Size]byte) string {
	input, err := json.Marshal([]any{j.ID, j.Email, j.Automation, j.OAuthResultID, j.LastOperationAt.UTC(), digest})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(input)
	return hex.EncodeToString(sum[:])
}

// UpdateReplenishResult records the original writer's receipt under the same
// lock as the saved flag. A boolean saved notification alone cannot bind a
// replacement file to the worker, even if the replacement is also fresh.
func (m *Manager) UpdateReplenishResult(worker *Job, receipt *protocol.ExportReceipt, prompt string) error {
	if worker == nil || worker.Automation.Purpose != AutomaticPurposeReplenishAccount || worker.Operation != "relogin" || receipt == nil {
		return ErrAutomaticChildInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	job, _ := m.replenishAttemptLocked(worker)
	if job == nil {
		return ErrAutomaticChildChanged
	}
	m.updateResultLocked(job.ID, true, prompt, receipt)
	return nil
}

func (m *Manager) bindReplenishExportLocked(j *Job, saved bool, receipt *protocol.ExportReceipt) {
	if !saved {
		j.replenishExportBinding = ""
		return
	}
	attempt := m.active[j.ID]
	if m.store == nil || attempt == nil || attempt.finalizing || attempt.canceled() ||
		attempt.replenishBefore == nil || j.AutomationResultSaved {
		return
	}
	// Consume the preflight once. A repeated saved notification must never
	// adopt a replacement file after an inconclusive first read.
	previous := attempt.replenishBefore
	attempt.replenishBefore = nil
	if receipt == nil {
		return
	}
	dir := filepath.Join(m.store.Root, j.ID)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	path := filepath.Join(dir, "sub2api-import-oauth.json")
	data, err := readPlanExport(path)
	if err != nil {
		return
	}
	digest := sha256.Sum256(data)
	if !receipt.Matches(OAuthGrantPath(m.store.Root, j), path, digest) {
		return
	}
	current, ok := readReplenishMaterial(data)
	if !ok || current.access == previous.access || current.refresh != [sha256.Size]byte{} && current.refresh == previous.refresh {
		return
	}
	j.replenishExportBinding = j.replenishBinding(digest)
}

// MatchesReplenishExport checks the digest already read by the query owner.
// A historical saved flag without this private receipt cannot authorize a send.
func (l *AccountQueryLease) MatchesReplenishExport(digest [sha256.Size]byte) bool {
	m := l.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if !l.validLocked() {
		return false
	}
	j := m.jobs[l.job.ID]
	return j.Automation.Purpose == AutomaticPurposeReplenishAccount && j.Automation == l.job.Automation &&
		j.OAuthResultID == l.job.OAuthResultID && j.AutomationResultSaved && j.ResultSaved && j.replenishExportBinding != "" &&
		j.replenishExportBinding == j.replenishBinding(digest)
}
