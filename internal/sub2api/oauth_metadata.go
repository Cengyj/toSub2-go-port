package sub2api

import (
	"strings"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/protocol"
)

// normalizeOAuthAuthorization upgrades older exports from their own token
// claims. Sub2API may already have enriched these fields, so explicit values
// take precedence. The tokens themselves are never logged or returned.
func normalizeOAuthAuthorization(credentials, extra map[string]any) error {
	claims, err := protocol.InspectCodexExport(credentials, extra, "")
	if err != nil {
		return err
	}
	metadata := claims.Metadata
	for field, value := range map[string]string{
		"chatgpt_account_id": metadata.ChatGPTAccountID,
		"chatgpt_user_id":    metadata.ChatGPTUserID,
		"email":              metadata.Email,
		"organization_id":    metadata.OrganizationID,
		"plan_type":          metadata.PlanType,
	} {
		if value != "" && (credentials[field] == nil || credentials[field] == "") {
			credentials[field] = value
		}
	}
	// Missing and explicitly unknown subscription dates have different update
	// semantics. Keep explicit enrichment, but carry a provider's unknown value
	// through to the merge so it cannot resurrect an old remote deadline.
	if _, present := credentials["subscription_expires_at"]; !present {
		if value, present := extra["subscription_expires_at"]; present {
			credentials["subscription_expires_at"] = value
		} else if metadata.SubscriptionExpiryReported && subscriptionClaimsMatchExport(credentials, extra, metadata) {
			credentials["subscription_expires_at"] = metadata.SubscriptionExpiresAt
		}
	}
	if metadata.ExpiresAt > 0 && (credentials["expires_at"] == nil || credentials["expires_at"] == "") {
		credentials["expires_at"] = metadata.ExpiresAt
	}
	// Only copy a client explicitly present in an older export. Opaque
	// legacy credentials with no client evidence remain unspecified.
	client := strings.TrimSpace(stringValue(credentials["client_id"]))
	if client == "" {
		client = strings.TrimSpace(stringValue(extra["client_id"]))
	}
	if client != "" {
		credentials["client_id"], extra["client_id"] = client, client
	}
	return nil
}

func subscriptionClaimsMatchExport(credentials, extra map[string]any, metadata protocol.OAuthTokenMetadata) bool {
	if expected := oauthAccountID(credentials, extra); expected != "" && expected != metadata.ChatGPTAccountID {
		return false
	}
	exported := accountplan.FromExplicitAccount(map[string]any{"credentials": credentials, "extra": extra})
	claimed := accountplan.Normalize(metadata.PlanType)
	return exported == "unknown" || claimed == "unknown" || exported == claimed
}

func oauthAccountID(credentials, extra map[string]any) string {
	for _, source := range []map[string]any{credentials, extra} {
		for _, field := range []string{"chatgpt_account_id", "account_id"} {
			if value := strings.TrimSpace(stringValue(source[field])); value != "" {
				return value
			}
		}
	}
	return ""
}
