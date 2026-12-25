package jobs

import (
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/protocol"
)

var ErrTOTPSetupVerificationPending = errors.New("TOTP_SETUP_SEED_UNVERIFIED: 2FA 登记材料尚未核实，已保留候选密钥和恢复记录；请先处理原登记，不能再次设置或重置，也不能将旧密钥或候选密钥作为当前可用密钥导出")

func validSetupActivation(record map[string]any, factorID string) bool {
	version := record["version"]
	if (version != 1 && version != float64(1)) || record["already_enabled"] != false ||
		record["enrollment_dispatch"] != "may_have_been_sent" || record["activation_dispatch"] != "may_have_been_sent" {
		return false
	}
	for _, field := range []string{"email", "account_id", "operation_id", "session_id"} {
		if strings.TrimSpace(resultString(record, field)) == "" {
			return false
		}
	}
	if activated, err := time.Parse(time.RFC3339Nano, resultString(record, "activated_at")); err != nil || activated.IsZero() {
		return false
	}
	// A business receipt can confirm initial enrollment without a factor ID.
	// Read confirmation always refers to a specific newly enrolled factor.
	read, hasRead := record["activation_confirmed_by_read"]
	switch record["activation_confirmation_source"] {
	case "business_receipt":
		return !hasRead
	case "state_read":
		return read == true && factorID != ""
	default:
		return false
	}
}

// This runs under the account lease after the setup artifact has been read
// again and its activated result/account checked. A historical result cannot
// replace a newer credential without the matching pending enrollment.
func recoverSetupTOTPCredentials(current credentials.Credentials, record map[string]any) (credentials.Credentials, error) {
	if !protocol.SetupTOTPSeedVerified(record) {
		return current, ErrTOTPSetupVerificationPending
	}
	conflict := errors.New("2FA 设置结果与当前有效或待保存凭据不一致，未覆盖凭据，私有结果已保留")
	secret, uri := resultString(record, "secret"), resultString(record, "otpauth_uri")
	journalID := resultString(record, "new_totp_factor_id")
	expectedURI, uriErr := protocol.BuildTOTPURI(resultString(record, "email"), secret)
	if uriErr != nil || uri != expectedURI || !validSetupActivation(record, journalID) {
		return current, conflict
	}
	_, hasID := record["new_totp_factor_id"]
	factorValue, hasFactor := record["enrollment_factor"]
	if hasID || hasFactor {
		factor, validFactor := factorValue.(map[string]any)
		if strings.TrimSpace(journalID) == "" || !validFactor || factor["id"] != journalID || factor["factor_type"] != "totp" || factor["is_recovery"] != false {
			return current, conflict
		}
	}
	// The current writer saves the exact candidate before activation. Only a
	// matching candidate or an already committed credential can close it.
	pending := current.PendingTOTPSecret != "" || current.PendingTOTPURI != "" || current.PendingTOTPFactorID != ""
	if !pending {
		if current.TOTPSecret != secret || journalID != "" && current.TOTPFactorID != journalID {
			return current, conflict
		}
		// A subsequent verification may have bound an initially unbound seed.
		return current, nil
	}
	if current.PendingTOTPSecret != secret || current.PendingTOTPURI != uri || current.PendingTOTPFactorID != journalID {
		return current, conflict
	}
	activeID := journalID
	if current.TOTPSecret == secret && current.TOTPFactorID != "" {
		if journalID != "" && current.TOTPFactorID != journalID {
			return current, conflict
		}
		activeID = current.TOTPFactorID
	}
	current.TOTPSecret, current.TOTPFactorID = secret, activeID
	current.PendingTOTPSecret, current.PendingTOTPURI, current.PendingTOTPFactorID = "", "", ""
	return current, nil
}
