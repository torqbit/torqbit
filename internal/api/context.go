package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/torqbit/torqbit/internal/auth"
)

type identityKey struct{}

func withIdentity(ctx context.Context, id auth.Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// identity returns who makes the request. Only public routes have none.
func identity(r *http.Request) auth.Identity {
	id, _ := r.Context().Value(identityKey{}).(auth.Identity)
	return id
}

func itoa(n int) string { return strconv.Itoa(n) }
