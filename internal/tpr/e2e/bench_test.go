package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These benchmarks measure what one request costs the server: CPU time, memory
// allocated and added latency. The client and the mock upstream run in a child
// process, so the figures and any profile taken with -cpuprofile are the
// server's alone.
//
//	go test ./internal/tpr/e2e/ -run '^$' -bench Proxy -benchtime 200x
//
// ns/op depends on the machine's load. cpu-us/op and B/op barely do, so compare
// those first.

const benchHelperEnv = "TPR_E2E_BENCH_HELPER"

// benchWrapEnv holds a command to start the child with, for example to keep it out of
// the way of a load that is meant to slow down only the server:
//
//	TPR_E2E_BENCH_WRAP="systemd-run --user --scope -q -p CPUWeight=10000"
const benchWrapEnv = "TPR_E2E_BENCH_WRAP"

// benchLoad is one run the parent asks the child for.
type benchLoad struct {
	Base        string
	Kind        string // codex or claude
	Requests    int
	Concurrency int
	Sessions    int
	BodyKB      int
	// PaceUS is the time between two events, as a model produces them. 0 sends
	// the reply as fast as the server takes it.
	PaceUS int
}

type benchResult struct {
	TTFB   []int64 // microseconds to the first body byte
	Total  []int64 // microseconds to the end of the reply
	Errors []string
}

// TestBenchHelper is the child process. It is not a test.
func TestBenchHelper(t *testing.T) {
	if os.Getenv(benchHelperEnv) == "" {
		t.Skip("only runs as the benchmarks' child process")
	}
	m := &mock{t: t, byTok: map[string]*account{}, polls: map[string]int{}, models: map[string]string{}}
	for _, tok := range []string{"fake-codex-alice", "fake-codex-bob", "fake-codex-frank", "fake-claude-carol", "fake-claude-dave", "fake-claude-erin"} {
		m.byTok[tok] = &account{file: tok, token: tok, used: 10}
	}
	srv := httptest.NewServer(streamingMock{m})
	defer srv.Close()
	fmt.Printf("\nURL %s\n", srv.URL)
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<20)
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 256}}
	for in.Scan() {
		var load benchLoad
		if err := json.Unmarshal(in.Bytes(), &load); err != nil {
			t.Fatal(err)
		}
		benchPace.Store(int64(load.PaceUS))
		out, _ := json.Marshal(runLoad(client, load))
		fmt.Printf("\nRESULT %s\n", out)
	}
}

// streamingMock answers streamed model requests like the providers do, one small
// event per token group, and leaves everything else to the ordinary mock.
type streamingMock struct{ *mock }

// benchPace is the running load's PaceUS.
var benchPace atomic.Int64

var (
	codexStream  = buildCodexStream(300)
	claudeStream = buildClaudeStream(300)
)

func (m streamingMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var stream []string
	h := w.Header()
	switch {
	case strings.HasSuffix(r.URL.Path, "/responses"):
		stream = codexStream
		h.Set("X-Codex-Primary-Used-Percent", "5")
		h.Set("X-Codex-Primary-Window-Minutes", "300")
		h.Set("X-Codex-Primary-Reset-After-Seconds", "3600")
		h.Set("X-Codex-Secondary-Used-Percent", "10")
		h.Set("X-Codex-Secondary-Window-Minutes", "10080")
		h.Set("X-Codex-Secondary-Reset-After-Seconds", "259200")
	case strings.HasSuffix(r.URL.Path, "/messages"):
		stream = claudeStream
		h.Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.05")
		h.Set("Anthropic-Ratelimit-Unified-5h-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		h.Set("Anthropic-Ratelimit-Unified-5h-Status", "allowed")
		h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "0.1")
		h.Set("Anthropic-Ratelimit-Unified-7d-Reset", strconv.FormatInt(time.Now().Add(72*time.Hour).Unix(), 10))
		h.Set("Anthropic-Ratelimit-Unified-7d-Status", "allowed")
	default:
		m.mock.ServeHTTP(w, r)
		return
	}
	_, _ = io.Copy(io.Discard, r.Body)
	h.Set("Content-Type", "text/event-stream")
	pace := time.Duration(benchPace.Load()) * time.Microsecond
	next := time.Now()
	for i, event := range stream {
		if pace > 0 {
			next = next.Add(pace)
			time.Sleep(time.Until(next))
			_, _ = io.WriteString(w, event)
			w.(http.Flusher).Flush()
			continue
		}
		_, _ = io.WriteString(w, event)
		// Providers flush often. Every fourth event keeps the mock cheap while the
		// server still sees many small reads.
		if i%4 == 0 {
			w.(http.Flusher).Flush()
		}
	}
}

func runLoad(client *http.Client, load benchLoad) benchResult {
	var (
		res  benchResult
		mu   sync.Mutex
		wg   sync.WaitGroup
		jobs = make(chan int)
	)
	bodies := make([][]byte, load.Sessions)
	for i := range bodies {
		if load.Kind == "claude" {
			bodies[i] = claudeBody(i, load.BodyKB)
		} else {
			bodies[i] = codexBody(i, load.BodyKB)
		}
	}
	for range load.Concurrency {
		wg.Go(func() {
			for i := range jobs {
				session := i % load.Sessions
				ttfb, total, err := oneRequest(client, load, session, bodies[session])
				mu.Lock()
				if err != nil {
					if len(res.Errors) < 5 {
						res.Errors = append(res.Errors, err.Error())
					}
				} else {
					res.TTFB = append(res.TTFB, ttfb.Microseconds())
					res.Total = append(res.Total, total.Microseconds())
				}
				mu.Unlock()
			}
		})
	}
	for i := range load.Requests {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return res
}

func sessionID(i int) string { return fmt.Sprintf("0199a2c4-0000-7000-8000-%012d", i) }

func oneRequest(client *http.Client, load benchLoad, session int, body []byte) (ttfb, total time.Duration, err error) {
	path, want := "/v1/responses", "response.completed"
	if load.Kind == "claude" {
		path, want = "/v1/messages?beta=true", "message_stop"
	}
	req, err := http.NewRequest(http.MethodPost, load.Base+path, bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	id := sessionID(session)
	h := req.Header
	h.Set("Authorization", "Bearer "+clientKey)
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	if load.Kind == "claude" {
		h.Set("User-Agent", "claude-cli/2.1.177 (external, cli)")
		h.Set("X-App", "cli")
		h.Set("Anthropic-Version", "2023-06-01")
		h.Set("Anthropic-Beta", "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14")
		h.Set("X-Claude-Code-Session-Id", id)
		h.Set("X-Stainless-Lang", "js")
		h.Set("X-Stainless-Runtime", "node")
	} else {
		h.Set("User-Agent", "codex_cli_rs/0.177.0 (Ubuntu 24.4.0; x86_64) xterm-256color")
		h.Set("Originator", "codex_cli_rs")
		h.Set("Session_id", id)
		h.Set("Thread_id", id)
		h.Set("X-Codex-Turn-Metadata", `{"session_id":"`+id+`","thread_id":"`+id+`","turn_id":"0199a2c4-1111-7000-8000-000000000001","sandbox":"none"}`)
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReaderSize(resp.Body, 32<<10)
	if _, err = reader.Peek(1); err != nil {
		return 0, 0, fmt.Errorf("status %d: %w", resp.StatusCode, err)
	}
	ttfb = time.Since(start)
	raw, err := io.ReadAll(reader)
	if err != nil {
		return 0, 0, err
	}
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw[max(0, len(raw)-8192):], []byte(want)) {
		return 0, 0, fmt.Errorf("status %d: %.300s", resp.StatusCode, raw)
	}
	return ttfb, time.Since(start), nil
}

// benchChild is the parent's handle on the child process.
type benchChild struct {
	url string
	in  io.Writer
	out *bufio.Scanner
}

func startBenchChild(b *testing.B) *benchChild {
	b.Helper()
	args := append(strings.Fields(os.Getenv(benchWrapEnv)), os.Args[0], "-test.run=^TestBenchHelper$", "-test.timeout=0")
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(os.Environ(), benchHelperEnv+"=1", "GOMAXPROCS="+strconv.Itoa(runtime.NumCPU()))
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		b.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		b.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	c := &benchChild{in: in, out: bufio.NewScanner(stdout)}
	c.out.Buffer(nil, 64<<20)
	c.url = c.read(b, "URL ")
	return c
}

func (c *benchChild) read(b *testing.B, prefix string) string {
	b.Helper()
	for c.out.Scan() {
		if value, ok := strings.CutPrefix(c.out.Text(), prefix); ok {
			return value
		}
	}
	b.Fatalf("the child process ended before it sent %s", prefix)
	return ""
}

func (c *benchChild) run(b *testing.B, load benchLoad) benchResult {
	b.Helper()
	raw, _ := json.Marshal(load)
	if _, err := c.in.Write(append(raw, '\n')); err != nil {
		b.Fatal(err)
	}
	var res benchResult
	if err := json.Unmarshal([]byte(c.read(b, "RESULT ")), &res); err != nil {
		b.Fatal(err)
	}
	if len(res.Errors) > 0 {
		b.Fatalf("requests failed: %s", strings.Join(res.Errors, "\n"))
	}
	return res
}

func BenchmarkProxy(b *testing.B) {
	child := startBenchChild(b)
	s := bootOn(b, child.url, false)
	s.waitForModelsFrom(child, b)
	for _, bc := range []struct {
		name string
		load benchLoad
	}{
		{"codex/small", benchLoad{Kind: "codex", BodyKB: 20, Concurrency: 1, Sessions: 4}},
		{"codex/large", benchLoad{Kind: "codex", BodyKB: 600, Concurrency: 1, Sessions: 4}},
		{"codex/large-parallel", benchLoad{Kind: "codex", BodyKB: 600, Concurrency: 16, Sessions: 16}},
		{"codex/paced", benchLoad{Kind: "codex", BodyKB: 20, Concurrency: 8, Sessions: 8, PaceUS: 10000}},
		{"claude/small", benchLoad{Kind: "claude", BodyKB: 20, Concurrency: 1, Sessions: 4}},
		{"claude/large", benchLoad{Kind: "claude", BodyKB: 600, Concurrency: 1, Sessions: 4}},
		{"claude/large-parallel", benchLoad{Kind: "claude", BodyKB: 600, Concurrency: 16, Sessions: 16}},
		{"claude/paced", benchLoad{Kind: "claude", BodyKB: 20, Concurrency: 8, Sessions: 8, PaceUS: 10000}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			load := bc.load
			load.Base, load.Requests = s.base, load.Sessions
			child.run(b, load) // warm up: connections, sessions, caches
			load.Requests = b.N
			b.ReportAllocs()
			b.ResetTimer()
			cpu := processCPU()
			res := child.run(b, load)
			cpu = processCPU() - cpu
			b.StopTimer()
			b.ReportMetric(float64(cpu.Microseconds())/float64(b.N), "cpu-us/op")
			b.ReportMetric(percentile(res.TTFB, 50), "ttfb-p50-us")
			b.ReportMetric(percentile(res.TTFB, 99), "ttfb-p99-us")
			b.ReportMetric(percentile(res.Total, 50), "total-p50-us")
		})
	}
}

// waitForModelsFrom waits until both providers serve the child's requests.
func (s *server) waitForModelsFrom(c *benchChild, b *testing.B) {
	for _, kind := range []string{"codex", "claude"} {
		s.waitFor(kind+" models to be served", func() bool {
			raw, _ := json.Marshal(benchLoad{Base: s.base, Kind: kind, Requests: 1, Concurrency: 1, Sessions: 1, BodyKB: 4})
			if _, err := c.in.Write(append(raw, '\n')); err != nil {
				b.Fatal(err)
			}
			var res benchResult
			if err := json.Unmarshal([]byte(c.read(b, "RESULT ")), &res); err != nil {
				b.Fatal(err)
			}
			return len(res.Errors) == 0
		})
	}
}

func percentile(values []int64, p int) float64 {
	if len(values) == 0 {
		return 0
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	return float64(values[min(len(values)-1, len(values)*p/100)])
}

const benchProse = "The scheduler keeps every conversation on one account while its prompt cache is warm, so \"moving\" it costs a full uncached turn.\n\tfunc main() { fmt.Println(`hello <world> & friends`) }\n"

func benchText(n int) string { return strings.Repeat(benchProse, n/len(benchProse)+1)[:n] }

func benchTools(n int, schemaKey string) []any {
	tools := make([]any, 0, n)
	for i := range n {
		tool := map[string]any{
			"name":        fmt.Sprintf("tool_%d", i),
			"description": benchText(900),
			schemaKey: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"path"}, "properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": benchText(120)},
				"limit":   map[string]any{"type": "number", "description": benchText(80)},
				"options": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"key": map[string]any{"type": "string"}, "value": map[string]any{"type": "string"}}}},
			}},
		}
		if schemaKey == "parameters" {
			tool["type"], tool["strict"] = "function", false
		}
		tools = append(tools, tool)
	}
	return tools
}

// codexBody is a Codex CLI turn: instructions, tools, and a history of messages,
// encrypted reasoning, tool calls and their output that fills the wanted size.
func codexBody(session, kb int) []byte {
	id := sessionID(session)
	input := []any{
		map[string]any{"type": "message", "role": "developer", "content": []any{map[string]any{"type": "input_text", "text": benchText(3000)}}},
		map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": fmt.Sprintf("Session %d. %s", session, benchText(400))}}},
	}
	for size, i := 30<<10, 0; size < kb<<10; i++ {
		call := fmt.Sprintf("call_%06d", i)
		input = append(input,
			map[string]any{"type": "reasoning", "summary": []any{map[string]any{"type": "summary_text", "text": benchText(200)}}, "encrypted_content": strings.Repeat("gAAAAABo", 200)},
			map[string]any{"type": "function_call", "name": "tool_1", "arguments": `{"path":"internal/tpr/router/router.go","limit":200}`, "call_id": call},
			map[string]any{"type": "function_call_output", "call_id": call, "output": benchText(3500)},
			map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": benchText(300)}}},
		)
		size += 6200
	}
	raw, _ := json.Marshal(map[string]any{
		"model": modelC, "instructions": benchText(12000), "input": input, "tools": benchTools(12, "parameters"),
		"tool_choice": "auto", "parallel_tool_calls": true, "reasoning": map[string]any{"effort": "medium", "summary": "auto"},
		"store": false, "stream": true, "include": []string{"reasoning.encrypted_content"}, "prompt_cache_key": id,
	})
	return raw
}

// claudeBody is a Claude Code turn of the wanted size.
func claudeBody(session, kb int) []byte {
	cache := map[string]any{"type": "ephemeral"}
	messages := []any{
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": fmt.Sprintf("Session %d. %s", session, benchText(400))}}},
	}
	for size, i := 50<<10, 0; size < kb<<10; i++ {
		call := fmt.Sprintf("toolu_%06d", i)
		messages = append(messages,
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "thinking", "thinking": benchText(300), "signature": strings.Repeat("EqQBCkYI", 60)},
				map[string]any{"type": "text", "text": benchText(200)},
				map[string]any{"type": "tool_use", "id": call, "name": "tool_1", "input": map[string]any{"path": "internal/tpr/router/router.go", "limit": 200}},
			}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": call, "content": benchText(4500)}}},
		)
		size += 5700
	}
	last := messages[len(messages)-1].(map[string]any)["content"].([]any)
	last[len(last)-1].(map[string]any)["cache_control"] = cache
	raw, _ := json.Marshal(map[string]any{
		"model": modelA, "max_tokens": 32000, "stream": true, "messages": messages, "tools": benchTools(24, "input_schema"),
		"system": []any{
			map[string]any{"type": "text", "text": "You are Claude Code, Anthropic's official CLI for Claude.", "cache_control": cache},
			map[string]any{"type": "text", "text": benchText(14000), "cache_control": cache},
		},
		"thinking": map[string]any{"type": "adaptive"},
		"metadata": map[string]any{"user_id": `{"device_id":"` + strings.Repeat("0a", 32) + `","account_uuid":"","session_id":"` + sessionID(session) + `"}`},
	})
	return raw
}

func buildCodexStream(deltas int) []string {
	event := func(kind, data string) string { return "event: " + kind + "\ndata: " + data + "\n\n" }
	out := []string{
		event("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","created_at":1,"status":"in_progress","model":"gpt-6-luna","output":[]}}`),
		event("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`),
	}
	for i := range deltas {
		out = append(out, event("response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"delta":" token group %d"}`, i+2, i)))
	}
	item := `{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"done","annotations":[]}]}`
	return append(out,
		event("response.output_item.done", `{"type":"response.output_item.done","sequence_number":900,"output_index":0,"item":`+item+`}`),
		event("response.completed", `{"type":"response.completed","sequence_number":901,"response":{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-6-luna","output":[`+item+`],"usage":{"input_tokens":100000,"input_tokens_details":{"cached_tokens":98000},"output_tokens":600,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":100600}}}`),
	)
}

func buildClaudeStream(deltas int) []string {
	event := func(kind, data string) string { return "event: " + kind + "\ndata: " + data + "\n\n" }
	out := []string{
		event("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"cache_creation_input_tokens":2000,"cache_read_input_tokens":98000,"output_tokens":1}}}`),
		event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
	}
	for i := range deltas {
		out = append(out, event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" token group %d"}}`, i)))
	}
	return append(out,
		event("content_block_stop", `{"type":"content_block_stop","index":0}`),
		event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":600}}`),
		event("message_stop", `{"type":"message_stop"}`),
	)
}
