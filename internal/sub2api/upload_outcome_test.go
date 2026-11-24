package sub2api

import (
	"errors"
	"fmt"
	"testing"
)

func TestMutationOutcomeClassificationDoesNotHideJoinedUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"refused", fmt.Errorf("upload: %w", ErrMutationRejected), false},
		{"unknown", ErrMutationOutcomeUnknown, true},
		{"4xx", &RemoteError{StatusCode: 403}, false},
		{"5xx", &RemoteError{StatusCode: 503}, true},
		{"lookup-5xx", &uploadPreparationError{cause: &RemoteError{StatusCode: 503}}, false},
		{"joined-known", errors.Join(ErrMutationRejected, &RemoteError{StatusCode: 403}), false},
		{"joined-unknown", errors.Join(ErrMutationRejected, ErrMutationOutcomeUnknown), true},
		{"joined-read-and-write", errors.Join(&uploadPreparationError{cause: &RemoteError{StatusCode: 503}}, &RemoteError{StatusCode: 503}), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsMutationOutcomeUnknown(tc.err); got != tc.want {
				t.Fatalf("unknown=%t want=%t", got, tc.want)
			}
		})
	}
}
