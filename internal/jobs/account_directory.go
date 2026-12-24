package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
)

// Account IDs also name private directories directly below the data root.
// Other identifiers (trash groups, cycles and receipts) do not own paths there.
// Reserve the shared names even before a service creates its storage. Match
// case and trailing-dot aliases on filesystems that fold them.
func safeAccountID(id string) bool {
	if !safeID(id) || !filepath.IsLocal(id) {
		return false
	}
	switch strings.ToLower(strings.TrimRight(id, ".")) {
	case "credentials", "account-insights", "account-quality", "console-settings",
		"credential-inventory", "inventory-control-v1", "pool-children-v1", "pool-pipeline-v1",
		"job-meta.json", "maintenance.json", "recycle-bin-settings.json",
		"pool-monitor.json", "sub2api-monitor.json", "cpa-settings.json":
		return false
	}
	return true
}

type accountDirectory struct {
	// Only scalar record identity follows a discovered history into the
	// purge tombstone. Never retain the directory's decoded private data.
	createdAt     time.Time
	archiveOrigin *time.Time
	id, email     string
	info          os.FileInfo
	identified    bool
	marker        string
	otherFiles    bool
	// A retained directory without owner metadata can instead be tied to
	// its archived log or legacy purge marker. Recheck after external hooks.
	verify        func() error
	verifyArchive func() error
}

func (d accountDirectory) history() *Job {
	return &Job{ID: d.id, Email: d.email, CreatedAt: d.createdAt, logArchiveOrigin: d.archiveOrigin}
}

// Probe the already published aggregate instead of writing a test file or
// assuming all volumes on the same operating system have the same behavior.
// Before the first publication there are no stored names to disambiguate.
func (m *Manager) foldsAccountNames() bool {
	if m.store == nil {
		return false
	}
	alternate, err := os.Lstat(m.store.Path("JOB-META.JSON"))
	if err != nil {
		return false
	}
	original, err := os.Lstat(m.store.Path("job-meta.json"))
	return err == nil && os.SameFile(original, alternate)
}

func accountPathName(id string) string {
	if runtime.GOOS == "windows" {
		return strings.TrimRight(id, ".")
	}
	return id
}

// This check is for a new name, not an ordinary lookup. Only inspect the
// filesystem when a different spelling could name a currently owned path.
func (m *Manager) accountAliasLocked(id string) bool {
	if id == "" || m.store == nil {
		return false
	}
	name := accountPathName(id)
	alias := func(other string) bool {
		candidate := accountPathName(other)
		return id != other && (name == candidate || strings.EqualFold(name, candidate) && m.foldsAccountNames())
	}
	for other := range m.jobs {
		if alias(other) {
			return true
		}
	}
	for _, entry := range m.trash {
		for _, job := range entry.Jobs {
			if alias(job.ID) {
				return true
			}
		}
	}
	return false
}

func (m *Manager) accountPathKey() (key func(string) string, aliases bool) {
	if m.foldsAccountNames() {
		return func(id string) string { return strings.ToLower(accountPathName(id)) }, true
	}
	return accountPathName, runtime.GOOS == "windows"
}

// Validate saved owners in one pass before startup can publish or consume
// any records. An existing directory may have a different on-disk spelling.
func (m *Manager) recordedDirectories(records map[string]*Job, retained map[string]bool) (func(string) bool, error) {
	key, aliases := m.accountPathKey()
	if !aliases {
		return func(string) bool { return false }, nil
	}
	owners := make(map[string]string, len(records)+len(retained))
	alias := func(id string) bool {
		owner := owners[key(id)]
		return owner != "" && owner != id
	}
	for id := range records {
		if alias(id) {
			return nil, ErrTrashConflict
		}
		owners[key(id)] = id
	}
	for id := range retained {
		if alias(id) {
			return nil, ErrTrashConflict
		}
		owners[key(id)] = id
	}
	return alias, nil
}

// A missing directory is valid for an import or a partially completed purge.
// An ordinary file or link is never a private job directory. Root and path
// errors must not expose local names in a public error or persisted receipt.
func (m *Manager) accountDirectoryInfo(id string) (os.FileInfo, error) {
	if !safeAccountID(id) {
		return nil, ErrTrashConflict
	}
	if m.store == nil {
		return nil, nil
	}
	root, err := os.Lstat(m.store.Root)
	if err != nil || !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return nil, TrashCleanupFailure(ErrTrashInspection, err)
	}
	info, err := os.Lstat(filepath.Join(m.store.Root, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, TrashCleanupFailure(ErrTrashInspection, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrTrashConflict
	}
	return info, nil
}

// CLI stores a v2 aggregate in its own directory. Its rows are evidence for
// every owner, but only one active row with the directory ID and no retained
// history proves exclusive ownership. A top-level identity belongs to the
// older single-record format and must not be hidden by an aggregate.
func decodeDirectoryOwners(ctx context.Context, id string, data []byte) ([]*Job, bool, error) {
	var doc recoveryDocument
	if json.Unmarshal(data, &doc) != nil {
		return nil, false, ErrTrashConflict
	}
	if doc["jobs"] == nil && doc["trash"] == nil {
		// recoveryDocument already checked duplicate fields.
		job, ok := decodeJobRecord(data, id, false)
		if !ok {
			return nil, false, ErrTrashConflict
		}
		return []*Job{job}, true, nil
	}
	for k := range doc {
		if key := metadataKey(k); key == "email" || key == "id" {
			return nil, false, ErrTrashConflict
		}
	}
	rows, err := decodeRetainedMetadata(ctx, doc)
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		return rows, false, err
	}
	var trash []json.RawMessage
	exclusive := json.Unmarshal(doc["trash"], &trash) == nil && len(trash) == 0
	return rows, exclusive, nil
}

// Registering a task claims its own ID and optional directory record. Legacy
// multi-account documents can require a local recovery step that checks the
// selected row. Registration must not assume it owns every row for deletion.
func (m *Manager) inspectDirectoryRecord(id, email string) (accountDirectory, error) {
	info, err := m.accountDirectoryInfo(id)
	dir := accountDirectory{id: id, email: email, info: info}
	if err != nil || info == nil {
		return dir, err
	}
	raw, err := readRegularJSON(filepath.Join(m.store.Root, id, "job-meta.json"))
	if err == nil {
		owners, exclusive, err := decodeDirectoryOwners(context.Background(), id, raw)
		if err != nil || !exclusive || emailKey(owners[0].Email) != emailKey(email) {
			return dir, ErrTrashConflict
		}
		dir.identified = true
		dir.createdAt, dir.archiveOrigin = owners[0].CreatedAt, owners[0].logArchiveOrigin
	} else if !errors.Is(err, os.ErrNotExist) {
		return dir, TrashCleanupFailure(ErrTrashInspection, err)
	}
	return dir, nil
}

// A whole-directory action must account for all discoverable owners, even
// when there is no per-job metadata. Logs alone are valid retained history.
func (m *Manager) inspectAccountDirectory(id, email string, removing bool) (accountDirectory, error) {
	dir, err := m.inspectRetainedDirectory(id, email, removing)
	if err == nil && dir.marker != "" {
		err = ErrTrashConflict
	}
	return dir, err
}

// Only a retained group can validate and use its own private purge marker.
func (m *Manager) inspectRetainedDirectory(id, email string, removing bool) (accountDirectory, error) {
	dir, err := m.inspectDirectoryRecord(id, email)
	if err != nil || dir.info == nil {
		return dir, err
	}
	err = dir.checkArtifacts(filepath.Join(m.store.Root, id), removing)
	return dir, err
}

// The console retains one OAuthGrantPath per operation. Only newID's two
// spellings establish an operation without a supporting metadata record.
var issuedResultName = regexp.MustCompile(`^oauth-grant-job-([0-9a-f]{20}|[1-9][0-9]{18})\.json$`)

// Older OAuthResultID values can be any safe ID. Resolve those exact names
// only if such a candidate is present. A backup ending in .json cannot add
// an owner simply by sharing a prefix. Read the root at most once per scan.
type issuedResultIndex map[string]string

func (refs *issuedResultIndex) historicalNames(ctx context.Context, dir string) (map[string]bool, error) {
	root, id := filepath.Dir(dir), filepath.Base(dir)
	if *refs == nil {
		*refs = make(issuedResultIndex)
		path := filepath.Join(root, "job-meta.json")
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			rows, err := readRetainedMetadata(ctx, path)
			if err != nil {
				return nil, TrashCleanupFailure(ErrTrashInspection, err)
			}
			for _, row := range rows {
				if safeID(row.OAuthResultID) {
					(*refs)[row.ID] = filepath.Base(OAuthGrantPath(root, row))
				}
			}
		}
	}
	names := map[string]bool{(*refs)[id]: true}
	raw, err := readRegularJSON(filepath.Join(dir, "job-meta.json"))
	if errors.Is(err, os.ErrNotExist) {
		return names, nil
	}
	if err != nil {
		return nil, TrashCleanupFailure(ErrTrashInspection, err)
	}
	rows, _, err := decodeDirectoryOwners(ctx, id, raw)
	if err != nil {
		return nil, ErrTrashConflict
	}
	for _, row := range rows {
		if row.ID == id && safeID(row.OAuthResultID) {
			names[filepath.Base(OAuthGrantPath(root, row))] = true
		}
	}
	return names, nil
}

func issuedResultCandidate(name string) bool {
	id, ok := strings.CutPrefix(name, "oauth-grant-")
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, ".json")
	return ok && safeID(id)
}

// Fixed legacy files and all operation results share the same enumeration.
// Readdirnames bounds scratch space without opening logs or their contents.
func (refs *issuedResultIndex) walkAccountArtifacts(ctx context.Context, dir string, visit func(string) error) error {
	return refs.walkAccountDirectory(ctx, dir, nil, visit)
}

func (refs *issuedResultIndex) walkAccountDirectory(ctx context.Context, dir string, owner *accountDirectory, visit func(string) error) error {
	for _, name := range []string{"sub2api-import-oauth.json", "sub2api-data.json", "oauth-grant.json", "totp-setup-result.json"} {
		if err := visit(name); err != nil {
			return err
		}
	}
	var historical map[string]bool
	return walkDirectoryNames(ctx, dir, func(name string) error {
		if owner != nil {
			switch {
			case name == "operation-logs":
			case strings.HasPrefix(name, ".purge-"):
				if owner.marker != "" {
					return ErrTrashConflict
				}
				owner.marker = name
			default:
				owner.otherFiles = true
			}
		}
		if !issuedResultCandidate(name) {
			return nil
		}
		if !issuedResultName.MatchString(name) {
			if historical == nil {
				var lookupErr error
				historical, lookupErr = refs.historicalNames(ctx, dir)
				if lookupErr != nil {
					return lookupErr
				}
			}
			if !historical[name] {
				return nil
			}
		}
		return visit(name)
	})
}

func walkDirectoryNames(ctx context.Context, dir string, visit func(string) error) error {
	f, err := os.Open(dir)
	if err != nil {
		return TrashCleanupFailure(ErrTrashInspection, err)
	}
	defer f.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := f.Readdirnames(64)
		for _, name := range names {
			if err := visit(name); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
	}
}

// An active directory cannot have a pending purge. Check only names here:
// keeping a soft-deleted history does not grant permission to erase its files.
func (m *Manager) checkNoPurgeMarker(ctx context.Context, id string) error {
	info, err := m.accountDirectoryInfo(id)
	if err != nil || info == nil {
		return err
	}
	return walkDirectoryNames(ctx, m.store.Path(id), func(name string) error {
		if strings.HasPrefix(name, ".purge-") {
			return ErrTrashConflict
		}
		return nil
	})
}

func (d *accountDirectory) checkArtifacts(dir string, removing bool) error {
	key := emailKey(d.email)
	visit := func(owner string, primary bool, _ *outputAccountIdentity) error {
		if owner != "" && (primary || removing) && owner != key {
			return ErrTrashConflict
		}
		d.identified = d.identified || owner != ""
		return nil
	}
	var refs issuedResultIndex
	return refs.walkAccountDirectory(context.Background(), dir, d, func(name string) error {
		raw, err := readRegularJSON(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return TrashCleanupFailure(ErrTrashInspection, err)
		}
		return visitAccountArtifact(name, raw, visit)
	})
}

// Discovery uses the first export row, while absence and directory removal
// need every owner. Share the strict readers so a malformed or conflicting
// owner is never silently skipped.
func visitAccountArtifact(name string, raw []byte, visit func(owner string, primary bool, row *outputAccountIdentity) error) error {
	switch {
	case name == "sub2api-import-oauth.json" || name == "sub2api-data.json":
		var output outputIdentity
		if authmaterial.DecodeInventoryMetadata(raw, &output) != nil || output.Type != "sub2api-data" || len(output.Accounts) == 0 {
			return ErrTrashConflict
		}
		for i := range output.Accounts {
			row := &output.Accounts[i]
			owner := emailKey(row.email())
			if owner == "" {
				return ErrTrashConflict
			}
			if extra := emailKey(row.Extra.Email); extra != "" && extra != owner {
				return ErrTrashConflict
			}
			if err := visit(owner, i == 0, row); err != nil {
				return err
			}
		}
		return nil
	// Decode only the owner of a legacy grant or a recovery journal.
	// The journal uses its own private reader, including its binding check.
	case name == "oauth-grant.json" || name == "totp-setup-result.json" || issuedResultCandidate(name):
		var row struct {
			Email string `json:"email"`
		}
		if authmaterial.DecodeInventoryMetadata(raw, &row) != nil || (name != "totp-setup-result.json" && emailKey(row.Email) == "") {
			return ErrTrashConflict
		}
		return visit(emailKey(row.Email), true, nil)
	}
	return ErrTrashConflict
}

func (m *Manager) checkSubmissionDirectoryLocked(spec Spec) error {
	id, email := spec.ID, spec.Email
	if id == "" {
		return nil
	}
	if other := m.jobs[id]; other != nil && emailKey(other.Email) != emailKey(email) || m.accountAliasLocked(id) {
		return errors.New("invalid job id")
	}
	var dir accountDirectory
	var err error
	if spec.ImportOnly {
		dir, err = m.inspectAccountDirectory(id, email, false)
	} else {
		dir, err = m.inspectDirectoryRecord(id, email)
		if err == nil && dir.info != nil {
			err = m.checkNoPurgeMarker(m.rootCtx, id)
		}
	}
	if err != nil {
		return errors.New("invalid job id")
	}
	if dir.info != nil {
		// A fresh record has no claim to any previously bound archive,
		// including one with the same email or a legacy zero creation time.
		archive, err := m.inspectLogArchive(&Job{ID: id, Email: email})
		if err != nil || archive.bound {
			return errors.New("invalid job id")
		}
	}
	return nil
}

func (dir accountDirectory) pathReplaced(info os.FileInfo) bool {
	return info != nil && (dir.info == nil || !os.SameFile(info, dir.info))
}

func (dir accountDirectory) replacedBy(current accountDirectory) bool {
	return dir.pathReplaced(current.info) || current.info != nil && (dir.marker != current.marker ||
		!current.identified && (dir.identified || dir.verify != nil && current.otherFiles))
}

func (dir accountDirectory) recheck(current accountDirectory) error {
	if dir.replacedBy(current) {
		return ErrTrashConflict
	}
	if current.info != nil && dir.verifyArchive != nil {
		if err := dir.verifyArchive(); err != nil {
			return err
		}
	}
	if current.info != nil && dir.verify != nil {
		return dir.verify()
	}
	return nil
}

// Recheck the whole group after external cleanup and before deleting its
// first directory. A hook must not let a replacement inherit an old decision.
// Check the file identity again at each removal, and never remove a pathname
// that was absent when inspected.
func (m *Manager) removeAccountDirectories(ctx context.Context, dirs []accountDirectory) error {
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := m.inspectRetainedDirectory(dir.id, dir.email, true)
		if err != nil {
			return err
		}
		if err := dir.recheck(current); err != nil {
			return err
		}
	}
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := m.accountDirectoryInfo(dir.id)
		if err != nil {
			return err
		}
		if current == nil {
			continue
		}
		if dir.pathReplaced(current) {
			return ErrTrashConflict
		}
		if dir.verifyArchive != nil {
			if err := dir.verifyArchive(); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(filepath.Join(m.store.Root, dir.id)); err != nil {
			return TrashCleanupFailure(ErrTrashDirectoryCleanup, err)
		}
	}
	return nil
}
