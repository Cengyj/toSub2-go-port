package jobs

import (
	"strings"

	"tosub2-go-port/internal/logging"
)

// Provider service labels can contain numeric identifiers and country names.
func SanitizeSMSServiceLabel(label string, known ...string) string {
	for _, secret := range known {
		if secret != "" {
			label = strings.ReplaceAll(label, secret, logging.Redacted)
		}
	}
	return logging.RedactLabel(label)
}
