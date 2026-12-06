package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestTPRHeadAPIHelloProbeReturnsOK(t *testing.T) {
	srv := NewServer(&config.Config{}, coreauth.NewManager(nil, nil, nil), nil, "")
	req := httptest.NewRequest(http.MethodHead, "/api/hello", nil)
	rr := httptest.NewRecorder()
	srv.engine.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("HEAD /api/hello status = %d, want 200", rr.Code)
	}
}
