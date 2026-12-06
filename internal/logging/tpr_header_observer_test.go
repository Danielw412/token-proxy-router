package logging

import (
	"context"
	"net/http"
	"testing"
)

func TestTPRResponseHeaderObserverNotifiesOnQuotaHeadersOnly(t *testing.T) {
	var seen []struct {
		provider string
		authID   string
		used     string
	}
	SetTPRResponseHeaderObserver(func(provider, authID string, headers http.Header) {
		seen = append(seen, struct {
			provider string
			authID   string
			used     string
		}{provider: provider, authID: authID, used: headers.Get("X-Codex-Primary-Used-Percent")})
	})
	t.Cleanup(func() { SetTPRResponseHeaderObserver(nil) })

	ctx := WithFreshResponseHeadersHolder(context.Background())
	SetResponseHeadersAuth(ctx, "codex", "codex-a")

	// Non-quota headers must not trigger the observer.
	SetResponseHeaders(ctx, http.Header{"Content-Type": {"application/json"}})
	if len(seen) != 0 {
		t.Fatalf("expected 0 notifications for non-quota headers, got %+v", seen)
	}

	// HTTP response headers carrying Codex quota trigger immediately.
	SetResponseHeaders(ctx, http.Header{"X-Codex-Primary-Used-Percent": {"96"}})
	if len(seen) != 1 || seen[0].provider != "codex" || seen[0].authID != "codex-a" || seen[0].used != "96" {
		t.Fatalf("unexpected notification on SetResponseHeaders: %+v", seen)
	}

	// Websocket quota updates merged mid-stream also trigger immediately.
	MergeResponseHeaders(ctx, http.Header{"X-Codex-Primary-Used-Percent": {"99"}})
	if len(seen) != 2 || seen[1].used != "99" {
		t.Fatalf("unexpected notification on MergeResponseHeaders: %+v", seen)
	}

	// A fresh attempt context starts without auth metadata until tagged.
	retryCtx := WithFreshResponseHeadersHolder(ctx)
	SetResponseHeaders(retryCtx, http.Header{"X-Codex-Primary-Used-Percent": {"10"}})
	if len(seen) != 2 {
		t.Fatalf("untagged fresh attempt should not inherit previous auth: %+v", seen)
	}
}
