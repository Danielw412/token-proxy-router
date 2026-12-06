package logging

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
)

// TPRResponseHeaderObserver receives upstream response headers as soon as they
// arrive (at TTFT or on websocket quota events) so the router can react before
// long streams finish.
type TPRResponseHeaderObserver func(provider, authID string, headers http.Header)

var tprHeaderObserver atomic.Pointer[TPRResponseHeaderObserver]

// SetTPRResponseHeaderObserver installs or clears the early response-header
// observer. Passing nil clears it.
func SetTPRResponseHeaderObserver(fn TPRResponseHeaderObserver) {
	if fn == nil {
		tprHeaderObserver.Store(nil)
		return
	}
	tprHeaderObserver.Store(&fn)
}

// SetResponseHeadersAuth associates the active upstream attempt's response
// headers holder with its provider and credential ID.
func SetResponseHeadersAuth(ctx context.Context, provider, authID string) {
	if ctx == nil || authID == "" {
		return
	}
	holder, ok := ctx.Value(responseHeadersKey{}).(*responseHeadersHolder)
	if !ok || holder == nil {
		return
	}
	holder.mu.Lock()
	holder.provider = provider
	holder.authID = authID
	holder.mu.Unlock()
}

func hasQuotaHeaders(headers http.Header) bool {
	for k := range headers {
		if strings.HasPrefix(k, "X-Codex-") || strings.HasPrefix(k, "Anthropic-Ratelimit-") {
			return true
		}
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-codex-") || strings.HasPrefix(lk, "anthropic-ratelimit-") {
			return true
		}
	}
	return false
}

func notifyTPRResponseHeaders(provider, authID string, headers http.Header) {
	if provider == "" || authID == "" || len(headers) == 0 {
		return
	}
	obs := tprHeaderObserver.Load()
	if obs == nil || *obs == nil {
		return
	}
	if !hasQuotaHeaders(headers) {
		return
	}
	(*obs)(provider, authID, headers)
}
