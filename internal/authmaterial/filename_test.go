package authmaterial

import (
	"strings"
	"testing"
)

func TestEmailFilename(t *testing.T) {
	for email, want := range map[string]string{
		" User+Tag@Example.TEST ":   "user+tag@example.test.json",
		"o'brien=work@example.test": "o'brien=work@example.test.json",
		"a/b@example.test":          "a~2fb@example.test.json",
		"a~2fb@example.test":        "a~7e2fb@example.test.json",
		"con.user@example.test":     "~63on.user@example.test.json",
		"user\r\n@example.test":     "",
		"not an email":              "",
	} {
		if got := EmailFilename(email); got != want || (got != "" && !IsEmailFilename(got)) {
			t.Errorf("EmailFilename(%q) = %q, want %q", email, got, want)
		}
	}
	// Even an address with a long, escapable local part must fit in a single
	// filesystem component. The discarded part still distinguishes addresses.
	prefix := strings.Repeat("/", 62)
	longDomain := "@" + strings.Repeat("example.", 15) + "test"
	first, second := EmailFilename(prefix+"a"+longDomain), EmailFilename(prefix+"b"+longDomain)
	if !IsEmailFilename(first) || !IsEmailFilename(second) || first == second {
		t.Fatal("long emails need distinct, portable filenames")
	}
}
