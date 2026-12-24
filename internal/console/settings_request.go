package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
)

// Omission is the legacy application contract. An explicit null, zero or
// invalid revision must never turn a protected request into a legacy write.
type protectedRevision int64

func (revision *protectedRevision) UnmarshalJSON(raw []byte) error {
	var value int64
	if json.Unmarshal(raw, &value) != nil || value <= 0 {
		return errors.New("无效的服务配置版本")
	}
	*revision = protectedRevision(value)
	return nil
}

// Replacement policies use exact field names and explicit values. Only
// omitempty fields are optional. Check each nested policy separately.
func completeSettingsFields(fields map[string]json.RawMessage, schema reflect.Type) bool {
	seen := 0
	for i := 0; i < schema.NumField(); i++ {
		name, options, _ := strings.Cut(schema.Field(i).Tag.Get("json"), ",")
		raw, present := fields[name]
		if !present {
			if !strings.Contains(options, "omitempty") {
				return false
			}
			continue
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return false
		}
		seen++
	}
	return len(fields) == seen
}

// A partial request must never clear an exclusion, disable a switch or
// implicitly select zero-day retention. Keep file compatibility separate.
func decodeSettingsReplacement[T any](w http.ResponseWriter, r *http.Request, out *T) bool {
	var raw json.RawMessage
	if !decodeJSON(w, r, &raw) {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || !completeSettingsFields(fields, reflect.TypeFor[T]()) || json.Unmarshal(raw, out) != nil {
		writeError(w, http.StatusBadRequest, "配置字段缺失或无效，请重新读取完整配置后保存")
		return false
	}
	return true
}
