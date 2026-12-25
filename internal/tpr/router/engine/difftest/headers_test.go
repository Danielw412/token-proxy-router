package difftest

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
)

var sessionNames = []string{
	"X-Claude-Code-Session-Id", "X-Claude-Code-Agent-Id", "X-Claude-Code-Parent-Agent-Id",
	"Session-Id", "Session_id", "Thread-Id", "Thread_id", turnHeader, "X-Codex-Parent-Thread-Id", "X-Openai-Subagent",
	"X-Http-Session-Id", "X-Session-ID", "X-Session-Affinity", "X-Slot-Session-Id", "X-Task-ID", "X-Conversation-Id",
	"X-Thread-Id", "X-Client-Request-Id", "X-Parent-ID", "X-Parent-Session-ID", "X-Parent-Session-Affinity",
	"X-Parent-Slot-Session-Id", "X-Parent-Task-ID", "X-Parent-Conversation-Id", "X-Parent-Thread-Id",
	// Near misses.
	"X-Session", "X-Session-Idx", "Session.id", "X-Stainless-Lang", "Thread", "X-Codex-Turn-State", "",
}

const turnHeader = "X-Codex-Turn-Metadata"

var quotaNames = []string{
	"x-codex-primary-used-percent", "x-codex-primary-window-minutes", "x-codex-primary-reset-at", "x-codex-primary-reset-after-seconds",
	"x-codex-secondary-used-percent", "x-codex-secondary-window-minutes", "x-codex-secondary-reset-at", "x-codex-secondary-reset-after-seconds",
	"x-codex-limit-reached", "x-codex-allowed", "x-codex-plan-type",
	"anthropic-ratelimit-unified-5h-status", "anthropic-ratelimit-unified-5h-utilization", "anthropic-ratelimit-unified-5h-reset",
	"anthropic-ratelimit-unified-7d-status", "anthropic-ratelimit-unified-7d-utilization", "anthropic-ratelimit-unified-7d-reset",
	"anthropic-ratelimit-unified-overage-status", "x-codex-primary", "anthropic-version", "",
}

// spell writes a header name in one of the ways a case-insensitive match accepts,
// or in one it does not.
func spell(name string, how byte) string {
	switch how % 9 {
	case 0:
		return strings.ToLower(name)
	case 1:
		return strings.ToUpper(name)
	case 2:
		return name
	case 3: // letters that Unicode folds to s and k
		return strings.NewReplacer("s", "ſ", "k", "\u212a").Replace(strings.ToLower(name))
	case 4: // a letter that lowercases to i, but does not fold to it
		return strings.Replace(name, "i", "İ", 1)
	case 5:
		return " " + name + "\t"
	case 6:
		return strings.Replace(name, "e", "é", 1)
	}
	return http.CanonicalHeaderKey(name)
}

// oneSpelling keeps one of the headers that match the same name. The original read
// whichever came first in map order, so any of them is right; the engine now always
// takes the first in byte order that has a value.
func oneSpelling(headers map[string][]string, same func(a, b string) bool, usable func(name string, values []string) bool) map[string][]string {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	slices.Sort(names)
	out := map[string][]string{}
	for _, name := range names {
		taken := false
		for kept := range out {
			taken = taken || same(kept, name)
		}
		if !taken && usable(name, headers[name]) {
			out[name] = headers[name]
		}
	}
	return out
}

func compareSession(t *testing.T, headers map[string][]string, metadata map[string]any) {
	t.Helper()
	one := oneSpelling(headers, strings.EqualFold, func(name string, values []string) bool {
		if strings.EqualFold(name, turnHeader) {
			return len(values) > 0 && strings.TrimSpace(values[0]) != ""
		}
		return slices.ContainsFunc(values, func(v string) bool { return normalizeID(v) != "" })
	})
	want, wantOK := ExtractSession(one, metadata)
	got, gotOK := engine.ExtractSession(headers, metadata)
	if wantOK != gotOK || want != SessionRef(got) {
		t.Fatalf("headers %q\nmetadata %q\nold %+v %v\nnew %+v %v", headers, metadata, want, wantOK, got, gotOK)
	}
}

func compareQuota(t *testing.T, headers map[string][]string) {
	t.Helper()
	at := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	one := oneSpelling(headers, func(a, b string) bool {
		return strings.ToLower(strings.TrimSpace(a)) == strings.ToLower(strings.TrimSpace(b))
	}, func(_ string, values []string) bool { return len(values) > 0 })
	check := func(name string, want Quota, wantOK bool, got engine.Quota, gotOK bool) {
		a, _ := json.Marshal(want)
		b, _ := json.Marshal(got)
		if wantOK != gotOK || string(a) != string(b) {
			t.Fatalf("%s headers %q\nold %s %v\nnew %s %v", name, headers, a, wantOK, b, gotOK)
		}
	}
	want, wantOK := ParseQuotaHeaders(one, at)
	got, gotOK := engine.ParseQuotaHeaders(headers, at)
	check("codex", want, wantOK, got, gotOK)
	want, wantOK = ParseClaudeQuotaHeaders(one, at)
	got, gotOK = engine.ParseClaudeQuotaHeaders(headers, at)
	check("claude", want, wantOK, got, gotOK)
}

func TestExtractSessionMatchesReference(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	one := func(from []string) string { return from[r.IntN(len(from))] }
	values := []string{"s1", "s1", "s2", "t1", "p1", " s1 ", "main", "root", "false", "FALSE", "0", "review", "", " ", "a\x00b", "a\nb", "\u0085x", "é", "é\x7f", "a\xffb", strings.Repeat("x", 256), strings.Repeat("x", 257), " " + strings.Repeat("x", 256)}
	keys := []string{"session_id", "thread_id", "parent_thread_id", "forked_from_thread_id", "forked_from_id", "agent_name", "subagent_kind",
		"Session_Id", "turn_id", `\u0073ession_id`, `thread\u005fid`, `\u0066orked_from_id`, "sandbox", `path\\users`}
	turnValues := []string{`"s1"`, `"s2"`, `"t1"`, `"p1"`, `"main"`, `"/root/explorer"`, `"/root"`, `"thread_spawn"`, `"\u0073\u0031"`, `"a\u0000"`, `""`, `null`, `1`, `1e999`, `true`, `["s1"]`, `{"session_id":"nested"}`, `"C:\\users"`}
	turn := func() string {
		var b strings.Builder
		b.WriteString("{")
		for i := range r.IntN(6) {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `"%s":%s`, one(keys), one(turnValues))
		}
		b.WriteString("}")
		s := b.String()
		switch r.IntN(12) {
		case 0:
			s = s[:r.IntN(len(s)+1)]
		case 1:
			s += "x"
		case 2:
			s = " " + s + " "
		case 3:
			s = one([]string{"null", "[]", `"session_id"`, "", "{", `{"session_id"}`, "1"})
		}
		return s
	}
	for range 20000 {
		headers := map[string][]string{"User-Agent": {"x"}, "Accept": nil}
		for range r.IntN(7) {
			name := sessionNames[r.IntN(len(sessionNames))]
			value := func() string {
				if name == turnHeader {
					return turn()
				}
				return one(values)
			}
			list := []string{value()}
			switch r.IntN(8) {
			case 0:
				list = append(list, value())
			case 1:
				list = nil
			}
			how := byte(7)
			if r.IntN(3) == 0 {
				how = byte(r.IntN(9))
			}
			headers[spell(name, how)] = list
		}
		var metadata map[string]any
		if r.IntN(2) == 0 {
			metadata = map[string]any{}
			for _, key := range []string{"canonical_session_id", "parent_session_id", "execution_session_id", "derived_session_id"} {
				switch r.IntN(4) {
				case 0:
					metadata[key] = one(values)
				case 1:
					metadata[key] = 7
				}
			}
		}
		compareSession(t, headers, metadata)
	}
}

func TestQuotaHeadersMatchReference(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	values := []string{"0", "12", "99.5", "100", "250", "-3", "0.42", "1", "300", "10080", "720", "721", "3600", "1793000000", "1793000000.25", "1793000000000",
		"NaN", "Inf", "1e400", "x", "", " 15 ", "true", "True", "false", "rejected", "REJECTED", "allowed", "2026-10-25T00:00:00Z", "2026-10-25T00:00:00+02:00", "plus"}
	for range 20000 {
		headers := map[string][]string{"Date": {"x"}, "Content-Type": {"text/event-stream"}}
		for range r.IntN(12) {
			how := byte(7)
			if r.IntN(3) == 0 {
				how = byte(r.IntN(9))
			}
			list := []string{values[r.IntN(len(values))]}
			switch r.IntN(10) {
			case 0:
				list = append(list, values[r.IntN(len(values))])
			case 1:
				list = nil
			}
			headers[spell(quotaNames[r.IntN(len(quotaNames))], how)] = list
		}
		compareQuota(t, headers)
	}
}

// fuzzHeaders turns fuzz input into headers: each byte of picks chooses a name and a
// spelling, each line of values is the value. An extra header has any name at all.
func fuzzHeaders(names []string, picks []byte, values, extraName, extraValue string) map[string][]string {
	headers := map[string][]string{extraName: {extraValue}}
	lines := strings.Split(values, "\n")
	for i, p := range picks {
		name := spell(names[int(p)%len(names)], p/byte(len(names)))
		headers[name] = append(headers[name], lines[i%len(lines)])
	}
	return headers
}

func FuzzExtractSession(f *testing.F) {
	turn := func(raw string) []byte { return []byte{byte(slices.Index(sessionNames, turnHeader)), 4, 6} }
	for _, raw := range []string{
		`{"session_id":"s1","thread_id":"t3","subagent_kind":"thread_spawn","agent_name":"/root/explorer"}`,
		`{"session_id":"s1","thread_id":"t4","forked_from_thread_id":"s1"}`, `{"\u0073ession_id":"s1","parent_thread_id":"p"}`,
		`{"session_id":"s1","session_id":2}`, `{"forked_from_id":"x"`, `{"thread_id":"\ud800"}`,
	} {
		f.Add(turn(raw), raw+"\ns1\nt1", "User-Agent", "x", "", "", "", "")
	}
	f.Add([]byte{0, 1, 2}, "c1\na7\na3", "", "", "", "", "", "")
	f.Add([]byte{11, 19}, "g1\ng0", "x-session-id", "g2", "claude:c", "claude:p", "ws", "d")
	f.Fuzz(func(t *testing.T, picks []byte, values, extraName, extraValue, canonical, parent, execution, derived string) {
		if len(picks) > 40 {
			return
		}
		metadata := map[string]any{}
		for key, value := range map[string]string{"canonical_session_id": canonical, "parent_session_id": parent, "execution_session_id": execution, "derived_session_id": derived} {
			if value != "" {
				metadata[key] = value
			}
		}
		compareSession(t, fuzzHeaders(sessionNames, picks, values, extraName, extraValue), metadata)
	})
}

func FuzzQuotaHeaders(f *testing.F) {
	f.Add([]byte{0, 1, 2, 4, 5, 7, 8, 9, 10}, "12\n300\n1793000000\n40\n10080\n3600\ntrue\nfalse\nplus", "Date", "x")
	f.Add([]byte{11, 12, 13, 14, 15, 16}, "rejected\n0.4\n1793000000\nallowed\n0.1\n2026-10-25T00:00:00Z", "", "")
	f.Fuzz(func(t *testing.T, picks []byte, values, extraName, extraValue string) {
		if len(picks) > 40 {
			return
		}
		compareQuota(t, fuzzHeaders(quotaNames, picks, values, extraName, extraValue))
	})
}
