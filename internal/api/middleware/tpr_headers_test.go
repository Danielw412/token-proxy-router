package middleware

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

func TestTPRSizeBuffer(t *testing.T) {
	body := strings.Repeat("x", 5000)
	for name, tc := range map[string]struct {
		length int64
		exact  bool
	}{
		"known length":   {5000, true},
		"unknown length": {-1, false},
		"wrong length":   {10, false},
		"huge length":    {maxErrorOnlyCapturedRequestBodyBytes + 1, false},
	} {
		c := &deferredRequestBodyCapture{body: io.NopCloser(iotest.HalfReader(strings.NewReader(body))), contentLength: tc.length}
		if got, err := io.ReadAll(c); err != nil || string(got) != body {
			t.Fatalf("%s: read %d bytes, %v", name, len(got), err)
		}
		if c.memBuf.String() != body {
			t.Errorf("%s: captured %d bytes", name, c.memBuf.Len())
		}
		if tc.exact && c.memBuf.Cap() > 6000 {
			t.Errorf("%s: the buffer grew to %d bytes", name, c.memBuf.Cap())
		}
		if !tc.exact && c.memBuf.Cap() > 20000 {
			t.Errorf("%s: %d bytes were set aside", name, c.memBuf.Cap())
		}
	}
}

func TestTPRSameHeaders(t *testing.T) {
	captured := map[string][]string{"A": {"1"}, "B": {"1", "2"}, "Removed": {"x"}}
	for name, tc := range map[string]struct {
		captured map[string][]string
		current  http.Header
		want     bool
	}{
		"nothing captured yet":  {nil, http.Header{}, false},
		"equal":                 {captured, http.Header{"A": {"1"}, "B": {"1", "2"}, "Removed": {"x"}}, true},
		"a header was removed":  {captured, http.Header{"A": {"1"}}, true}, // a capture never drops headers
		"a header was added":    {captured, http.Header{"A": {"1"}, "C": {"1"}}, false},
		"a value changed":       {captured, http.Header{"A": {"2"}}, false},
		"a value was added":     {captured, http.Header{"A": {"1", "2"}}, false},
		"an empty value is new": {captured, http.Header{"C": nil}, false},
	} {
		if got := tprSameHeaders(tc.captured, tc.current); got != tc.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
