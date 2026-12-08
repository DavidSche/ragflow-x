package ragflow

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

// TestError_IsResourceGone pins the two engine answers that mean "this id is not in your
// tenant" and the ones that do not. The list came from the engine itself on 151
// (doc/409 T20): `DELETE /datasets` with a foreign id → HTTP 200 + envelope code 403,
// id-in-path routes → 404. Nothing else may be swallowed as "gone", because the caller
// reacts to it by dropping a local shadow row.
func TestError_IsResourceGone(t *testing.T) {
	// A body copied from the live engine: it answers 200 with a business refusal.
	permissionDenied := NewErrorFromResponse(http.StatusOK, []byte(`{"code":403,"message":"Permission denied"}`))
	routeNotFound := NewErrorFromResponse(http.StatusNotFound, []byte(`{"code":102,"message":"dataset not found"}`))
	badRequest := NewErrorFromResponse(http.StatusOK, []byte(`{"code":102,"message":"invalid template name"}`))
	engineDown := NewErrorFromResponse(http.StatusInternalServerError, []byte(`{"code":500,"message":"boom"}`))
	unauthorized := NewErrorFromResponse(http.StatusUnauthorized, []byte(`{"code":401,"message":"unauthorized"}`))

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"envelope 403 on 200 is gone", permissionDenied, true},
		{"404 is gone", routeNotFound, true},
		{"a validation code is not gone", badRequest, false},
		{"a 500 is not gone", engineDown, false},
		{"an auth failure is not an absent object", unauthorized, false},
		{"a non-provider error is not gone", fmt.Errorf("dataset not found: x"), false},
		{"wrapped provider errors still answer", fmt.Errorf("delete dataset: %w", permissionDenied), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := errors.Is(tc.err, ErrResourceGone); got != tc.want {
				t.Fatalf("errors.Is(ErrResourceGone) = %v, want %v (err=%v)", got, tc.want, tc.err)
			}
		})
	}
}
