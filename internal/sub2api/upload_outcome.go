package sub2api

import (
	"errors"
	"net/http"

	"tosub2-go-port/internal/transport"
)

var (
	// ErrMutationRejected is an explicit business refusal, even when HTTP was
	// successful. Remote response text is deliberately excluded.
	ErrMutationRejected = errors.New("Sub2API rejected the requested change")
	// ErrMutationOutcomeUnknown means the response cannot confirm what changed.
	// It never authorizes replaying a mutation. Reconcile remote state first.
	ErrMutationOutcomeUnknown = errors.New("Sub2API mutation result is unknown; verify remote state before retrying")
)

// IsMutationOutcomeUnknown is shared by manual uploads and workflow callers.
// An HTTP 5xx or lost response can follow a committed mutation; an explicit
// refusal and proven before-send failure cannot. Unknown errors stay cautious.
func IsMutationOutcomeUnknown(err error) bool {
	if err == nil || err == ErrMutationRejected {
		return false
	}
	switch failure := err.(type) {
	case *UploadRecoveryError:
		// The grant transfer was confirmed before this separate status operation.
		return false
	case *AuthorizationGateError:
		return false
	case *uploadPreparationError:
		return false
	case *RemoteError:
		// Redirects can follow a commit. An outer 409 can be the scoped
		// idempotency store reporting an earlier request still in progress.
		switch failure.StatusCode {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusMethodNotAllowed, http.StatusLocked, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
			return false
		}
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return true
		}
		for _, child := range children {
			if IsMutationOutcomeUnknown(child) {
				return true
			}
		}
		return false
	}
	if transport.IsRequestDefinitelyUnsent(err) {
		return false
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		if cause := wrapped.Unwrap(); cause != nil {
			return IsMutationOutcomeUnknown(cause)
		}
	}
	return true
}

// A failed lookup, validation or pre-write check never sent the blocked
// mutation. Earlier confirmed writes remain in the accompanying result.
type uploadPreparationError struct {
	cause error
	stage string
}

func (e *uploadPreparationError) Error() string {
	switch e.stage {
	case "validation":
		return "Sub2API 上传资料或配置校验失败，尚未发送授权"
	case "lookup":
		return "Sub2API 远端账号查询失败，尚未发送授权；请核对服务地址、管理密钥与接口兼容性"
	case "identity":
		return "Sub2API 远端账号身份无法唯一确认，尚未发送授权；请核对重复账号和账号详情"
	case "authorization":
		return "Sub2API 上传前授权复核未通过，已停止后续写入"
	default:
		return "Sub2API 上传准备未完成，尚未发送授权"
	}
}
func (e *uploadPreparationError) Unwrap() error { return e.cause }

func classifyMutationError(err error) error {
	if err != nil && !errors.Is(err, ErrMutationOutcomeUnknown) && IsMutationOutcomeUnknown(err) {
		// Keep the HTTP/transport cause for diagnostics and errors.Is/As while
		// making uncertainty visible to callers that use only SafeError.
		return errors.Join(ErrMutationOutcomeUnknown, err)
	}
	return err
}
