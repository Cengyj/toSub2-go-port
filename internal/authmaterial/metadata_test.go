package authmaterial

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

type testCode struct {
	Code string
}

type testReview struct {
	Count int `json:"count"`
}

// As in PreUploadReview.UnmarshalJSON, validate the temporary struct inside
// the custom method. The outer decoder cannot see its field assignments.
func (r *testReview) UnmarshalJSON(data []byte) error {
	var fields struct {
		Count *int `json:"count"`
	}
	if DecodeMetadata(data, &fields) != nil || fields.Count == nil {
		return errInvalidJSON
	}
	r.Count = *fields.Count
	return nil
}

type testMetadata struct {
	testCode
	Status  string              `json:"status"`
	Rows    []*testCode         `json:"rows"`
	ByID    map[string]testCode `json:"byId"`
	Review  testReview          `json:"review"`
	Raw     json.RawMessage     `json:"raw"`
	At      time.Time           `json:"at"`
	Ignored string              `json:"-"`
}

func TestMetadataFieldIdentity(t *testing.T) {
	for name, decode := range map[string]func([]byte, any) error{
		"journal":   DecodeMetadata,
		"inventory": DecodeInventoryMetadata,
		"portable":  func(b []byte, v any) error { return decodePortableMetadata(b, v, 64, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			for i, invalid := range []string{
				`{"status":"pending","Status":"done"}`,
				`{"Status":null,"sTatus":"done"}`,
				`{"status":"pending","\u0053tatus":"done"}`,
				`{"status":"pending","ſtatus":"done"}`,
				`{"code":"pending","Code":"done"}`,
				`{"rows":[null,{"code":"pending","CODE":"done"}]}`,
				`{"byId":{"a":{"code":"pending","Code":"done"}}}`,
				`{"byId":{"a":{},"\u0061":{}}}`,
				`{"byId":{},"ByID":{}}`,
				`{"review":{"Count":1,"count":2}}`,
				`{"raw":{"x":1,"x":2}}`,
				`{"unknown":[{"x":1,"\u0078":2}]}`,
				`{"unknown":1,"unknown":2}`,
				`{"status":false}`, `{"at":"synthetic-invalid-date"}`, `{}{}`, `null,`, ``,
			} {
				if err := decode([]byte(invalid), new(testMetadata)); err != errInvalidJSON {
					t.Errorf("invalid case %d was accepted or returned an unredacted error", i)
				}
			}
			for i, valid := range []string{
				`{"STATUS":"done","code":"one","Rows":[{"Code":"two"},null,{"code":"three"}]}`,
				`{"ByID":{"Ab":{"CODE":"one"},"ab":{"code":"two"}},"review":{"Count":2}}`,
				`{"at":"2025-01-02T03:04:05Z","Raw":{"id":1,"ID":2},"ignored":1,"Ignored":2}`,
				`{"unknown":{"status":null,"Status":"done"},"Unknown":1,"status":"ok"}`,
				`{"status":"` + strings.Repeat(`[{\"`, 100) + `"}`,
			} {
				var got, want testMetadata
				data := []byte(valid)
				if json.Unmarshal(data, &want) != nil || decode(data, &got) != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("valid case %d changed on decode", i)
				}
			}
		})
	}
}

func TestMetadataDepthContracts(t *testing.T) {
	for _, n := range []int{64, 65, 66, 10000, 10001} {
		for _, leaf := range []string{"0", ""} {
			data := []byte(`{"unknown":` + strings.Repeat("[", n-1) + leaf + strings.Repeat("]", n-1) + "}")
			if (DecodeMetadata(data, new(testMetadata)) == nil) != (ValidateUnambiguousJSON(data) == nil) {
				t.Errorf("journal limit changed at %d", n)
			}
			if (DecodeInventoryMetadata(data, new(testMetadata)) == nil) != json.Valid(data) {
				t.Errorf("inventory limit changed at %d", n)
			}
		}
	}
}

func FuzzMetadataDecoders(f *testing.F) {
	for _, seed := range []string{
		`{"status":"pending","Status":"done"}`, `{"ſtatus":"ok","code":"one"}`,
		`{"status":false}`, `{"rows":[{"code":"one"},{"Code":"two"}]}`,
		`{"byId":{"a":{"code":"one"},"A":{"Code":"two"}}}`,
		`{"review":{"Count":1}}`, `{"at":"2025-01-02T03:04:05Z"}`, `{"raw":{"a":0,"a":1}}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			t.Skip()
		}
		var got, want testMetadata
		err := DecodeMetadata(data, &got)
		ref := decodePortableMetadata(data, &want, maxAuthDepth, nil)
		if err != ref || (err == nil && !reflect.DeepEqual(got, want)) {
			t.Fatal("metadata decoders disagree")
		}
	})
}

func TestMetadataWideJournalNames(t *testing.T) {
	// A shallow prefix with many containers forces the depth walk.
	prefix := `{"pad":[` + strings.Repeat(`{},`, maxAuthDepth) + `null],`
	for _, fields := range []string{
		`"raw":{"x":1,"x":2}`, `"unknown":[{"x":1,"x":2}]`,
		`"byId":{"a/b":{},"a\/b":{}}`, `"status":"old","STATUS":"new"`,
		`"byId":{"\ud800":{},"�":{}}`, `"byId":{"` + string([]byte{0xff}) + `":{},"�":{}}`,
	} {
		if DecodeMetadata([]byte(prefix+fields+"}"), new(testMetadata)) != errInvalidJSON {
			t.Error("accepted ambiguous names")
		}
	}
	for _, text := range []string{`a\/b`, `\ud800`, string([]byte{0xff})} {
		b := []byte(prefix + `"byId":{"one":{"Code":"` + text + `"}}}`)
		got := testMetadata{ByID: map[string]testCode{"one": {Code: "old"}, "keep": {Code: "kept"}}}
		want := testMetadata{ByID: map[string]testCode{"one": {Code: "old"}, "keep": {Code: "kept"}}}
		if DecodeMetadata(b, &got) != nil || json.Unmarshal(b, &want) != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("pre-existing map or Unicode replacement changed")
		}
	}
}
