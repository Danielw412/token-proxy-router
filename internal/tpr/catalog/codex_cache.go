package catalog

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
)

const maxCodexCatalogCacheEntries = 16

// CachedCodexCatalog holds an immutable compact JSON Codex model catalog along
// with lazily-built pre-compressed encodings so repeated GET /v1/models?client_version=...
// requests avoid rebuilding and recompressing hundreds of kilobytes of JSON.
type CachedCodexCatalog struct {
	raw []byte

	zstdOnce sync.Once
	zstdBody []byte

	gzipOnce sync.Once
	gzipBody []byte
}

// Raw returns the immutable uncompressed compact JSON payload.
func (c *CachedCodexCatalog) Raw() []byte { return c.raw }

func (c *CachedCodexCatalog) compressedZstd() []byte {
	c.zstdOnce.Do(func() {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
		if err != nil {
			return
		}
		defer func() { _ = enc.Close() }()
		c.zstdBody = enc.EncodeAll(c.raw, nil)
	})
	return c.zstdBody
}

func (c *CachedCodexCatalog) compressedGzip() []byte {
	c.gzipOnce.Do(func() {
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
		if err != nil {
			return
		}
		if _, err = zw.Write(c.raw); err != nil {
			_ = zw.Close()
			return
		}
		if err = zw.Close(); err != nil {
			return
		}
		c.gzipBody = buf.Bytes()
	})
	return c.gzipBody
}

// WriteHTTP serves the cached catalog directly, using a pre-compressed encoding
// when allowCompress is true and the client accepts zstd or gzip.
func (c *CachedCodexCatalog) WriteHTTP(ctx *gin.Context, allowCompress bool) {
	ctx.Header("Content-Type", "application/json; charset=utf-8")
	ctx.Set("API_RESPONSE", c.raw)
	if allowCompress && len(c.raw) >= 1024 {
		ctx.Header("Vary", "Accept-Encoding")
		switch negotiateCodexEncoding(strings.Join(ctx.Request.Header.Values("Accept-Encoding"), ",")) {
		case "zstd":
			if body := c.compressedZstd(); len(body) > 0 {
				ctx.Header("Content-Encoding", "zstd")
				ctx.Status(http.StatusOK)
				_, _ = ctx.Writer.Write(body)
				return
			}
		case "gzip":
			if body := c.compressedGzip(); len(body) > 0 {
				ctx.Header("Content-Encoding", "gzip")
				ctx.Status(http.StatusOK)
				_, _ = ctx.Writer.Write(body)
				return
			}
		}
	}
	ctx.Status(http.StatusOK)
	_, _ = ctx.Writer.Write(c.raw)
}

func negotiateCodexEncoding(header string) string {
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

type codexCatalogCache struct {
	mu      sync.Mutex
	entries map[[32]byte]*CachedCodexCatalog
	order   [][32]byte
}

var defaultCodexCatalogCache = &codexCatalogCache{
	entries: make(map[[32]byte]*CachedCodexCatalog, maxCodexCatalogCacheEntries),
}

// GetOrBuildCodexCatalog returns the cached catalog for key, or builds and
// caches it on a miss.
func GetOrBuildCodexCatalog(key [32]byte, build func() ([]byte, error)) (*CachedCodexCatalog, error) {
	return defaultCodexCatalogCache.getOrBuild(key, build)
}

func (cc *codexCatalogCache) getOrBuild(key [32]byte, build func() ([]byte, error)) (*CachedCodexCatalog, error) {
	cc.mu.Lock()
	if entry, ok := cc.entries[key]; ok {
		cc.mu.Unlock()
		return entry, nil
	}
	cc.mu.Unlock()

	raw, err := build()
	if err != nil {
		return nil, err
	}
	entry := &CachedCodexCatalog{raw: append([]byte(nil), raw...)}

	cc.mu.Lock()
	defer cc.mu.Unlock()
	if existing, ok := cc.entries[key]; ok {
		return existing, nil
	}
	if len(cc.entries) >= maxCodexCatalogCacheEntries && len(cc.order) > 0 {
		oldest := cc.order[0]
		cc.order = cc.order[1:]
		delete(cc.entries, oldest)
	}
	cc.entries[key] = entry
	cc.order = append(cc.order, key)
	return entry, nil
}

// CodexCatalogKey hashes every input that affects the Codex client model
// catalog response so any change in models, capabilities, config or upstream
// catalog revision produces a distinct key.
func CodexCatalogKey(
	clientVersion string,
	catalogRevision uint64,
	optimizeMultiAgentV2 bool,
	enableApplyPatch bool,
	toolSearchEnabled bool,
	models []map[string]any,
	providersForModel func(string) []string,
	webSearch func(string) *bool,
	applyPatch func(string) bool,
	toolSearch func(string) bool,
) [32]byte {
	h := sha256.New()
	var buf [8]byte

	writeStr := func(s string) {
		binary.LittleEndian.PutUint64(buf[:], uint64(len(s)))
		_, _ = h.Write(buf[:])
		_, _ = h.Write([]byte(s))
	}
	writeBool := func(b bool) {
		if b {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}

	writeStr(clientVersion)
	binary.LittleEndian.PutUint64(buf[:], catalogRevision)
	_, _ = h.Write(buf[:])
	writeBool(HideClaudeFromCodex)
	writeBool(optimizeMultiAgentV2)
	writeBool(enableApplyPatch)
	writeBool(toolSearchEnabled)

	binary.LittleEndian.PutUint64(buf[:], uint64(len(models)))
	_, _ = h.Write(buf[:])
	for _, m := range models {
		id, _ := m["id"].(string)
		writeStr(id)
		if raw, err := json.Marshal(m); err == nil {
			binary.LittleEndian.PutUint64(buf[:], uint64(len(raw)))
			_, _ = h.Write(buf[:])
			_, _ = h.Write(raw)
		}
		if providersForModel != nil {
			providers := providersForModel(id)
			binary.LittleEndian.PutUint64(buf[:], uint64(len(providers)))
			_, _ = h.Write(buf[:])
			for _, p := range providers {
				writeStr(p)
			}
		}
		if webSearch != nil {
			ws := webSearch(id)
			if ws == nil {
				_, _ = h.Write([]byte{0})
			} else if *ws {
				_, _ = h.Write([]byte{2})
			} else {
				_, _ = h.Write([]byte{1})
			}
		}
		if applyPatch != nil {
			writeBool(applyPatch(id))
		}
		if toolSearch != nil {
			writeBool(toolSearch(id))
		}
	}

	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}
