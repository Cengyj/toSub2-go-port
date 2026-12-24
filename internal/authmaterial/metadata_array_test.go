package authmaterial

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type metadataArrayFixture struct {
	Data struct {
		Rows []json.RawMessage `json:"rows"`
	} `json:"s/data~"`
}

func TestMetadataArrayLimitsBeforeTypedAllocation(t *testing.T) {
	path := []string{"s/data~", "rows"}
	for _, tc := range []struct {
		name, body string
		count      int
		over       bool
	}{
		{"missing", `{}`, 0, false},
		{"null", `{"s/data~":{"rows":null}}`, 0, false},
		{"empty", `{"s/data~":{"rows":[]}}`, 0, false},
		{"nested", `{"s/data~":{"rows":[{"children":[1,2,3,4]},["]",{},null],null]}}`, 3, false},
		{"case and escapes", `{"\u017F\/DATA~":{"Rowſ":[{}, {}, false]}}`, 3, false},
		{"other arrays", `{"x":{"rows":[1,2,3,4]},"s/data~":{"other":[1,2,3,4],"rows":[1],"y":{"rows":[1,2,3,4]}}}`, 1, false},
		{"too many objects", `{"s/data~":{"rows":[{},{},{},{}]}}`, -1, true},
		{"too many nulls", `{"ſ/DATA~":{"row\u0053":[null,null,null,null]}}`, -1, true},
		{"duplicate aliases", `{"s/data~":{"rows":[1],"ROWS":[2]}}`, -1, false},
		{"duplicate parent", `{"s/data~":{"rows":[1]},"S/DATA~":{"rows":[2]}}`, -1, false},
		{"duplicate object name", `{"s/data~":{"rows":[{"a":1,"\u0061":2}]}}`, -1, false},
		{"too deep", `{"s/data~":{"rows":[` + strings.Repeat("[", 64) + strings.Repeat("]", 64) + `]}}`, -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, portable := range []bool{false, true} {
				var result, want metadataArrayFixture
				prepared := -1
				prepare := func(n int) { prepared = n }
				data := []byte(tc.body)
				var err error
				if portable {
					err = decodePortableMetadata(data, &result, maxAuthDepth, &metadataCollection{path: path, limit: 3, prepare: prepare})
				} else {
					err = DecodeMetadataCollection(data, &result, path, 3, prepare)
				}
				if tc.over && (prepared != -1 || result.Data.Rows != nil) {
					t.Fatalf("typed allocation before limit check, portable=%t", portable)
				}
				if tc.count < 0 {
					if err != errInvalidJSON {
						t.Fatalf("invalid input accepted, portable=%t", portable)
					}
					continue
				}
				if err != nil || prepared != tc.count || json.Unmarshal(data, &want) != nil || !reflect.DeepEqual(result, want) {
					t.Fatalf("wrong length or content, portable=%t count=%d err=%v", portable, prepared, err)
				}
			}
		})
	}
}

func TestMetadataMapLimitsBeforeTypedAllocation(t *testing.T) {
	type fixture struct {
		Items map[string]json.RawMessage `json:"items"`
	}
	path := []string{"items"}
	for _, tc := range []struct {
		name, body string
		count      int
	}{
		{"missing", `{"other":{"a":1,"b":2,"c":3,"d":4}}`, 0},
		{"null", `{"items":null}`, 0},
		{"empty", `{"items":{}}`, 0},
		{"case sensitive keys", `{"Items":{"A":null,"a":"b","ſ":false}}`, 3},
		{"escapes and nested", `{"iTEM\u017f":{"one":["a","b","c",null],"two":{"a":1,"b":2,"c":3,"d":4},"three":0}}`, 3},
		{"over limit numbers", `{"iTEM\u017f":{"a":1,"b":2,"c":3,"d":4}}`, -1},
		{"over limit null", `{"items":{"a":null,"b":null,"c":null,"d":null}}`, -1},
		{"over limit containers", `{"items":{"a":{},"b":[],"c":[],"d":{}}}`, -1},
		{"over limit strings", `{"items":{"a":"","b":"b","c":"d","d":"}"}}`, -1},
		{"duplicate", `{"items":{"a":null,"\u0061":{}}}`, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, portable := range []bool{false, true} {
				var out, want fixture
				prepared := -1
				prepare := func(n int) { prepared = n }
				data := []byte(tc.body)
				var err error
				if portable {
					err = decodePortableMetadata(data, &out, maxAuthDepth, &metadataCollection{path: path, limit: 3, prepare: prepare})
				} else {
					err = DecodeMetadataCollection(data, &out, path, 3, prepare)
				}
				if tc.count < 0 {
					if err != errInvalidJSON || prepared != -1 || out.Items != nil {
						t.Fatalf("accepted invalid map or prepared it before checking the limit, portable=%t", portable)
					}
				} else if err != nil || prepared != tc.count || json.Unmarshal(data, &want) != nil || !reflect.DeepEqual(out, want) {
					t.Fatalf("map changed portable=%t count=%d err=%v", portable, prepared, err)
				}
			}
		})
	}
}
