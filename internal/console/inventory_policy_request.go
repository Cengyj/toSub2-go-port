package console

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/replenish"
)

// A missing legacy field and an explicitly null field have different meanings.
// Go's scalar decoder otherwise turns null booleans and numbers into zero,
// allowing malformed input to disable conditions or erase their thresholds.
// Keep omission and unknown extension fields compatible with older clients.
type inventoryPolicyRequest replenish.Policy

func (p *inventoryPolicyRequest) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	schema := reflect.TypeFor[replenish.Policy]()
	for key, raw := range fields {
		if !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			continue
		}
		for n := 0; n < schema.NumField(); n++ {
			name := strings.Split(schema.Field(n).Tag.Get("json"), ",")[0]
			if strings.EqualFold(name, key) {
				return inventory.ErrInvalid
			}
		}
	}
	type plain inventoryPolicyRequest
	return json.Unmarshal(data, (*plain)(p))
}
