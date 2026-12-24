package authmaterial

// DecodeMetadata reads a local replenishment journal with the same depth
// limit as ValidateUnambiguousJSON. In addition to duplicate JSON names,
// reject two names that would update the same Go field. Unknown fields and
// case-sensitive map keys stay compatible with encoding/json.
//
// Use a fresh destination and discard it on error. A custom UnmarshalJSON
// that decodes another struct must apply this check inside the method too.
func DecodeMetadata(data []byte, dst any) error {
	return decodeMetadata(data, dst, maxAuthDepth, nil)
}

// DecodeInventoryMetadata preserves the inventory's encoding/json depth
// limit for older records with opaque extension fields.
func DecodeInventoryMetadata(data []byte, dst any) error {
	return decodeMetadata(data, dst, 10000, nil)
}

// DecodeMetadataCollection bounds the number of direct children in a
// nested slice or map before decoding it into Go values. A byte limit alone
// cannot bound the allocation for many small JSON entries. The path follows
// struct field names and encoding/json case folding. prepare may preallocate
// the collection on the fresh destination. Discard that destination on error.
func DecodeMetadataCollection(data []byte, dst any, path []string, limit int, prepare func(int)) error {
	if len(path) == 0 || limit < 0 || prepare == nil {
		return errInvalidJSON
	}
	return decodeMetadata(data, dst, maxAuthDepth, &metadataCollection{path: path, limit: limit, prepare: prepare})
}

type metadataCollection struct {
	path         []string
	count, limit int
	prepare      func(int)
}

func (a *metadataCollection) add() bool {
	a.count++
	return a.count <= a.limit
}
