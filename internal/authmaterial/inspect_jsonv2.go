//go:build go1.27 && goexperiment.jsonv2

package authmaterial

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"strings"
	"unicode/utf8"
)

func validProviderJSON(data []byte) bool {
	return jsontext.Value(data).IsValid(jsontext.AllowInvalidUTF8(true))
}

func inspectJSON(data []byte, depth int, rejectSessions bool) error {
	return inspectJSONCollection(data, depth, rejectSessions, nil, false)
}

func inspectJSONCollection(data []byte, depth int, rejectSessions bool, collection *metadataCollection, depthOnly bool) error {
	// The depth-only walk always precedes a strict typed decode, which
	// checks all names before assignment. Standalone validation and
	// collection limits still reject duplicates during this walk.
	dec := jsontext.NewDecoder(bytes.NewBuffer(data), jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(depthOnly))
	var path jsontext.Pointer
	var counting bool
	if collection != nil {
		for _, name := range collection.path {
			path = path.AppendToken(name)
		}
	}
	for {
		level := dec.StackDepth()
		token, err := dec.ReadToken()
		if err != nil {
			return errInvalidJSON
		}
		kind := token.Kind()
		// The limit applies to the depth of each value. An empty container
		// at the limit is valid because its closing token starts no value.
		if depth+level > maxAuthDepth && kind != ']' && kind != '}' {
			return errInvalidJSON
		}
		if collection != nil {
			switch {
			case (kind == '[' || kind == '{') && level == len(collection.path):
				counting = strings.EqualFold(string(dec.StackPointer()), string(path))
			case counting && level == len(collection.path)+1:
				if kind == ']' || kind == '}' {
					counting = false
					break
				}
				// A direct child starts with an array value or an object
				// name. StackIndex counts names and values separately.
				parent, n := dec.StackIndex(level)
				if (parent == '[' || n%2 == 1) && !collection.add() {
					return errInvalidJSON
				}
			}
		}
		if rejectSessions && kind == '"' {
			// StackIndex counts both names and values in objects. After
			// reading a name, the count is odd.
			parent, count := dec.StackIndex(level)
			if parent == '{' && count%2 == 1 {
				if loginSessionKey(token.String()) {
					return errInvalidJSON
				}
			} else if encoded := encodedContainer(token.String()); encoded != nil {
				if err := inspectJSON(encoded, depth+level+1, true); err != nil {
					return errInvalidJSON
				}
			}
		}
		if dec.StackDepth() == 0 {
			if _, err := dec.ReadToken(); err != io.EOF {
				return errInvalidJSON
			}
			return nil
		}
	}
}

func decodeMetadata(data []byte, dst any, maxDepth int, collection *metadataCollection) error {
	// Counting both openers gives an upper bound even when they occur in
	// strings. Only larger documents need a token walk for the stricter
	// replenishment limit. Unmarshal always checks the entire document.
	legacyUTF8 := true
	if collection != nil || maxDepth == maxAuthDepth && bytes.Count(data, []byte{'{'})+bytes.Count(data, []byte{'['}) > maxDepth {
		// On well-formed UTF-8 without Unicode escapes, a Go string key has
		// a unique representation after decoding. The typed decoder can then
		// check duplicates in the target map without a second key namespace.
		// Retain replacement semantics for old malformed strings and surrogates.
		legacyUTF8 = bytes.Contains(data, []byte(`\u`)) || !utf8.Valid(data)
		if err := inspectJSONCollection(data, 0, false, collection, collection == nil); err != nil {
			return err
		}
	}
	if collection != nil {
		collection.prepare(collection.count)
	}
	// The v2 decoder tracks destination fields as well as decoded names.
	// Keep v1 matching, null, time, method and unknown-field semantics.
	if jsonv2.Unmarshal(data, dst, json.DefaultOptionsV1(), jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(legacyUTF8)) != nil {
		return errInvalidJSON
	}
	return nil
}
