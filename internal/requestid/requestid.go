// Package requestid carries the per-request correlation id in a context.
package requestid

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

// Header is the HTTP header used to receive and echo the request id.
const Header = "X-Request-ID"

type ctxKey struct{}

// With returns a context carrying id.
func With(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// From returns the request id stored in ctx, or "" if there is none.
func From(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// New returns a fresh random request id (128 bits, hex).
func New() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("requestid: entropy source failed: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}
