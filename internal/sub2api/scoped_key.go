package sub2api

import (
	"errors"
	"regexp"
)

// The scoped key service generates 12 random ID bytes and 32 secret bytes,
// both lowercase hex. Check the wire format before sending any request.
var scopedAdminKeyFormat = regexp.MustCompile("^adm_sc_[0-9a-f]{24}_[0-9a-f]{64}$")

var ErrScopedAdminKey = errors.New("请在 Sub2API 系统设置的安全页面创建并复制完整的受限管理密钥（adm_sc_）")

func ValidateScopedAdminKey(key string) error {
	if !scopedAdminKeyFormat.MatchString(key) {
		return ErrScopedAdminKey
	}
	return nil
}
