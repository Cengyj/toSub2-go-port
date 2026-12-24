package jobs

import (
	"bytes"
	"encoding/json"
	"hash/crc32"
	"reflect"
	"slices"

	"github.com/klauspost/compress/s2"

	"tosub2-go-port/internal/logging"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/store"
)

// metadataProjectionCache caches only the derivation of a record, never a
// commit. Every write still synchronously replaces and flushes the complete v2
// document. Comparing the entire source (including log tails and known-secret
// values) avoids a hand-maintained invalidation protocol across mutations.
// The cache is rebuilt from the retained records each time, so deletion cannot
// retain an unbounded archive of account or credential material in memory.
type metadataProjectionCache struct {
	current  map[string]metadataProjection
	previous map[string]metadataProjection
	compare  *Job // shared only by the sequential projection of one document, empty between rows
	// The owner list is reusable only after an independent complete read
	// of this file. begin always clears that proof, even on an identical save.
	ownersVerified *privatefile.Version
}

type metadataProjection struct {
	source         *Job
	secrets        []string
	value          map[string]any // retained only for trash, which is encoded as one array
	encoded        metadataBlock  // complete, indented, sanitized active record
	logs, messages []string
}

func (c metadataProjectionCache) begin(capacity int) metadataProjectionCache {
	return metadataProjectionCache{current: make(map[string]metadataProjection, capacity), previous: c.current, compare: new(Job)}
}

func (c metadataProjectionCache) job(job *Job) map[string]any {
	return c.project(job, false).value
}

// Store one representation per retained record. Moving into or out of trash
// changes its nesting, so rebuild that record from the same projection.
func (c metadataProjectionCache) encodedJob(job *Job) (metadataBlock, error) {
	p := c.project(job, true)
	if p.encoded.data != nil {
		return p.encoded, nil
	}
	raw, err := json.MarshalIndent(p.value, "    ", "  ")
	if err != nil {
		return metadataBlock{}, err
	}
	if int64(len(raw)) > MetadataJSONLimit {
		return metadataBlock{}, store.ErrJSONTooLarge
	}
	// Encode reserves as much space as the uncompressed input. Keep only
	// the compressed bytes, never the scratch buffer or a second full map.
	p.encoded = metadataBlock{bytes.Clone(s2.Encode(nil, raw)), len(raw), crc32.ChecksumIEEE(raw)}
	p.value = nil
	if job != nil {
		c.current[job.ID] = p
	}
	return p.encoded, nil
}

// Logs dominate a warm comparison. Let DeepEqual skip their backing
// arrays only after typed equality, preserving nil vs empty and checking
// every other field. Distinct diagnostic pointers or time locations still
// get value comparison. Only the by-value candidate is ever modified.
func (c metadataProjectionCache) sameSource(prior *Job, candidate Job) bool {
	if prior == nil || (prior.Logs == nil) != (candidate.Logs == nil) ||
		(prior.LogEntries == nil) != (candidate.LogEntries == nil) || !slices.Equal(prior.Logs, candidate.Logs) {
		return false
	}
	candidate.Logs = prior.Logs
	if slices.Equal(prior.LogEntries, candidate.LogEntries) {
		candidate.LogEntries = prior.LogEntries
	}
	// Passing a fresh Job to reflect would put it on the heap once per
	// account. The owner processes the rows serially under the manager
	// lock. Clear the comparison copy before returning either outcome.
	*c.compare = candidate
	equal := reflect.DeepEqual(prior, c.compare)
	*c.compare = Job{}
	return equal
}

func (c metadataProjectionCache) project(job *Job, encoded bool) metadataProjection {
	if job == nil {
		return metadataProjection{value: jobMetadata(nil)}
	}
	source := *job
	// These private fields affect projection only through known-secret
	// redaction. Cache the redaction set, not the mutable configuration map.
	source.Input = nil
	source.recoveryCleanup = nil
	source.MailAPIURL, source.TOTPSetupSecret, source.TOTPSetupURI = "", "", ""
	known := jobKnownSecrets(job)
	prior, exists := c.previous[job.ID]
	if exists && (prior.encoded.data != nil) == encoded && slices.Equal(prior.secrets, known) && c.sameSource(prior.source, source) {
		c.current[job.ID] = prior
		return prior
	}
	snapshot := cloneJob(&source)
	// Diagnostics carry a few pointer fields. Safe returns their detached
	// value. An invalid legacy diagnostic deliberately misses the cache until
	// it is replaced; it can never hide a change by sharing a pointer.
	for i, entry := range snapshot.LogEntries {
		if entry.Diagnostic != nil {
			snapshot.LogEntries[i].Diagnostic = entry.Diagnostic.Safe()
		}
	}
	// A new event changes UpdatedAt and misses the whole-record cache, but
	// already retained log text is unchanged. Reuse only exact text under the
	// same account identity and complete secret set. This bounded memo exists
	// only for this call; it cannot retain removed historical lines or secrets.
	reuseLogs := exists && prior.source != nil && prior.source.ID == job.ID && prior.source.Email == job.Email && slices.Equal(prior.secrets, known)
	logs := newMetadataLogProjection(prior, reuseLogs, known)
	value := jobMetadataWithLogProjection(job, logs.project)
	// jobMetadata preserves the private operation receipt binding outside its
	// public projection. Do not let future in-place receipt changes mutate the
	// cached document or its source snapshot.
	value["totp_intent_receipts"] = snapshot.TOTPIntentReceipts
	p := metadataProjection{source: snapshot, secrets: known, value: value}
	p.logs, _ = value["logs"].([]string)
	if entries, ok := value["log_entries"].([]LogEntry); ok {
		p.messages = make([]string, len(entries))
		for i := range entries {
			p.messages[i] = entries[i].Message
		}
	}
	c.current[job.ID] = p
	return p
}

const metadataLogProjectionEntries = 512
const metadataLogProjectionBytes = 128 << 10

type metadataLogProjection struct {
	values  map[string]string
	bytes   int
	secrets []string
}

func newMetadataLogProjection(prior metadataProjection, reuse bool, secrets []string) *metadataLogProjection {
	p := &metadataLogProjection{values: make(map[string]string), secrets: secrets}
	if !reuse {
		return p
	}
	if len(prior.logs) == len(prior.source.Logs) {
		for i, raw := range prior.source.Logs {
			p.remember(raw, prior.logs[i])
		}
	}
	if len(prior.messages) == len(prior.source.LogEntries) {
		for i, entry := range prior.source.LogEntries {
			p.remember(entry.Message, prior.messages[i])
		}
	}
	return p
}

func (p *metadataLogProjection) remember(text, redacted string) {
	if _, exists := p.values[text]; exists || len(p.values) >= metadataLogProjectionEntries || len(text)+len(redacted) > metadataLogProjectionBytes-p.bytes {
		return
	}
	p.values[text] = redacted
	p.bytes += len(text) + len(redacted)
}

func (p *metadataLogProjection) project(text string) string {
	if redacted, ok := p.values[text]; ok {
		return redacted
	}
	redacted := logging.RedactKnown(text, p.secrets...)
	p.remember(text, redacted)
	return redacted
}

func (c metadataProjectionCache) trash(entry *TrashEntry) map[string]any {
	records := make([]map[string]any, 0, len(entry.Jobs))
	for _, job := range entry.Jobs {
		records = append(records, c.job(job))
	}
	value := map[string]any{"id": entry.ID, "email": entry.Email, "deletedAt": entry.DeletedAt, "purgeStartedAt": entry.PurgeStartedAt, "state": entry.State, "lastError": entry.LastError, "jobs": records}
	if len(entry.directoryReview) != 0 {
		value["purgeDirectoryReview"] = entry.directoryReview
	}
	return value
}
