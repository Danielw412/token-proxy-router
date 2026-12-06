// Package webui serves the management panel compiled into the binary.
//
// `make panel` builds panel/ and copies the result to dist/management.html. A
// build without it still works and answers with a short page saying so. Nothing
// here ever fetches a panel at runtime.
package webui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

const fileName = "management.html"

//go:embed all:dist
var dist embed.FS

const notBuiltPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Token Proxy Router</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:36rem;margin:4rem auto;padding:0 1rem}code{background:#8882;padding:.1em .3em;border-radius:3px}</style>
</head><body>
<h1>Token Proxy Router</h1>
<p>The server is running, but this binary was built without the management panel.</p>
<p>From a source checkout, run <code>make panel</code> and rebuild with <code>make build</code>. Release binaries already include it.</p>
</body></html>
`

var (
	loadOnce sync.Once
	page     []byte
	built    bool
	etag     string

	zstdOnce sync.Once
	pageZstd []byte

	gzipOnce sync.Once
	pageGzip []byte
)

func load() {
	loadOnce.Do(func() {
		raw, err := dist.ReadFile("dist/" + fileName)
		if err == nil && len(raw) > 0 {
			page, built = raw, true
		} else {
			page = []byte(notBuiltPage)
		}
		sum := sha256.Sum256(page)
		etag = `"` + hex.EncodeToString(sum[:8]) + `"`
	})
}

func compressedZstd() []byte {
	zstdOnce.Do(func() {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
		if err != nil {
			return
		}
		defer func() { _ = enc.Close() }()
		pageZstd = enc.EncodeAll(page, nil)
	})
	return pageZstd
}

func compressedGzip() []byte {
	gzipOnce.Do(func() {
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
		if err != nil {
			return
		}
		if _, err = zw.Write(page); err != nil {
			_ = zw.Close()
			return
		}
		if err = zw.Close(); err != nil {
			return
		}
		pageGzip = buf.Bytes()
	})
	return pageGzip
}

func negotiateEncoding(header string) string {
	if strings.TrimSpace(header) == "" {
		return ""
	}
	qualities := map[string]float64{}
	for _, token := range strings.Split(header, ",") {
		parts := strings.Split(token, ";")
		name := strings.ToLower(strings.TrimSpace(parts[0]))
		if name == "" {
			continue
		}
		q := 1.0
		for _, param := range parts[1:] {
			k, v, ok := strings.Cut(param, "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
				continue
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || parsed < 0 || parsed > 1 {
				q = 0
			} else {
				q = parsed
			}
		}
		qualities[name] = q
	}
	wildcard := qualities["*"]
	best, bestQ := "", 0.0
	for _, enc := range []string{"zstd", "gzip"} {
		q, ok := qualities[enc]
		if !ok {
			q = wildcard
		}
		if q > bestQ {
			best, bestQ = enc, q
		}
	}
	return best
}

// Built reports whether the real panel is compiled in.
func Built() bool {
	load()
	return built
}

// Serve answers a panel request. It returns false only when the operator set
// MANAGEMENT_STATIC_PATH, upstream's explicit "serve this file" override, so a
// panel developer can test a local build. That file is never overwritten.
func Serve(c *gin.Context) bool {
	if strings.TrimSpace(os.Getenv("MANAGEMENT_STATIC_PATH")) != "" {
		return false
	}
	load()
	c.Header("Cache-Control", "no-cache")
	c.Header("ETag", etag)
	c.Header("Vary", "Accept-Encoding")
	if c.GetHeader("If-None-Match") == etag {
		c.Status(http.StatusNotModified)
		c.Writer.WriteHeaderNow()
		return true
	}
	if built {
		switch negotiateEncoding(strings.Join(c.Request.Header.Values("Accept-Encoding"), ",")) {
		case "zstd":
			if body := compressedZstd(); len(body) > 0 {
				c.Header("Content-Encoding", "zstd")
				c.Data(http.StatusOK, "text/html; charset=utf-8", body)
				return true
			}
		case "gzip":
			if body := compressedGzip(); len(body) > 0 {
				c.Header("Content-Encoding", "gzip")
				c.Data(http.StatusOK, "text/html; charset=utf-8", body)
				return true
			}
		}
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", page)
	return true
}
