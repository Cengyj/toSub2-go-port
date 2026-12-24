package authmaterial

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestInspectionBoundaries(t *testing.T) {
	wrap := func(n int, value string) string {
		return strings.Repeat("[", n) + value + strings.Repeat("]", n)
	}
	for _, tc := range []struct {
		name, data             string
		auth, provider, export bool
	}{
		{"empty outer limit", wrap(65, ""), true, true, true},
		{"empty past limit", wrap(66, ""), false, true, false},
		{"object at limit", wrap(64, "{}"), true, true, true},
		{"object member past limit", wrap(64, `{"x":null}`), false, true, false},
		{"encoded at limit", wrap(63, `"[]"`), true, true, true},
		{"encoded past limit", wrap(64, `"[]"`), true, true, false},
		{"encoded child past limit", wrap(63, `"[0]"`), true, true, false},
		{"lookalike text", `{"label":"[{\"cookie\":0}"}`, true, true, true},
		{"encoded key", `{"{\"cookie\":0}":1}`, true, true, true},
		{"encoded value", `{"label":"\u00a0{\"CoO-KI E\":0} "}`, true, true, false},
		{"encoded duplicate", `["{\"x\":1,\"x\":2}"]`, true, true, false},
		{"encoded twice", `"[\"{\\\"cookie\\\":0}\"]"`, true, true, false},
		{"large numbers", `[-1e999999999,123456789012345678901234567890]`, true, true, true},
		{"invalid utf8", "{\"\xff\":\"\xfe\"}", true, true, true},
		{"replacement duplicate", "{\"\xff\":0,\"\\ufffd\":1}", false, false, false},
		{"surrogate", `{"\ud800":"\udfff"}`, true, true, true},
		{"surrogate duplicate", `{"\ud800":0,"\udfff":1}`, false, false, false},
		{"supplementary duplicate", `{"\ud83d\ude80":0,"🚀":1}`, false, false, false},
		{"trailing comma", "null,", false, false, false},
		{"trailing value", `""0`, false, false, false},
		{"empty", "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.data)
			for _, check := range []struct {
				name string
				err  error
				want bool
			}{
				{"auth", ValidateUnambiguousJSON(data), tc.auth},
				{"provider", ValidateUniqueJSONFields(data), tc.provider},
			} {
				if (check.err == nil) != check.want || (check.err != nil && check.err != errInvalidJSON) {
					t.Errorf("%s validation returned unexpected result or an unredacted error", check.name)
				}
			}
			if !ContainsLoginSessionJSON(data) != tc.export {
				t.Error("unexpected export decision")
			}
		})
	}
}

func FuzzJSONInspection(f *testing.F) {
	for _, seed := range []string{
		`null`, `[]`, `{}`, `{"0":0,"\u0030":1}`, `[{},null,false,{"a":-12.3e+05}]`,
		`{"CoOkIeS":null}`, `{"a":"{\"co_o-kies\":true}"}`, `{"a":"[invalid"}`,
		`{"\ud800":"\u0000"}`, "{\"\xfe\":0,\"\xff\":1}", `"x" "y"`, `[1,]`, `0,`,
		strings.Repeat("[", 65) + strings.Repeat("]", 65),
	} {
		f.Add([]byte(seed))
	}
	var wide strings.Builder
	wide.WriteByte('{')
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&wide, `"member%d":0,`, i)
	}
	wide.WriteString(`"member\u0030":1}`)
	f.Add([]byte(wide.String()))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			t.Skip()
		}
		// Check malformed documents independently from the reference token
		// reader, which is designed to consume JSON streams.
		valid := json.Valid(data)
		auth := valid && inspectDocument(data, 0, false, 64) == nil
		provider := valid && inspectDocument(data, 0, false, 10000) == nil
		export := valid && inspectDocument(data, 0, true, 64) == nil
		if (ValidateUnambiguousJSON(data) == nil) != auth ||
			(ValidateUniqueJSONFields(data) == nil) != provider ||
			!ContainsLoginSessionJSON(data) != export {
			t.Fatal("validation differs from the portable decoder")
		}
	})
}
