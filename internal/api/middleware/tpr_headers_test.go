package middleware

import (
	"net/http"
	"testing"
)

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
