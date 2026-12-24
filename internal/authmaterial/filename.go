package authmaterial

import (
	"crypto/sha256"
	"encoding/hex"
	"net/mail"
	"regexp"
	"strings"
)

// The hyphen goes last in each character class. Tilde introduces an escape.
const portableEmailChars = "a-z0-9.!#$%&'+=^_`{}"

var (
	unsafeEmailChar = regexp.MustCompile("[^" + portableEmailChars + "@-]")
	windowsDevice   = regexp.MustCompile(`^(con|prn|aux|nul|com[1-9]|lpt[1-9])\.`)
	emailFileShape  = regexp.MustCompile("^[" + portableEmailChars + "~-]+@[" + portableEmailChars + "~-]+\\.json$")
)

// EmailFilename returns one portable basename for a credential, or an empty
// string for an invalid address. Escape unsafe characters instead of mapping
// distinct addresses (such as a/b and a_b) to the same file on the target.
func EmailFilename(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > 320 {
		return ""
	}
	escape := func(s string) string { return "~" + hex.EncodeToString([]byte(s)) }
	stem := unsafeEmailChar.ReplaceAllStringFunc(email, escape)
	if windowsDevice.MatchString(stem) {
		stem = escape(stem[:1]) + stem[1:]
	}
	if len(stem)+len(".json") > 255 {
		local, domain, _ := strings.Cut(stem, "@")
		sum := sha256.Sum256([]byte(email))
		stem = local[:min(64, len(local))] + "~h" + hex.EncodeToString(sum[:16]) + "@" + domain[:min(150, len(domain))]
	}
	return stem + ".json"
}

// IsEmailFilename checks the shape of a candidate filename. Callers that
// know the credential identity must compare it with EmailFilename(email).
func IsEmailFilename(name string) bool {
	return len(name) <= 255 && emailFileShape.MatchString(name) && !windowsDevice.MatchString(name)
}
