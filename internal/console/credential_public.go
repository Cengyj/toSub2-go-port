package console

import "tosub2-go-port/internal/inventory"

// These describe grant-based operations, independently of the inventory's
// upload/activation actions. They never confer login or Job capabilities.
// Admission still resolves and validates the current protected material.
type credentialObservationCapabilities struct {
	OperationEvents                      uint32 `json:"operationEvents,omitempty"`
	AuthorizationMethod                  string `json:"authorizationMethod"`
	AuthorizationRevision                string `json:"authorizationRevision"`
	CanQuery                             bool   `json:"canQuery"`
	QueryUnavailableReason               string `json:"queryUnavailableReason,omitempty"`
	CanCheck                             bool   `json:"canCheck"`
	CheckUnavailableReason               string `json:"checkUnavailableReason,omitempty"`
	CanRefreshSubscription               bool   `json:"canRefreshSubscription"`
	SubscriptionRefreshUnavailableReason string `json:"subscriptionRefreshUnavailableReason,omitempty"`
	CanEditExpiration                    bool   `json:"canEditExpiration"`
	ExpirationEditUnavailableReason      string `json:"expirationEditUnavailableReason,omitempty"`
}

type publicCredential struct {
	inventory.Item
	credentialObservationCapabilities
}

func credentialCapabilities(item inventory.Item) credentialObservationCapabilities {
	reason := inventory.QueryUnavailableReason(item)
	expiryReason := inventory.ExpirationUnavailableReason(item)
	return credentialObservationCapabilities{
		OperationEvents:     item.OperationEvents,
		AuthorizationMethod: "chatgpt", AuthorizationRevision: inventory.QueryRevision(item),
		CanQuery: reason == "", QueryUnavailableReason: credentialObservationReason(reason),
		CanCheck: reason == "", CheckUnavailableReason: credentialObservationReason(reason),
		CanRefreshSubscription: reason == "", SubscriptionRefreshUnavailableReason: credentialObservationReason(reason),
		CanEditExpiration: expiryReason == "", ExpirationEditUnavailableReason: expiryReason,
	}
}

func (s *Server) publicCredential(item inventory.Item) publicCredential {
	return publicCredential{Item: item, credentialObservationCapabilities: credentialCapabilities(item)}
}

func credentialObservationReason(code string) string {
	switch code {
	case "":
		return ""
	case "not_found":
		return "凭证已移除"
	case "busy":
		return "凭证正在执行其他操作，请稍后重试"
	case "recovery_pending":
		return "授权状态待核实，请先恢复未完成的操作"
	case "invalid_credentials":
		return "凭证身份尚未确认"
	case "authorization_unavailable":
		return "当前授权材料不可用"
	case "authorization_expired":
		return "授权已过期，请先更新凭证"
	default:
		return "凭证当前不可操作，请重新读取状态"
	}
}
