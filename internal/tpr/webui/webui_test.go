package webui

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

func serve(t *testing.T, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/management.html", func(c *gin.Context) {
		if !Serve(c) {
			c.String(http.StatusTeapot, "fell through")
		}
	})
	req := httptest.NewRequest(http.MethodGet, "/management.html", nil)
	for name, values := range header {
		req.Header[name] = values
	}
	rr := httptest.NewRecorder()
	engine.ServeHTTP(rr, req)
	return rr
}

func TestServeReturnsPanelOrBuildHint(t *testing.T) {
	t.Setenv("MANAGEMENT_STATIC_PATH", "")
	rr := serve(t, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	if !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("content type = %q", rr.Header().Get("Content-Type"))
	}
	if !Built() && !strings.Contains(rr.Body.String(), "make panel") {
		t.Fatalf("fallback page should explain the fix: %s", rr.Body.String())
	}
}

func TestServeHonoursConditionalRequests(t *testing.T) {
	t.Setenv("MANAGEMENT_STATIC_PATH", "")
	first := serve(t, nil)
	tag := first.Header().Get("ETag")
	if tag == "" {
		t.Fatal("missing etag")
	}
	second := serve(t, http.Header{"If-None-Match": {tag}})
	if second.Code != http.StatusNotModified {
		t.Fatalf("status = %d", second.Code)
	}
	if second.Body.Len() != 0 {
		t.Fatal("304 must have no body")
	}
}

func TestServeLeavesExplicitOverrideToUpstream(t *testing.T) {
	t.Setenv("MANAGEMENT_STATIC_PATH", t.TempDir())
	if rr := serve(t, nil); rr.Code != http.StatusTeapot {
		t.Fatalf("status = %d", rr.Code)
	}
}

func TestServePrecompressedEncodings(t *testing.T) {
	t.Setenv("MANAGEMENT_STATIC_PATH", "")
	plain := serve(t, nil)
	if !Built() {
		// Pre-compression only applies to the compiled panel bundle.
		return
	}

	rrGzip := serve(t, http.Header{"Accept-Encoding": {"gzip"}})
	if rrGzip.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip encoding = %q", rrGzip.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(rrGzip.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	decodedGzip, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || !bytes.Equal(decodedGzip, plain.Body.Bytes()) {
		t.Fatalf("gzip body mismatch: err=%v len=%d want=%d", err, len(decodedGzip), plain.Body.Len())
	}

	rrZstd := serve(t, http.Header{"Accept-Encoding": {"gzip, zstd"}})
	if rrZstd.Header().Get("Content-Encoding") != "zstd" {
		t.Fatalf("zstd encoding = %q", rrZstd.Header().Get("Content-Encoding"))
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	decodedZstd, err := dec.DecodeAll(rrZstd.Body.Bytes(), nil)
	if err != nil || !bytes.Equal(decodedZstd, plain.Body.Bytes()) {
		t.Fatalf("zstd body mismatch: err=%v len=%d want=%d", err, len(decodedZstd), plain.Body.Len())
	}

	rrRefused := serve(t, http.Header{"Accept-Encoding": {"zstd;q=0, gzip;q=0"}})
	if rrRefused.Header().Get("Content-Encoding") != "" {
		t.Fatalf("unexpected encoding %q when q=0", rrRefused.Header().Get("Content-Encoding"))
	}
}
