package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// tprSetup is one way to run a Codex request: everything but the body.
type tprSetup struct {
	name    string
	model   string
	auth    func(baseURL string) *cliproxyauth.Auth
	headers http.Header
	cfg     *config.Config
}

func tprSetups() []tprSetup {
	optimize := &config.Config{}
	optimize.Client.Codex.OptimizeMultiAgentV2 = true
	delegation := &config.Config{}
	delegation.Codex.OrphanDelegationCompatibility = true
	every := []config.PayloadModelRule{{Name: "*", Protocol: "codex"}}
	rules := &config.Config{Payload: config.PayloadConfig{
		// One parameter per rule: those of one rule apply in random order.
		Override: []config.PayloadRule{{Models: every, Params: map[string]any{"input.0.role": "user"}}, {Models: every, Params: map[string]any{"reasoning.summary": "none"}}},
	}}
	defaults := &config.Config{Payload: config.PayloadConfig{
		Default: []config.PayloadRule{{Models: every, Params: map[string]any{"service_tier": "priority"}}},
	}}
	cli := http.Header{"User-Agent": {"codex_cli_rs/0.177.0 (Ubuntu 24.4.0; x86_64) xterm"}, "Originator": {"codex_cli_rs"}, "Session-Id": {"0199a2c4-0000-7000-8000-000000000001"}}
	lite := cli.Clone()
	lite.Set(codexResponsesLiteHeader, "true")
	return []tprSetup{
		{"cli", "gpt-6-luna", codexOAuthTestAuth, cli, &config.Config{}},
		{"lite", "gpt-6-luna", codexOAuthTestAuth, lite, &config.Config{}},
		{"suffix", "gpt-5.4(high)", codexOAuthTestAuth, cli, &config.Config{}},
		{"updates", "gpt-6-astra", codexOAuthTestAuth, cli, optimize},
		{"persistent", "gpt-6.3-astra", codexOAuthTestAuth, cli, &config.Config{}},
		{"plain model", "gpt-5.4", codexOAuthTestAuth, nil, rules},
		{"api key", "gpt-5.4", codexAPIKeyTestAuth, cli, &config.Config{}},
		{"siwc", "gpt-6-astra", codexSIWCAuthForUpdateTest, cli, &config.Config{}},
		{"delegation", "gpt-6-luna", codexOAuthTestAuth, cli, delegation},
		{"defaults", "gpt-6-luna", codexOAuthTestAuth, cli, defaults},
	}
}

var tprUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func tprHeaderText(h http.Header) string {
	var lines []string
	for name, values := range h {
		lines = append(lines, name+": "+strings.Join(values, ", "))
	}
	sort.Strings(lines)
	return tprUUID.ReplaceAllString(strings.Join(lines, "\n"), "<uuid>")
}

// tprUpstream records the requests it gets.
type tprUpstream struct {
	*httptest.Server
	got strings.Builder
}

func newTPRUpstream(t testing.TB) *tprUpstream {
	u := &tprUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(&u.got, "%s %s\n%s\n\n%s\n", r.Method, r.URL, tprHeaderText(r.Header), body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"created_at\":0,\"status\":\"completed\",\"model\":\"up\",\"output\":[]}}\n\n")
	}))
	t.Cleanup(u.Close)
	return u
}

func (s tprSetup) request(body []byte) (cliproxyexecutor.Request, cliproxyexecutor.Options) {
	return cliproxyexecutor.Request{Model: s.model, Payload: body},
		cliproxyexecutor.Options{Stream: true, SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body, Headers: s.headers}
}

// stream runs body over HTTP and returns the request upstream got and the reply.
func (s tprSetup) stream(ctx context.Context, u *tprUpstream, body []byte) string {
	u.got.Reset()
	req, opts := s.request(body)
	res, err := NewCodexExecutor(s.cfg).ExecuteStream(ctx, s.auth(u.URL), req, opts)
	fmt.Fprintf(&u.got, "error: %v\n", err)
	if err == nil {
		for chunk := range res.Chunks {
			fmt.Fprintf(&u.got, "%s|%v\n", chunk.Payload, chunk.Err)
		}
	}
	return u.got.String()
}

// websocket returns what the WebSocket path would send.
func (s tprSetup) websocket(ctx context.Context, body []byte) string {
	req, opts := s.request(body)
	p, err := NewCodexWebsocketsExecutor(s.cfg).prepareCodexWebsocketStream(ctx, s.auth("https://example.invalid"), req, opts)
	if err != nil {
		return "error: " + err.Error()
	}
	return fmt.Sprintf("%s\n%s\n%s\n%s %v %v %v %s", p.wsURL, tprHeaderText(p.wsHeaders), p.clientBody, p.upstreamModel,
		p.optimizeMultiAgentV2, p.multiAgentV2Conflict, p.preserveNativeOutput, p.unconfiguredInstructions)
}

func (s tprSetup) detaches(body []byte) bool {
	req, opts := s.request(body)
	return NewCodexExecutor(s.cfg).tprDetachInput(context.Background(), "codex", s.auth("https://example.invalid"), strings.Split(s.model, "(")[0], &req, &opts) != nil
}

func (s tprSetup) compare(t *testing.T, u *tprUpstream, body []byte) {
	t.Helper()
	kept := bytes.Clone(body)
	if got, want := s.stream(context.Background(), u, body), s.stream(tprKeepInput(context.Background()), u, body); got != want {
		t.Fatalf("%s over HTTP:\n%s\n--- want\n%s\n--- body\n%s", s.name, got, want, body)
	}
	if got, want := s.websocket(context.Background(), body), s.websocket(tprKeepInput(context.Background()), body); got != want {
		t.Fatalf("%s over WebSocket:\n%s\n--- want\n%s\n--- body\n%s", s.name, got, want, body)
	}
	if !bytes.Equal(kept, body) {
		t.Fatalf("%s changed the client's body", s.name)
	}
}

func tprDetachAll(t testing.TB) {
	old := tprDetachMinInput
	tprDetachMinInput = 0
	t.Cleanup(func() { tprDetachMinInput = old })
}

// tprItems are input items that some step changes, removes, reads or trips over.
var tprItems = []string{
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi \"there\"\n\u00e9 <b>"}]}`,
	`{"type":"message","role":"assistant","id":"msg_1","content":[{"type":"output_text","text":"done","annotations":[]}],"phase":"final_answer"}`,
	`{"role":"user","content":"input_audio additional_tools web_search_call reasoning_deadline configuration_update"}`,
	`{"type":"message","role":"system","content":"be brief"}`,
	`{ "role" : "system" , "content" : [ ] }`,
	`{"type":"message","role":"developer","content":[{"type":"input_text","text":"rules"}]}`,
	`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"` + validCodexReasoningEncryptedContentForTest() + `"}`,
	`{"type":"reasoning","id":"rs_2","summary":[],"encrypted_content":"bad"}`,
	`{"type":"reasoning","id":"` + strings.Repeat("r", 80) + `","summary":[],"encrypted_content":"` + validCodexReasoningEncryptedContentForTest() + `"}`,
	`{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"thought"}]}`,
	`{"type":"function_call","name":"shell","arguments":"{\"a\":1}","call_id":"call_1"}`,
	`{"type":"function_call","name":"shell","arguments":"","call_id":"call_2","id":"call_2"}`,
	`{"type":"function_call_output","call_id":"call_1","output":"ok"}`,
	`{"type":"function_call_output","call_id":"call_2","output":[{"type":"input_text","text":"x"},{"type":"input_audio","data":"AAAA","format":"mp3"}]}`,
	`{"type":"function_call_output","output":"orphan"}`,
	`{"type":"function_call_output","namespace":"codex_app","name":"create_thread","call_id":"call_9","output":"x"}`,
	`{"type":"custom_tool_call","name":"apply_patch","call_id":"call_3","input":"*** Begin"}`,
	`{"type":"custom_tool_call_output","call_id":"call_3","output":"ok"}`,
	`{"type":"local_shell_call","call_id":"call_4","action":{"type":"exec","command":["ls"]}}`,
	`{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"q"}}`,
	`{"type":"image_generation_call","id":"ig_1","result":"AAAA"}`,
	`{"type":"tool_search_call","id":"ts_1","call_id":"call_5"}`,
	`{"type":"compaction","encrypted_content":"abc"}`,
	`{"type":"compaction_summary","encrypted_content":"abc"}`,
	`{"type":"compaction_trigger"}`,
	`{"type":"configuration_update","reasoning":{"effort":"high"}}`,
	`{"type":"configuration_update","reasoning":{"effort":"none"}}`,
	`{"type":"configuration_update","reasoning":{"effort":"bogus"}}`,
	`{"type":"configuration_update","reasoning":{"effort":null,"experimental":{"persistent":{"deadline":"24h"}}}}`,
	`{"type":"additional_tools","role":"developer","tools":[{"type":"image_generation","complexity":"high"},{"type":"function","name":"wait","parameters":{"type":"object","properties":{"timeout_ms":{"type":"number"}}}}]}`,
	`{"type":"additional_tools","tools":[{"type":"namespace","name":"collaboration","tools":[{"type":"function","name":"spawn_agent","description":"d","parameters":{"type":"object","properties":{"message":{"type":"string","encrypted":true}}}},{"type":"function","name":"send_message","parameters":{"type":"object","properties":{"message":{"type":"string"}}}}]}]}`,
	`{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"secret"}]}`,
	`{"type":"message","role":"user","content":[{"type":"input_audio","input_audio":{"data":"AAAA","format":"wav"}}]}`,
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"a","prompt_cache_breakpoint":{"type":"x"}}]}`,
	`{"type":"clock_call","call_id":"call_6"}`,
	`{"type":"reasoning_deadline","deadline":"2030-01-01T00:00:00Z"}`,
	`{"type":"mess\u0061ge","role":"syst\u0065m","content":"escaped"}`,
	`{"type":"message","type":"compaction","role":"user","role":"system","content":"twice"}`,
	`{"type":" web_search_call "}`,
	`"text"`, `null`, `[]`, `{}`,
}

var tprFields = []string{
	`"stream":true`, `"stream":false`, `"store":true`, `"store":false`, `"instructions":"be good"`, `"instructions":null`, `"instructions":""`,
	`"parallel_tool_calls":true`, `"parallel_tool_calls":false`, `"include":["reasoning.encrypted_content"]`, `"include":["web_search_call.results","x"]`,
	`"tools":[]`, `"tools":[{"type":"function","name":"shell","parameters":{"type":"object","properties":{}}}]`, `"tools":[{"type":"web_search_preview"},{"type":"image_generation","complexity":1}]`,
	`"tools":[{"type":"clock"},{"type":"function","name":"clock"}]`, `"tool_choice":{"type":"clock"}`,
	`"tool_choice":"auto"`, `"tool_choice":{"type":"image_generation"}`, `"tool_choice":"required"`, `"reasoning":{"effort":"medium","summary":"auto"}`, `"reasoning":{"effort":"xhigh"}`,
	`"reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}`, `"prompt_cache_key":"0199a2c4-0000-7000-8000-000000000001"`, `"temperature":0.5`, `"max_output_tokens":4`, `"max_tokens":100`,
	`"service_tier":"fast"`, `"service_tier":"priority"`, `"previous_response_id":"resp_1"`, `"user":"u"`, `"truncation":"auto"`, `"context_management":{}`, `"generate":false`,
	`"client_metadata":{"a":"b"}`, `"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true"}`, `"client_metadata":{"cpa_session_instructions":"start"}`,
	`"stream_options":{"reasoning_summary_delivery":"x"}`, `"model":"other"`, `"input":"text"`, `"\u0069nput":[]`, `"m\u0065tadata":{}`, `"metadata":{"input":[{"type":"clock_call"}]}`,
}

// tprRandomBody builds a request from the items and fields above.
func tprRandomBody(r *rand.Rand, model string) []byte {
	gap := func() string { return "" }
	if r.Intn(4) == 0 {
		gap = func() string { return []string{"", " ", "\n", "\t ", "\r\n"}[r.Intn(5)] }
	}
	// Most bodies use the harmless half of the items, so that enough of them detach.
	odd := len(tprItems)
	if r.Intn(3) > 0 {
		odd = 33
	}
	var items, fields []string
	for range r.Intn(9) {
		if item := tprItems[r.Intn(odd)]; odd == len(tprItems) || !strings.Contains(item, `"orphan"`) {
			items = append(items, gap()+item+gap())
		}
	}
	for range r.Intn(9) {
		if f := tprFields[r.Intn(len(tprFields))]; r.Intn(4) == 0 || !strings.Contains(strings.Join(fields, ","), f[:strings.Index(f, ":")]) {
			fields = append(fields, gap()+f+gap())
		}
	}
	fields = append(fields, gap()+`"model":"`+model+`"`, gap()+`"input":`+gap()+`[`+strings.Join(items, ",")+`]`)
	r.Shuffle(len(fields), func(i, j int) { fields[i], fields[j] = fields[j], fields[i] })
	body := gap() + "{" + strings.Join(fields, ",") + "}" + gap()
	if r.Intn(20) == 0 { // malformed
		i := r.Intn(len(body))
		body = body[:i] + []string{"", "}", ",", `"`, "\x01", `\`}[r.Intn(6)] + body[min(len(body), i+r.Intn(3)):]
	}
	return []byte(body)
}

func TestTPRDetachedInputMatchesUpstream(t *testing.T) {
	tprDetachAll(t)
	for n, setup := range tprSetups() {
		t.Run(setup.name, func(t *testing.T) {
			u := newTPRUpstream(t)
			for _, item := range tprItems {
				setup.compare(t, u, []byte(`{"model":"`+setup.model+`","stream":true,"input":[{"role":"user","content":"a"},`+item+`,{"role":"user","content":"b"}]}`))
			}
			r := rand.New(rand.NewSource(int64(n + 1)))
			detached := 0
			const bodies = 400
			for range bodies {
				body := tprRandomBody(r, setup.model)
				if setup.detaches(body) {
					detached++
				}
				setup.compare(t, u, body)
			}
			switch original := setup.name == "delegation" || setup.name == "defaults"; {
			case original && detached > 0:
				t.Fatalf("%d bodies ran without their input", detached)
			case !original && detached < bodies/5:
				t.Fatalf("only %d of %d bodies ran without their input", detached, bodies)
			}
		})
	}
}

func TestTPRDetachedInputRemovals(t *testing.T) {
	tprDetachAll(t)
	body := []byte(`{"model":"gpt-6-luna","input":[{"type":"web_search_call","id":"ws_1"},{"role":"system","content":"a"},{"type":"configuration_update","reasoning":{"effort":"low"}},{"type":"web_search_call","id":"ws_2"},{"role":"system","content":"b"},{"role":"user","content":"c"}]}`)
	for _, setup := range tprSetups()[:3] {
		if !setup.detaches(body) {
			t.Fatalf("%s: the body did not detach", setup.name)
		}
		setup.compare(t, newTPRUpstream(t), body)
	}
}

// A step that does something attach does not know must not lose the input.
func TestTPRAttachRejectsUnknownChange(t *testing.T) {
	tprDetachAll(t)
	setup := tprSetups()[0]
	body := []byte(`{"model":"gpt-6-luna","input":[{"role":"system","content":"a"},{"type":"brand_new"},{"role":"user","content":"c"}]}`)
	for name, edit := range map[string]func(*ojson.Doc){
		"removed": func(d *ojson.Doc) { _ = d.Delete("input.1") },
		"added":   func(d *ojson.Doc) { _ = d.SetRaw("input.-1", `{"role":"user"}`) },
		"dropped": func(d *ojson.Doc) { _ = d.Delete("input") },
		"text":    func(d *ojson.Doc) { _ = d.Set("input", "x") },
	} {
		req, opts := setup.request(body)
		in := NewCodexExecutor(setup.cfg).tprDetachInput(context.Background(), "codex", setup.auth("https://example.invalid"), setup.model, &req, &opts)
		doc := ojson.NewDoc(req.Payload)
		edit(doc)
		if _, ok := in.attach(doc, nil); ok {
			t.Errorf("%s: attach accepted the change", name)
		}
		if !bytes.Equal(in.req.Payload, body) || !bytes.Equal(in.opts.OriginalRequest, body) {
			t.Errorf("%s: the original request is gone", name)
		}
	}
}

func FuzzTPRDetachedInput(f *testing.F) {
	tprDetachAll(f)
	r := rand.New(rand.NewSource(99))
	for n := range tprSetups() {
		for range 12 {
			f.Add(tprRandomBody(r, "gpt-6-luna"), uint8(n))
		}
	}
	setups := tprSetups()
	f.Fuzz(func(t *testing.T, body []byte, n uint8) {
		s := setups[int(n)%len(setups)]
		if got, want := s.websocket(context.Background(), body), s.websocket(tprKeepInput(context.Background()), body); got != want {
			t.Fatalf("%s:\n%s\n--- want\n%s\n--- body\n%s", s.name, got, want, body)
		}
	})
}
