package accountquality

import (
	"errors"
	"time"

	"tosub2-go-port/internal/modelprobe"
)

func cloneHTTPObservation(observation *HTTPObservation) *HTTPObservation {
	if observation == nil {
		return nil
	}
	copy := *observation
	return &copy
}

// Only a complete valid answer clears an older transport failure. A malformed
// HTTP 200, a missing response, or a cancellation is not a new observation.
func completedHTTPObservation(result modelprobe.Result, runErr error, terminalStatus, model string, finishedAt time.Time) *HTTPObservation {
	if runErr == nil && terminalStatus == "success" {
		return &HTTPObservation{Status: "success", HTTPStatus: 200, Message: "探针请求已完整完成", FinishedAt: finishedAt, Source: "candy", Model: result.Model}
	}
	var failure *modelprobe.Error
	if terminalStatus != "failed" || !errors.As(runErr, &failure) || failure == nil || failure.HTTPStatus < 300 || failure.HTTPStatus > 599 {
		return nil
	}
	diagnostic := modelprobe.DiagnoseFailure(runErr)
	return &HTTPObservation{Status: "failed", HTTPStatus: failure.HTTPStatus, ErrorCode: diagnostic.Code, Message: diagnostic.Message, FinishedAt: finishedAt, Source: "candy", Model: model}
}

// Recreate a bounded public message on load rather than trusting stored free
// text. The independent authorization revision is never inferred or replaced.
func safeHTTPObservation(observation *HTTPObservation) *HTTPObservation {
	if observation == nil || observation.Source != "candy" || observation.FinishedAt.IsZero() {
		return nil
	}
	copy := *observation
	switch {
	case copy.Status == "success" && copy.HTTPStatus == 200:
		copy.ErrorCode, copy.Message = "", "探针请求已完整完成"
	case copy.Status == "failed" && copy.HTTPStatus >= 300 && copy.HTTPStatus <= 599:
		diagnostic := modelprobe.DiagnoseFailure(&modelprobe.Error{Code: copy.ErrorCode, HTTPStatus: copy.HTTPStatus})
		copy.ErrorCode, copy.Message = diagnostic.Code, diagnostic.Message
	default:
		return nil
	}
	return &copy
}
