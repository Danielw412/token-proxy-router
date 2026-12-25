package middleware

import (
	"net/http"
	"slices"
)

// tprSizeBuffer makes room for the whole body before its first bytes are captured, if
// it says how long it is and stays in memory.
func (c *deferredRequestBodyCapture) tprSizeBuffer() {
	if c.memBuf.Cap() == 0 && c.contentLength > 0 && c.contentLength <= maxErrorOnlyCapturedRequestBodyBytes {
		c.memBuf.Grow(int(c.contentLength))
	}
}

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
