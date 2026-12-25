package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestWireDump records exactly what the server sends upstream and returns to the
// client for a wide set of requests, so that two builds can be compared byte for
// byte. Use it for any change that must not alter traffic, such as an optimization
// or an upstream merge:
//
//	TPR_E2E_WIRE_DIR=/tmp/before go test ./internal/tpr/e2e/ -run TestWireDump   # old build
//	TPR_E2E_WIRE_DIR=/tmp/after  go test ./internal/tpr/e2e/ -run TestWireDump   # new build
//	diff -r /tmp/before /tmp/after
//
// Random IDs, times and signatures over them are replaced by placeholders.
const wireDirEnv = "TPR_E2E_WIRE_DIR"

type wireCase struct {
	name    string
	path    string
	headers map[string]string
	body    string
	stream  string // which reply the mock streams, by key of wireStreams
}

// wireMock records model requests and answers them with the case's stream.
type wireMock struct {
	*mock
	mu     sync.Mutex
	stream string
	seen   []string
}

func (m *wireMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	codex, claude := strings.Contains(r.URL.Path, "/responses"), strings.Contains(r.URL.Path, "/messages")
	if !codex && !claude {
		m.mock.ServeHTTP(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var dump strings.Builder
	fmt.Fprintf(&dump, "%s %s\n", r.Method, r.URL.RequestURI())
	names := make([]string, 0, len(r.Header))
	for name := range r.Header {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&dump, "%s: %s\n", name, strings.Join(r.Header[name], " | "))
	}
	fmt.Fprintf(&dump, "\n%s\n", raw)
	m.mu.Lock()
	m.seen = append(m.seen, dump.String())
	stream := m.stream
	m.mu.Unlock()

	var req struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(raw, &req)
	h := w.Header()
	if codex {
		h.Set("X-Codex-Primary-Used-Percent", "5")
		h.Set("X-Codex-Primary-Window-Minutes", "300")
		h.Set("X-Codex-Primary-Reset-After-Seconds", "3600")
	} else {
		h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.05")
		h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			h.Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":42}`)
			return
		}
		if !req.Stream {
			h.Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2}}`)
			return
		}
	}
	text := wireStream(codex, stream)
	h.Set("Content-Type", "text/event-stream")
	// Odd write sizes split events, lines and UTF-8 sequences across reads.
	step := len(text)
	if strings.HasSuffix(stream, "split") {
		step = 7
	}
	for len(text) > 0 {
		n := min(step, len(text))
		_, _ = io.WriteString(w, text[:n])
		w.(http.Flusher).Flush()
		text = text[n:]
	}
}

func wireStream(codex bool, kind string) string {
	events := buildClaudeStream(12)
	failed := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"
	extra := []string{
		"event: ping\ndata: {\"type\": \"ping\"}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"tool_1\",\"input\":{}}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"é\\\"}\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
	}
	if codex {
		events = buildCodexStream(12)
		failed = "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_1\",\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"boom\"}}}\n\n"
		extra = []string{
			": comment\n\n",
			"event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"item_id\":\"rs_1\",\"output_index\":1,\"summary_index\":0,\"delta\":\"thinking é\"}\n\n",
			"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"fc_1\",\"output_index\":2,\"delta\":\"{\\\"a\\\":1}\"}\n\n",
			"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":2,\"item\":{\"id\":\"fc_1\",\"type\":\"function_call\",\"status\":\"completed\",\"name\":\"tool_1\",\"call_id\":\"call_1\",\"arguments\":\"{\\\"a\\\":1}\"}}\n\n",
		}
	}
	at := len(events) - 3
	events = append(append(append([]string{}, events[:at]...), extra...), events[at:]...)
	switch strings.TrimSuffix(kind, "-split") {
	case "truncated":
		events = events[:6]
	case "failed":
		events = append(events[:6], failed)
	case "failed-first":
		events = []string{failed}
	case "incomplete":
		if codex {
			events[len(events)-1] = "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_1\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":2,\"total_tokens\":3}}}\n\n"
		}
	case "empty":
		events = nil
	case "badjson":
		events[4] = "event: x\ndata: {\"type\":\"response.output_text.delta\",\n\n"
	}
	text := strings.Join(events, "")
	switch strings.TrimSuffix(kind, "-split") {
	case "crlf":
		text = strings.ReplaceAll(text, "\n", "\r\n")
	case "no-final-blank":
		text = strings.TrimRight(text, "\n")
	case "data-only":
		text = regexp.MustCompile(`(?m)^event: .*\n`).ReplaceAllString(text, "")
	}
	return text
}

var (
	wireUUID   = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	wireStable = regexp.MustCompile(`^0199a2c4-`)
	wireVolat  = []*regexp.Regexp{
		regexp.MustCompile(`cch=[0-9a-f]+`),
		regexp.MustCompile(`cc_[a-z_]+=[^;"\\]+`),
		regexp.MustCompile(`\b20\d\d-\d\d-\d\dT[0-9:.]+(Z|[+-]\d\d:\d\d)`),
		regexp.MustCompile(`"created(_at)?":\d{10,}`),
		regexp.MustCompile(`(chatcmpl|resp|msg|req|call|toolu)[_-][0-9A-Za-z]{16,}`),
		regexp.MustCompile(`(?m)^(Date|Traceparent|Content-Length|X-Request-Id|X-Cpa-[A-Za-z-]+): .*$`),
	}
)

// normalizeWire replaces what differs between two runs of the same build.
func normalizeWire(text string) string {
	ids := map[string]string{}
	text = wireUUID.ReplaceAllStringFunc(text, func(id string) string {
		if wireStable.MatchString(id) {
			return id
		}
		if ids[id] == "" {
			ids[id] = fmt.Sprintf("<uuid-%d>", len(ids)+1)
		}
		return ids[id]
	})
	for _, re := range wireVolat {
		text = re.ReplaceAllString(text, "<volatile>")
	}
	return text
}

func TestWireDump(t *testing.T) {
	dir := os.Getenv(wireDirEnv)
	if dir == "" {
		t.Skipf("set %s to a folder to record traffic", wireDirEnv)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := &wireMock{mock: &mock{t: t, byTok: map[string]*account{}, polls: map[string]int{}, models: map[string]string{}}}
	for _, tok := range []string{"fake-codex-alice", "fake-codex-bob", "fake-codex-frank", "fake-claude-carol", "fake-claude-dave", "fake-claude-erin"} {
		m.byTok[tok] = &account{file: tok, token: tok, used: 10}
	}
	upstream := httptest.NewServer(m)
	defer upstream.Close()
	s := bootOn(t, upstream.URL, true)
	send := func(c wireCase) (int, http.Header, []byte) {
		req, err := http.NewRequest(http.MethodPost, s.base+c.path, strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+clientKey)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			raw = append(raw, []byte("\n<read error: "+err.Error()+">")...)
		}
		return resp.StatusCode, resp.Header, raw
	}
	s.waitFor("models to be served", func() bool {
		a, _, _ := send(wireCase{path: "/v1/responses", body: `{"model":"` + modelC + `","input":"hi","stream":true}`})
		b, _, _ := send(wireCase{path: "/v1/messages", body: `{"model":"` + modelA + `","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`})
		return a == 200 && b == 200
	})
	// Quota from the first replies has settled the routing by now.
	time.Sleep(300 * time.Millisecond)
	for _, c := range wireCases() {
		m.mu.Lock()
		m.seen, m.stream = nil, c.stream
		m.mu.Unlock()
		code, header, raw := send(c)
		var out strings.Builder
		m.mu.Lock()
		for i, seen := range m.seen {
			fmt.Fprintf(&out, "=== upstream request %d\n%s\n", i+1, seen)
		}
		m.mu.Unlock()
		fmt.Fprintf(&out, "=== response %d %s\n%s\n", code, header.Get("Content-Type"), raw)
		name := strings.NewReplacer("/", "_", " ", "-").Replace(c.name)
		if err := os.WriteFile(filepath.Join(dir, name+".txt"), []byte(normalizeWire(out.String())), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func codexHeaders(id string) map[string]string {
	return map[string]string{
		"User-Agent": "codex_cli_rs/0.177.0 (Ubuntu 24.4.0; x86_64) xterm-256color", "Originator": "codex_cli_rs",
		"Session_id": id, "Thread_id": id, "Accept": "text/event-stream",
		"X-Codex-Turn-Metadata": `{"session_id":"` + id + `","thread_id":"` + id + `","turn_id":"0199a2c4-1111-7000-8000-000000000001","sandbox":"none"}`,
	}
}

func claudeHeaders(id string) map[string]string {
	return map[string]string{
		"User-Agent": "claude-cli/2.1.177 (external, cli)", "X-App": "cli", "Anthropic-Version": "2023-06-01",
		"Anthropic-Beta":           "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14",
		"X-Claude-Code-Session-Id": id, "X-Stainless-Lang": "js", "X-Stainless-Runtime": "node",
	}
}

// edit applies changes to a JSON object body; a nil value removes the member.
func edit(body []byte, changes map[string]any) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		panic(err)
	}
	for k, v := range changes {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(m)
	return strings.TrimSpace(buf.String())
}

func wireCases() []wireCase {
	var cases []wireCase
	n := 100
	add := func(c wireCase) { cases = append(cases, c) }
	nextID := func() string { n++; return sessionID(n) }
	obj := func(raw string) any {
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			panic(raw + ": " + err.Error())
		}
		return v
	}

	// Codex, as Codex CLI sends it.
	codexCLI := func(name, stream string, changes map[string]any, headers map[string]string) {
		id := nextID()
		h := codexHeaders(id)
		for k, v := range headers {
			h[k] = v
		}
		add(wireCase{name: "codex " + name, path: "/v1/responses", headers: h, body: edit(codexBody(n, 40), changes), stream: stream})
	}
	for _, stream := range []string{"", "split", "crlf", "crlf-split", "no-final-blank", "data-only", "data-only-split", "truncated", "failed", "failed-split", "failed-first", "incomplete", "incomplete-split", "empty", "badjson"} {
		codexCLI("stream "+stream, stream, nil, nil)
	}
	codexCLI("large", "", map[string]any{"metadata": obj(`{"a":"b"}`)}, nil)
	codexCLI("nonstream", "", map[string]any{"stream": false}, nil)
	codexCLI("nonstream failed", "failed", map[string]any{"stream": false}, nil)
	codexCLI("effort xhigh", "", map[string]any{"reasoning": obj(`{"effort":"xhigh"}`)}, nil)
	codexCLI("effort bogus", "", map[string]any{"reasoning": obj(`{"effort":"bogus","summary":"none"}`)}, nil)
	codexCLI("no reasoning", "", map[string]any{"reasoning": nil, "include": nil}, nil)
	codexCLI("model suffix", "", map[string]any{"model": modelC + "(high)"}, nil)
	codexCLI("priority tier", "", map[string]any{"service_tier": "priority"}, nil)
	codexCLI("fast tier", "", map[string]any{"service_tier": "fast"}, nil)
	codexCLI("previous response", "", map[string]any{"previous_response_id": "resp_abc"}, nil)
	codexCLI("sampling and limits", "", map[string]any{"temperature": 0.5, "top_p": 0.9, "max_output_tokens": 100, "truncation": "auto", "user": "u"}, nil)
	codexCLI("builtin tools", "", map[string]any{"tools": obj(`[{"type":"web_search_preview"},{"type":"image_generation"},{"type":"custom","name":"apply_patch","format":{"type":"grammar","syntax":"lark","definition":"start: \"x\""}},{"type":"local_shell"}]`), "tool_choice": obj(`{"type":"web_search_preview"}`)}, nil)
	codexCLI("odd input", "", map[string]any{"input": obj(`[{"type":"message","role":"system","content":"be brief"},{"role":"user","content":"hi é \u2028 \"q\""},{"type":"function_call_output","call_id":"orphan","output":"lost"},{"type":"function_call","name":"tool_1","arguments":"","call_id":"call_1"},{"type":"function_call_output","call_id":"call_1","output":[{"type":"input_text","text":"x"}]},{"type":"custom_tool_call","name":"apply_patch","call_id":"call_2","input":"*** Begin Patch"},{"type":"custom_tool_call_output","call_id":"call_2","output":"ok"},{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"not-valid"},{"type":"reasoning","summary":[],"encrypted_content":""},{"type":"item_reference","id":"msg_9"},{"type":"message","id":"bad id!","role":"assistant","content":[{"type":"output_text","text":"y"}]}]`)}, nil)
	codexCLI("string input", "", map[string]any{"input": "just text"}, nil)
	codexCLI("empty input", "", map[string]any{"input": []any{}}, nil)
	codexCLI("no instructions", "", map[string]any{"instructions": nil}, nil)
	codexCLI("compaction items", "", map[string]any{"input": obj(`[{"role":"user","content":"a"},{"type":"compaction","encrypted_content":"abc"},{"type":"compaction_summary","encrypted_content":"abc"},{"role":"user","content":"b"}]`)}, nil)
	codexCLI("subagent", "", nil, map[string]string{"X-Openai-Subagent": "review", "X-Codex-Parent-Thread-Id": sessionID(7)})
	codexCLI("client metadata", "", map[string]any{"client_metadata": obj(`{"x-codex-installation-id":"0199a2c4-2222-7000-8000-000000000001"}`)}, nil)
	add(wireCase{name: "codex plain client", path: "/v1/responses", body: `{"model":"` + modelC + `","input":"hi","stream":true}`})
	add(wireCase{name: "codex plain client pretty", path: "/v1/responses", body: "{\n  \"stream\" : true ,\n  \"model\" : \"" + modelC + "\" ,\n  \"input\" : [ { \"role\" : \"user\" , \"content\" : \"hi\" } ]\n}\n"})
	add(wireCase{name: "codex duplicate keys", path: "/v1/responses", body: `{"model":"` + modelC + `","input":"one","stream":true,"input":"two","reasoning":{"effort":"low"},"reasoning":{"effort":"high"}}`})
	add(wireCase{name: "codex escaped keys", path: "/v1/responses", body: `{"model":"` + modelC + `","\u0069nput":"hi","stream":true}`})
	add(wireCase{name: "codex malformed", path: "/v1/responses", body: `{"model":"` + modelC + `","input":[`})
	add(wireCase{name: "codex unknown model", path: "/v1/responses", body: `{"model":"nope","input":"hi","stream":true}`})
	for _, stream := range []string{"", "split", "failed", "incomplete"} {
		add(wireCase{name: "chat to codex " + stream, path: "/v1/chat/completions", stream: stream, body: `{"model":"` + modelC + `","stream":true,"stream_options":{"include_usage":true},"reasoning_effort":"high","messages":[{"role":"system","content":"s"},{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"tool_1","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"r"}],"tools":[{"type":"function","function":{"name":"tool_1","parameters":{"type":"object"}}}]}`})
		add(wireCase{name: "messages to codex " + stream, path: "/v1/messages", stream: stream, headers: claudeHeaders(nextID()), body: edit(claudeBody(n, 60), map[string]any{"model": modelC})})
	}
	add(wireCase{name: "chat to codex nonstream", path: "/v1/chat/completions", body: `{"model":"` + modelC + `","messages":[{"role":"user","content":"hi"}]}`})
	add(wireCase{name: "codex compact", path: "/v1/responses/compact", headers: codexHeaders(nextID()), body: edit(codexBody(n, 40), map[string]any{"stream": nil, "store": nil})})

	// Claude, as Claude Code sends it.
	claudeCode := func(name, stream string, changes map[string]any, headers map[string]string) {
		id := nextID()
		h := claudeHeaders(id)
		for k, v := range headers {
			h[k] = v
		}
		add(wireCase{name: "claude " + name, path: "/v1/messages?beta=true", headers: h, body: edit(claudeBody(n, 70), changes), stream: stream})
	}
	for _, stream := range []string{"", "split", "crlf", "crlf-split", "no-final-blank", "data-only", "truncated", "failed", "failed-split", "failed-first", "empty", "badjson"} {
		claudeCode("stream "+stream, stream, nil, nil)
	}
	hour := `{"type":"ephemeral","ttl":"1h"}`
	claudeCode("nonstream", "", map[string]any{"stream": false}, nil)
	claudeCode("effort", "", map[string]any{"output_config": obj(`{"effort":"high"}`)}, nil)
	claudeCode("effort max", "", map[string]any{"output_config": obj(`{"effort":"max"}`)}, nil)
	claudeCode("thinking budget", "", map[string]any{"thinking": obj(`{"type":"enabled","budget_tokens":4000}`)}, nil)
	claudeCode("thinking disabled", "", map[string]any{"thinking": obj(`{"type":"disabled"}`)}, nil)
	claudeCode("no thinking", "", map[string]any{"thinking": nil}, nil)
	claudeCode("model suffix", "", map[string]any{"model": modelA + "(8000)"}, nil)
	claudeCode("forced tool", "", map[string]any{"tool_choice": obj(`{"type":"tool","name":"tool_1"}`)}, nil)
	claudeCode("sampling", "", map[string]any{"temperature": 0.3, "top_p": 0.5, "top_k": 5, "thinking": nil}, nil)
	claudeCode("fast", "", map[string]any{"speed": "fast"}, nil)
	claudeCode("betas in body", "", map[string]any{"betas": []string{"context-1m-2025-08-07"}}, nil)
	claudeCode("context management", "", map[string]any{"context_management": obj(`{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`)}, nil)
	claudeCode("one hour cache", "", map[string]any{"system": obj(`[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude.","cache_control":` + hour + `},{"type":"text","text":"more","cache_control":` + hour + `}]`)}, nil)
	claudeCode("mixed ttl", "", map[string]any{"system": obj(`[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}},{"type":"text","text":"b","cache_control":` + hour + `}]`)}, nil)
	claudeCode("many breakpoints", "", map[string]any{"messages": obj(`[{"role":"user","content":[{"type":"text","text":"1","cache_control":{"type":"ephemeral"}},{"type":"text","text":"2","cache_control":{"type":"ephemeral"}},{"type":"text","text":"3","cache_control":{"type":"ephemeral","ttl":"1h"}},{"type":"text","text":"4","cache_control":{"type":"ephemeral"}}]}]`)}, nil)
	claudeCode("system string", "", map[string]any{"system": "You are Claude Code, Anthropic's official CLI for Claude."}, nil)
	claudeCode("billing header", "", map[string]any{"system": obj(`[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.177.abc; cc_entrypoint=cli; cch=00000;"},{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude.","cache_control":{"type":"ephemeral"}}]`)}, nil)
	claudeCode("no system or tools", "", map[string]any{"system": nil, "tools": nil}, nil)
	claudeCode("mid system message", "", map[string]any{"messages": obj(`[{"role":"user","content":"a"},{"role":"system","content":"mid"},{"role":"assistant","content":"b"},{"role":"user","content":[{"type":"text","text":""},{"type":"text","text":"c é"}]}]`)}, nil)
	claudeCode("probe", "", map[string]any{"max_tokens": 1, "messages": obj(`[{"role":"user","content":"quota"}]`), "system": nil, "tools": nil, "thinking": nil}, nil)
	claudeCode("title helper", "", map[string]any{"messages": obj(`[{"role":"user","content":[{"type":"text","text":"<session>\nhello\n</session>"}]}]`), "tools": []any{}, "system": obj(`[{"type":"text","text":"Generate a concise, sentence-case title (3-7 words) that captures the main topic or goal of this coding session."}]`), "output_config": obj(`{"format":{"type":"json_schema","schema":{"type":"object","properties":{"title":{"type":"string"}},"required":["title"],"additionalProperties":false}}}`)}, nil)
	claudeCode("subagent", "", nil, map[string]string{"X-Claude-Code-Agent-Id": "agent-7"})
	claudeCode("subagent one hour", "", map[string]any{"system": obj(`[{"type":"text","text":"sub","cache_control":` + hour + `}]`)}, map[string]string{"X-Claude-Code-Agent-Id": "agent-7"})
	claudeCode("server tools", "", map[string]any{"tools": obj(`[{"type":"web_search_20260209","name":"web_search","max_uses":3},{"name":"mcp__x__y","description":"d","input_schema":{"type":"object","properties":{"bad key!":{"type":"string"}}}},{"type":"advisor_20260301","name":"advisor","model":"claude-opus-5-6"}]`)}, nil)
	claudeCode("odd blocks", "", map[string]any{"messages": obj(`[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":""},{"type":"thinking","thinking":"t","signature":"bad"},{"type":"redacted_thinking","data":"abc"},{"type":"tool_use","id":"bad id/1","name":"tool_1","input":{}},{"type":"server_tool_use","id":"srvtoolu_1","name":"advisor","input":{}},{"type":"advisor_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"advisor_result","text":"t"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"bad id/1","content":[{"type":"text","text":"r"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}],"is_error":true}]}]`)}, nil)
	plain := `{"model":"` + modelA + `","max_tokens":64,"stream":true,"system":"be brief","messages":[{"role":"user","content":"hi"}]}`
	add(wireCase{name: "claude plain client", path: "/v1/messages", body: plain})
	add(wireCase{name: "claude plain client tools", path: "/v1/messages", body: edit([]byte(plain), map[string]any{"tools": benchTools(3, "input_schema"), "temperature": 0.2, "thinking": obj(`{"type":"enabled","budget_tokens":2000}`)})})
	add(wireCase{name: "claude plain client user id", path: "/v1/messages", body: edit([]byte(plain), map[string]any{"metadata": obj(`{"user_id":"me"}`)})})
	add(wireCase{name: "claude plain client pretty", path: "/v1/messages", body: "{\n \"stream\" : true ,\n \"max_tokens\" : 64 , \"model\" : \"" + modelA + "\" ,\n \"messages\" : [ { \"role\" : \"user\" , \"content\" : \"hi\" } ]\n}\n"})
	add(wireCase{name: "claude duplicate keys", path: "/v1/messages", headers: claudeHeaders(nextID()), body: `{"model":"` + modelA + `","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"one"}],"messages":[{"role":"user","content":"two"}],"thinking":{"type":"disabled"},"thinking":{"type":"adaptive"}}`})
	add(wireCase{name: "claude malformed", path: "/v1/messages", body: `{"model":"` + modelA + `","messages":[`})
	add(wireCase{name: "claude count tokens", path: "/v1/messages/count_tokens?beta=true", headers: claudeHeaders(nextID()), body: edit(claudeBody(n, 60), map[string]any{"stream": nil, "max_tokens": nil})})
	for _, stream := range []string{"", "split", "failed", "truncated"} {
		add(wireCase{name: "chat to claude " + stream, path: "/v1/chat/completions", stream: stream, body: `{"model":"` + modelA + `","stream":true,"max_tokens":50,"reasoning_effort":"medium","messages":[{"role":"system","content":"s"},{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"tool_1","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"r"}],"tools":[{"type":"function","function":{"name":"tool_1","parameters":{"type":"object"}}}]}`})
		add(wireCase{name: "responses to claude " + stream, path: "/v1/responses", stream: stream, headers: codexHeaders(nextID()), body: edit(codexBody(n, 40), map[string]any{"model": modelA})})
	}
	// Warm conversations: the same session again, so cached state is used too.
	for i := range 3 {
		h := claudeHeaders(sessionID(50))
		add(wireCase{name: fmt.Sprintf("claude warm %d", i), path: "/v1/messages?beta=true", headers: h, body: string(claudeBody(50, 60+10*i))})
		add(wireCase{name: fmt.Sprintf("codex warm %d", i), path: "/v1/responses", headers: codexHeaders(sessionID(51)), body: string(codexBody(51, 40+10*i))})
	}

	// Long Codex histories with the items that a request step changes, removes or
	// takes a decision from.
	envelope := append([]byte{0x80}, bytes.Repeat([]byte{7}, 8+16+64+32)...)
	signed := base64.RawURLEncoding.EncodeToString(envelope)
	history := []string{
		`{"type":"message","id":"msg_1","role":"user","content":[{"type":"input_text","text":"` + strings.Repeat(`say \"hi\" \u00e9\n`, 200) + `"}]}`,
		`{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"s"}],"encrypted_content":"` + signed + `"}`,
		`{"type":"function_call","id":"fc_1","name":"tool_1","arguments":"{\"path\":\"a\"}","call_id":"call_1"}`,
		`{"type":"function_call_output","call_id":"call_1","output":"` + strings.Repeat("line\n", 400) + `"}`,
		`{"type":"custom_tool_call","id":"ctc_1","name":"apply_patch","input":"*** Begin Patch","call_id":"call_2"}`,
		`{"type":"custom_tool_call_output","call_id":"call_2","output":[{"type":"input_text","text":"ok"}]}`,
	}
	for _, special := range []struct{ name, item string }{
		{"plain", `{"role":"user","content":"next"}`},
		{"foreign ids", `{"type":"message","id":"item.1","role":"assistant","content":[{"type":"output_text","text":"x"}]}`},
		{"unsigned reasoning", `{"type":"reasoning","id":"rs_2","summary":[],"content":[{"type":"reasoning_text","text":"t"}]}`},
		{"web search", `{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"q"}}`},
		{"effort update", `{"type":"configuration_update","reasoning":{"effort":"low"}}`},
		{"additional tools", `{"type":"additional_tools","role":"developer","tools":[{"type":"image_generation","complexity":"high"},{"type":"function","name":"wait","parameters":{"type":"object","properties":{"timeout_ms":{"type":"number"}}}}]}`},
		{"system message", `{"type":"message","role":"system","content":"be brief"}`},
		{"audio", `{"type":"message","role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAAA","format":"mp3"}}]}`},
		{"compaction", `{"type":"compaction","encrypted_content":"abc"}`},
		{"orphan output", `{"type":"function_call_output","output":"lost"}`},
		{"breakpoint", `{"type":"message","role":"user","content":[{"type":"input_text","text":"x","prompt_cache_breakpoint":{"type":"a"}}]}`},
	} {
		items := append(append([]string{history[0], special.item}, history[1:]...), special.item, history[0])
		body := `{"model":"` + modelC + `","instructions":"be good","input":[` + strings.Join(items, ",") + `],"tools":[{"type":"function","name":"tool_1","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}],"tool_choice":"auto","parallel_tool_calls":true,"reasoning":{"effort":"medium","summary":"auto"},"store":false,"stream":true,"include":["reasoning.encrypted_content"],"prompt_cache_key":"` + sessionID(60) + `"}`
		h := codexHeaders(nextID())
		add(wireCase{name: "codex history " + special.name, path: "/v1/responses", headers: h, body: body})
		lite := codexHeaders(nextID())
		lite["X-Openai-Internal-Codex-Responses-Lite"] = "true"
		add(wireCase{name: "codex history lite " + special.name, path: "/v1/responses", headers: lite, body: strings.ReplaceAll(body, `},{"type"`, "} ,\n {\"type\"")})
	}
	return cases
}
