package catalog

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

func TestCodexCatalogCacheHitsAndInvalidatesOnInputChange(t *testing.T) {
	cc := &codexCatalogCache{entries: make(map[[32]byte]*CachedCodexCatalog)}
	models := []map[string]any{{"id": "gpt-6.2-sol", "display_name": "GPT-6.2-Sol"}}
	providers := func(string) []string { return []string{"codex"} }

	k1 := CodexCatalogKey("0.174.0", 1, false, false, false, models, providers, nil, nil, nil)
	k2 := CodexCatalogKey("0.174.0", 1, false, false, false, models, providers, nil, nil, nil)
	kRev := CodexCatalogKey("0.174.0", 2, false, false, false, models, providers, nil, nil, nil)
	kVer := CodexCatalogKey("0.175.0", 1, false, false, false, models, providers, nil, nil, nil)

	if k1 != k2 {
		t.Fatal("identical inputs produced different keys")
	}
	if k1 == kRev || k1 == kVer {
		t.Fatal("distinct revision or client_version must produce distinct keys")
	}

	builds := 0
	build := func() ([]byte, error) {
		builds++
		return []byte(`{"models":[{"slug":"gpt-6.2-sol"}]}`), nil
	}
	for range 3 {
		entry, err := cc.getOrBuild(k1, build)
		if err != nil {
			t.Fatal(err)
		}
		if string(entry.Raw()) != `{"models":[{"slug":"gpt-6.2-sol"}]}` {
			t.Fatalf("unexpected raw = %s", entry.Raw())
		}
	}
	if builds != 1 {
		t.Fatalf("builds = %d, want 1", builds)
	}
}

func TestCachedCodexCatalogWriteHTTPPrecompressed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	payload := []byte(`{"models":[{"slug":"gpt-6.2-sol","base_instructions":"` + strings.Repeat("instruction ", 200) + `"}]}`)
	entry := &CachedCodexCatalog{raw: payload}

	run := func(accept string, allowCompress bool) *httptest.ResponseRecorder {
		engine := gin.New()
		engine.GET("/v1/models", func(c *gin.Context) {
			entry.WriteHTTP(c, allowCompress)
		})
		req := httptest.NewRequest(http.MethodGet, "/v1/models?client_version=0.174.0", nil)
		if accept != "" {
			req.Header.Set("Accept-Encoding", accept)
		}
		rr := httptest.NewRecorder()
		engine.ServeHTTP(rr, req)
		return rr
	}

	rrZstd := run("gzip, zstd", true)
	if rrZstd.Header().Get("Content-Encoding") != "zstd" {
		t.Fatalf("zstd encoding = %q", rrZstd.Header().Get("Content-Encoding"))
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	gotZstd, err := dec.DecodeAll(rrZstd.Body.Bytes(), nil)
	if err != nil || !bytes.Equal(gotZstd, payload) {
		t.Fatalf("zstd decode mismatch: err=%v", err)
	}

	rrGzip := run("gzip", true)
	if rrGzip.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip encoding = %q", rrGzip.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(rrGzip.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	gotGzip, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || !bytes.Equal(gotGzip, payload) {
		t.Fatalf("gzip decode mismatch: err=%v", err)
	}

	rrOff := run("zstd, gzip", false)
	if rrOff.Header().Get("Content-Encoding") != "" || !bytes.Equal(rrOff.Body.Bytes(), payload) {
		t.Fatalf("allowCompress=false returned encoding=%q len=%d", rrOff.Header().Get("Content-Encoding"), rrOff.Body.Len())
	}
}
