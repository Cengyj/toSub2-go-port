package authmaterial

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
)

// On toolchains without jsontext, route each object name through the local
// record type during the existing token walk. Only struct fields have aliases.
// Cache only application types, never keys or values from a document.
var metadataTypes sync.Map // reflect.Type -> *metadataSchema

type metadataSchema struct {
	fields map[string]*metadataSchema
	names  []string
	elem   *metadataSchema
}

func (s *metadataSchema) member(key string) (string, *metadataSchema) {
	if s == nil {
		return key, nil
	}
	if field, ok := s.fields[key]; ok {
		return key, field
	}
	for _, name := range s.names {
		if strings.EqualFold(name, key) {
			return name, s.fields[name]
		}
	}
	return key, s.elem
}

func decodePortableMetadata(data []byte, dst any, maxDepth int, collection *metadataCollection) error {
	t := reflect.TypeOf(dst)
	if t == nil || t.Kind() != reflect.Pointer {
		return errInvalidJSON
	}
	cached, ok := metadataTypes.Load(t)
	if !ok {
		schema := buildMetadataSchema(t, make(map[reflect.Type]*metadataSchema))
		cached, _ = metadataTypes.LoadOrStore(t, schema)
	}
	if inspectPortable(data, 0, false, maxDepth, cached.(*metadataSchema), collection) != nil {
		return errInvalidJSON
	}
	if collection != nil {
		collection.prepare(collection.count)
	}
	if json.Unmarshal(data, dst) != nil {
		return errInvalidJSON
	}
	return nil
}

// The local schemas use tagged or default fields, anonymous embedded records,
// string-keyed maps, arrays, slices and pointers. Anonymous records without
// a tag promote their fields after direct fields. Unknown values are opaque.
func buildMetadataSchema(t reflect.Type, seen map[reflect.Type]*metadataSchema) *metadataSchema {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if s, ok := seen[t]; ok {
		return s
	}
	s := new(metadataSchema)
	seen[t] = s
	switch t.Kind() {
	case reflect.Array, reflect.Slice, reflect.Map:
		s.elem = buildMetadataSchema(t.Elem(), seen)
	case reflect.Struct:
		s.fields = make(map[string]*metadataSchema)
		var embeds []*metadataSchema
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "-" {
				continue
			}
			if f.Anonymous && name == "" {
				if child := buildMetadataSchema(f.Type, seen); child.fields != nil {
					embeds = append(embeds, child)
					continue
				}
			}
			if !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			s.fields[name] = buildMetadataSchema(f.Type, seen)
			s.names = append(s.names, name)
		}
		for _, child := range embeds {
			for _, name := range child.names {
				if _, exists := s.fields[name]; !exists {
					s.fields[name] = child.fields[name]
					s.names = append(s.names, name)
				}
			}
		}
	}
	return s
}
