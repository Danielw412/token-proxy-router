package middleware

import (
	"net/http"
	"slices"
)

// tprSameHeaders reports whether captured already holds every current header. TPR:
// this saves copying them all for each write of a streamed reply.
func tprSameHeaders(captured map[string][]string, current http.Header) bool {
	if captured == nil {
		return false
	}
	for key, values := range current {
		have, ok := captured[key]
		if !ok || !slices.Equal(have, values) {
			return false
		}
	}
	return true
}
