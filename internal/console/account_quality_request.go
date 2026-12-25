package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
)

// The all-record and explicit selections are exclusive. Check the original
// JSON slice before deduplication so an explicit [] cannot become "all".
func validObservationScope(all bool, ids []string, hasRevisions bool) bool {
	if all {
		return ids == nil && !hasRevisions
	}
	return len(ids) > 0
}

// Both observations use explicit fields. Unknown keys and nulls cannot
// silently drop a selection or an authorization precondition.
func decodeObservationJSON(w http.ResponseWriter, r *http.Request, out any, fields ...string) bool {
	var raw json.RawMessage
	if !decodeJSON(w, r, &raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		writeError(w, 400, "查询或检测请求必须是完整对象")
		return false
	}
	allowed, seen := map[string]bool{}, map[string]bool{}
	for _, field := range fields {
		allowed[field] = true
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || !allowed[key] || seen[key] {
			writeError(w, 400, "查询或检测请求包含未知或重复字段")
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if decoder.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			writeError(w, 400, "查询或检测请求字段不能为 null")
			return false
		}
	}
	// The first decode used RawMessage, so restore decodeJSON's schema check
	// for typed nested fields such as the usage query's revision map.
	typed := json.NewDecoder(bytes.NewReader(raw))
	typed.DisallowUnknownFields()
	if _, err := decoder.Token(); err != nil || rejectNestedRequestFieldAliases(raw, reflect.TypeOf(out)) != nil || typed.Decode(out) != nil {
		writeError(w, 400, "查询或检测请求字段无效")
		return false
	}
	return true
}

func observationRequestIDs(raw []string) ([]string, bool) {
	if len(raw) > 1000 {
		return nil, false
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, id := range raw {
		if !application.ValidObservationSubject(id) {
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, true
}

// An initial account read may establish its authorization revision. A
// credential has no account version and must already have a known revision.
func validObservationRead(id, version, revision string) bool {
	if _, credential := application.ParseCredentialSubject(id); credential {
		return version == "" && inventory.ValidItemID(revision)
	}
	return validAccountRevision(version) && (revision == "" || validAccountRevision(revision))
}

// ids are validated and deduplicated by observationRequestIDs. The maps
// must cover precisely the selected rows, including those that may be skipped.
func validObservationAccounts(ids []string, versions, revisions map[string]string) bool {
	if len(revisions) != len(ids) || versions != nil && len(versions) == 0 {
		return false
	}
	accounts := 0
	for _, id := range ids {
		if _, credential := application.ParseCredentialSubject(id); credential {
			if !inventory.ValidItemID(revisions[id]) {
				return false
			}
			continue
		}
		if !validAccountRevision(versions[id]) || !validAccountRevision(revisions[id]) {
			return false
		}
		accounts++
	}
	return len(versions) == accounts
}

// A regular account cancellation can use the exact flight ID alone. A
// credential and a manual probe always require the original grant as well.
func validObservationReceipt(id, receipt, revision string, revisionRequired bool) bool {
	if !safePathID(receipt) {
		return false
	}
	if _, credential := application.ParseCredentialSubject(id); credential {
		return inventory.ValidItemID(revision)
	}
	return !revisionRequired && revision == "" || validAccountRevision(revision)
}

// A stop request follows the observed flight, even if the directory has
// since changed. Never turn an omitted or partial receipt into a wildcard.
func validObservationChecks(ids []string, checks, revisions map[string]string) bool {
	if len(checks) != len(ids) {
		return false
	}
	supplied := 0
	for _, id := range ids {
		revision, ok := revisions[id]
		if !validObservationReceipt(id, checks[id], revision, ok) {
			return false
		}
		if ok {
			supplied++
		}
	}
	return supplied == len(revisions)
}
