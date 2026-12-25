package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	log "github.com/sirupsen/logrus"
	"google.golang.org/protobuf/encoding/protowire"
)

// These tests run whole requests through the executor with the shortcuts of
// internal/tpr/reqbody on and off and compare what would go upstream.

const tprProse = "The scheduler keeps every conversation on one account while its prompt cache is warm, so \"moving\" it costs a full uncached turn.\n\tfunc main() { fmt.Println(`hello <world> & friends`) }\n"

func tprText(n int) string { return strings.Repeat(tprProse, n/len(tprProse)+1)[:n] }

func tprQuote(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSpace(b.String())
}

// tprClaudeSignature is a signature upstream accepts as Claude's, with n bytes of
// opaque data.
func tprClaudeSignature(n int) string {
	var channel, container, payload []byte
	channel = protowire.AppendVarint(protowire.AppendTag(channel, 1, protowire.VarintType), 12)
	channel = protowire.AppendVarint(protowire.AppendTag(channel, 2, protowire.VarintType), 2)
	channel = protowire.AppendString(protowire.AppendTag(channel, 6, protowire.BytesType), "claude-sonnet-4-6")
	container = protowire.AppendBytes(protowire.AppendTag(container, 1, protowire.BytesType), channel)
	payload = protowire.AppendBytes(protowire.AppendTag(payload, 2, protowire.BytesType), container)
	payload = protowire.AppendVarint(protowire.AppendTag(payload, 3, protowire.VarintType), 1)
	opaque := make([]byte, n)
	for i := range opaque {
		opaque[i] = byte((i*41 + 17) % 251)
	}
	payload = protowire.AppendBytes(protowire.AppendTag(payload, 4, protowire.BytesType), opaque)
	return base64.StdEncoding.EncodeToString(payload)
}

// tprTurns is a conversation of about kb kilobytes as Claude Code sends it.
func tprTurns(kb int, signature string) string {
	var b strings.Builder
	b.WriteString(`[{"role":"user","content":[{"type":"text","text":` + tprQuote(tprText(400)) + `}]}`)
	for i := 0; b.Len() < kb<<10; i++ {
		fmt.Fprintf(&b, `,{"role":"assistant","content":[{"type":"thinking","thinking":%s,"signature":"%s"},{"type":"text","text":%s},{"type":"tool_use","id":"toolu_%06d","name":"tool_1","input":{"path":"router.go","limit":200}}]}`,
			tprQuote(tprText(300)), signature, tprQuote(tprText(200)), i)
		fmt.Fprintf(&b, `,{"role":"user","content":[{"tool_use_id":"toolu_%06d","type":"tool_result","content":%s}]}`, i, tprQuote(tprText(4500)))
	}
	return b.String() + `]`
}

const (
	tprIdentity = `{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude.","cache_control":{"type":"ephemeral"}}`
	tprBilling  = `{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.351.abc; cc_entrypoint=cli; cch=00000;"}`
	tprTool     = `{"name":"tool_1","description":"d","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}`
	tprUserID   = `{"user_id":"{\"device_id\":\"` + tprDevice + `\",\"account_uuid\":\"\",\"session_id\":\"SESSION\"}"}`
	tprDevice   = "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a"
)

// tprBodyWith builds a body from raw members. A member replaces the default with
// the same key; "-" removes it.
func tprBodyWith(members ...string) string {
	order := []string{"model", "messages", "system", "tools", "metadata", "max_tokens", "thinking", "stream"}
	values := map[string]string{
		"model": `"claude-sonnet-5-5"`, "messages": tprTurns(9, tprClaudeSignature(48)), "system": `[` + tprIdentity + `]`, "tools": `[` + tprTool + `]`,
		"metadata": tprUserID, "max_tokens": `32000`, "thinking": `{"type":"adaptive"}`, "stream": `true`,
	}
	for i := 0; i+1 < len(members); i += 2 {
		if _, ok := values[members[i]]; !ok {
			order = append(order, members[i])
		}
		values[members[i]] = members[i+1]
	}
	var parts []string
	for _, key := range order {
		if values[key] != "-" {
			parts = append(parts, `"`+key+`":`+values[key])
		}
	}
	return `{` + strings.Join(parts, ",") + `}`
}

type tprCase struct{ name, body string }

func tprCases() []tprCase {
	var cases []tprCase
	add := func(name, body string) { cases = append(cases, tprCase{name, body}) }
	long := tprQuote(tprText(5000))
	good, bad := tprClaudeSignature(48), "EqQBCkYI"
	// messages puts blocks into the last assistant and user turns of a conversation.
	messages := func(assistant, user string) string {
		return `[{"role":"user","content":` + long + `},{"role":"assistant","content":[{"type":"text","text":"a"}` + assistant + `]},{"role":"user","content":[{"type":"text","text":` + long + `}` + user + `]}]`
	}
	hour, five := `"cache_control":{"type":"ephemeral","ttl":"1h"}`, `"cache_control":{"type":"ephemeral","ttl":"5m"}`
	bare := `"cache_control":{"type":"ephemeral"}`
	for name, m := range map[string]string{
		"plain":                 messages("", ""),
		"string content":        `[{"role":"user","content":` + long + `},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]`,
		"bad signatures":        tprTurns(12, bad),
		"no signature":          messages(`,{"type":"thinking","thinking":"t"}`, ""),
		"empty signature":       messages(`,{"type":"thinking","thinking":"","signature":""}`, ""),
		"number signature":      messages(`,{"type":"thinking","thinking":"t","signature":7}`, ""),
		"spaced signature":      messages(`,{"type":"thinking","thinking":"t","signature":" `+good+` "}`, ""),
		"only thinking":         `[{"role":"user","content":` + long + `},{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"bad"}]},{"role":"user","content":"c"}]`,
		"commentary":            messages(`,{"type":"thinking","thinking":"note","signature":"cpa:commentary:v1"}`, ""),
		"commentary escaped":    messages(`,{"type":"thinking","thinking":"note","signature":"cpa:comment\u0061ry:v1"}`, ""),
		"commentary empty":      messages(`,{"type":"thinking","thinking":"","signature":"cpa:commentary:v1"}`, ""),
		"redacted":              messages(`,{"type":"redacted_thinking","data":"abc"}`, ""),
		"provenance":            messages(`,{"type":"tool_use","id":"t1","name":"n","input":{},"signature":"s","model":"m","thoughtSignature":"x","extra_content":{"google":{"thought_signature":"y"}}}`, `,{"type":"tool_result","tool_use_id":"t1","content":"r"}`),
		"odd ids":               messages(`,{"type":"tool_use","id":"bad id/1","name":"n","input":{}}`, `,{"type":"tool_result","tool_use_id":"bad id/1","content":"r"}`),
		"escaped ids":           messages(`,{"type":"tool_use","id":"t\u005f1","name":"n","input":{}}`, `,{"type":"tool_result","tool_use_id":"t_1","content":"r"}`),
		"number and empty ids":  messages(`,{"type":"tool_use","id":5,"name":"n","input":{}},{"type":"tool_use","id":"","name":"n","input":{}}`, ""),
		"mid system":            `[{"role":"user","content":` + long + `},{"role":"system","content":"mid"},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]`,
		"mid system effort":     `[{"role":"user","content":` + long + `},{"role":"system","content":"mid","output_config":{"effort":"low","timing":true}},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]`,
		"mid system title":      `[{"role":"user","content":` + long + `},{"role":"system","content":[{"type":"text","text":"You are naming a coding session"}]},{"role":"user","content":"c"}]`,
		"upper case role":       `[{"role":"user","content":` + long + `},{"role":"System","content":"mid"},{"role":"user","content":"c"}]`,
		"user title words":      messages("", `,{"type":"text","text":"Return a short title for <session>x</session>"}`),
		"clear at":              `[{"role":"user","content":` + long + `,"clear_at":"x"},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]`,
		"tool addition":         messages("", `,{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"n","input_schema":{"type":"object","properties":{"bad key!":{"type":"string"}}}}}}`),
		"web search":            messages(`,{"type":"server_tool_use","id":"s1","name":"web_search","input":{}},{"type":"web_search_tool_result","tool_use_id":"s1","content":[]},{"type":"text","text":"x","citations":[{"type":"web_search_result_location","url":"u"}]}`, ""),
		"advisor":               messages(`,{"type":"server_tool_use","id":"s1","name":"advisor","input":{}},{"type":"advisor_tool_result","tool_use_id":"s1","content":{"type":"advisor_result","text":"t"}}`, ""),
		"advisor nested":        messages(`,{"type":"tool_use","id":"t1","name":"n","input":{}}`, `,{"type":"tool_result","tool_use_id":"t1","content":[{"type":"advisor_redacted_result","data":"d"},{"type":"text","text":"r"}]}`),
		"advisor nested escape": messages(`,{"type":"tool_use","id":"t1","name":"n","input":{}}`, `,{"type":"tool_result","tool_use_id":"t1","content":[{"type":"advisor\u005fredacted_result","data":"d"}]}`),
		"cache one hour":        messages("", `,{"type":"text","text":"x",`+hour+`}`),
		"cache mixed":           messages(`,{"type":"tool_use","id":"t1","name":"n","input":{},`+five+`}`, `,{"type":"text","text":"x",`+hour+`},{"type":"text","text":"y",`+bare+`}`),
		"cache many":            messages(`,{"type":"text","text":"1",`+bare+`},{"type":"text","text":"2",`+bare+`},{"type":"text","text":"3",`+hour+`}`, `,{"type":"text","text":"4",`+bare+`},{"type":"text","text":"5",`+five+`}`),
		"cache global":          messages(`,{"type":"text","text":"1","cache_control":{"type":"ephemeral","scope":"global"}}`, `,{"type":"text","text":"4","cache_control":{"scope":"global","type":"ephemeral","ttl":"1h"}}`),
		"cache odd":             messages(`,{"type":"text","text":"1","cache_control":null},{"type":"text","text":"2","cache_control":"ephemeral"}`, `,{"type":"text","text":"3","cache_control":{"type":"other","ttl":"1h"}}`),
		"cache escaped key":     messages("", `,{"type":"text","text":"x","cache\u005fcontrol":{"type":"ephemeral","ttl":"1h"}}`),
		"cache twice":           messages("", `,{"type":"text","text":"x",`+bare+`,`+hour+`}`),
		"evict":                 messages(`,{"type":"tool_use","id":"t1","name":"n","input":{"evict_on_complete":true}}`, ""),
		"evict in text":         messages("", `,{"type":"text","text":"set \"evict_on_complete\" here"}`),
		"empty text":            messages(`,{"type":"text","text":""}`, `,{"type":"text","text":""}`),
		"only empty text":       `[{"role":"user","content":` + long + `},{"role":"assistant","content":[{"type":"text","text":""}]},{"role":"user","content":"c"}]`,
		"content null":          `[{"role":"user","content":` + long + `},{"role":"assistant","content":null}]`,
		"content object":        `[{"role":"user","content":` + long + `},{"role":"assistant","content":{"type":"advisor_tool_result","tool_use_id":"x"}}]`,
		"content twice":         `[{"role":"user","content":` + long + `,"content":[{"type":"text","text":"","cache_control":{"type":"ephemeral"}}]}]`,
		"type twice":            messages(`,{"type":"text","type":"thinking","thinking":"t","signature":"bad","text":"x"}`, ""),
		"escaped type":          messages(`,{"type":"th\u0069nking","thinking":"t","signature":"bad"}`, ""),
		"escaped content":       `[{"role":"user","c\u006fntent":[{"type":"text","text":` + long + `,` + hour + `}]}]`,
		"not objects":           `[1,"x",null,{"role":"user","content":` + long + `},{"role":"user","content":["x",3]}]`,
		"empty":                 `[]`,
		"object":                `{"0":{"role":"user","content":` + long + `}}`,
		"whitespace":            " [ { \"role\" : \"user\" ,\n \"content\" : [ { \"type\" : \"text\" , \"text\" : " + long + " , \"cache_control\" : { \"type\" : \"ephemeral\" , \"ttl\" : \"1h\" } } ,\t{ \"type\" : \"text\" , \"text\" : \"\" } ] } ] ",
	} {
		add("messages "+name, tprBodyWith("messages", m))
	}
	for name, m := range map[string][]string{
		"haiku":              {"model", `"claude-haiku-4-5-20251001"`},
		"haiku 5":            {"model", `"claude-haiku-5-5"`},
		"legacy":             {"model", `"claude-opus-4-1"`, "messages", `[{"role":"user","content":` + long + `},{"role":"system","content":"mid"},{"role":"user","content":"c"}]`},
		"opus":               {"model", `"claude-opus-5-6"`},
		"other model":        {"model", `"kimi-k3"`},
		"effort":             {"output_config", `{"effort":"high"}`},
		"disabled":           {"thinking", `{"type":"disabled"}`, "output_config", `{"effort":"high"}`},
		"budget":             {"thinking", `{"type":"enabled","budget_tokens":4000,"display":"updates"}`},
		"no thinking":        {"thinking", "-"},
		"binding":            {"thinking", `{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"error"}}`},
		"title schema":       {"output_config", `{"format":{"type":"json_schema","schema":{"type":"object","properties":{"title":{"type":"string"}}}}}`, "messages", messages("", `,{"type":"text","text":"<session>x</session>"}`)},
		"other schema":       {"output_config", `{"format":{"type":"json_schema","schema":{"type":"object","properties":{"a":{"type":"string"}}}}}`},
		"one token":          {"max_tokens", `1`, "tools", "-", "messages", `[{"role":"user","content":[{"type":"text","text":"<system-reminder>` + strings.Repeat("x", 5000) + `</system-reminder>"},{"type":"text","text":"quota"}]}]`},
		"fast":               {"speed", `"fast"`},
		"thread":             {"thread", `{"id":"t"}`},
		"diagnostics":        {"diagnostics", `{"previous_message_id":"m"}`},
		"fallbacks":          {"fallbacks", `[{"model":"claude-haiku-5-5"}]`, "safeguards", `{}`},
		"betas":              {"betas", `["context-1m-2025-08-07"]`},
		"context management": {"context_management", `{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`},
		"sampling":           {"temperature", `0.3`, "top_p", `0.5`, "top_k", `5`, "thinking", "-"},
		"forced tool":        {"tool_choice", `{"type":"tool","name":"tool_1"}`},
		"service tier":       {"service_tier", `"priority"`},
		"explicit cache":     {"prompt_cache_options", `{"mode":"explicit"}`},
		"top cache":          {"cache_control", `{"type":"ephemeral","ttl":"1h"}`},
		"system string":      {"system", `"You are Claude Code, Anthropic's official CLI for Claude."`},
		"system title":       {"system", `[{"type":"text","text":"Write the title in the predominant language"}]`},
		"system subagent":    {"system", `[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.351.abc; cc_entrypoint=cli; cch=00000; cc_is_subagent=true;"},` + tprIdentity + `]`},
		"system billing":     {"system", `[` + tprBilling + `,` + tprIdentity + `,{"type":"text","text":` + long + `,"cache_control":{"type":"ephemeral","scope":"global","ttl":"1h"}}]`},
		"system missing":     {"system", "-", "tools", "-"},
		"system twice":       {"system", `[` + tprIdentity + `],"system":[{"type":"text","text":"b",` + hour + `}]`},
		"messages twice":     {"messages", messages("", "") + `,"messages":` + messages(`,{"type":"thinking","thinking":"t","signature":"bad"}`, `,{"type":"text","text":"x",`+hour+`}`)},
		"messages escaped":   {"messages", "-", `m\u0065ssages`, messages(`,{"type":"thinking","thinking":"t","signature":"bad"}`, "")},
		"messages missing":   {"messages", "-", "padding", long},
		"tools cached":       {"tools", `[{"name":"a","input_schema":{"type":"object"},` + hour + `},{"type":"web_search_20260209","name":"web_search","allowed_domains":[]},{"type":"advisor_20260301","name":"advisor","model":"claude-opus-5-6(high)","defer_loading":true}]`},
		"tools object":       {"tools", `{"a":{"cache_control":{"type":"ephemeral"}}}`},
		"tools odd":          {"tools", `[1,{"name":"mcp__x__y","description":"d","input_schema":{"type":"object","properties":{"bad key!":{"type":"string"}}}}]`},
		"first key a number": {"model", "-", "metadata", "-", "7", `1`, "model ", `"x"`},
	} {
		add("top "+name, tprBodyWith(m...))
	}
	base := tprBodyWith()
	add("bad escape in text", strings.Replace(base, `func main`, `\q main`, 1))
	add("control character in text", strings.Replace(base, `func main`, "func\x01main", 1))
	add("invalid number", strings.Replace(base, `"limit":200`, `"limit":2oo`, 1))
	add("trailing text", base+` x`)
	add("truncated", base[:len(base)-40])
	add("around whitespace", "\n "+base+" \n")
	add("escaped characters", strings.ReplaceAll(strings.ReplaceAll(base, "<", `\u003c`), "&", `\u0026`))
	return cases
}

func tprClaudeSetup(name string) (auth *cliproxyauth.Auth, headers http.Header) {
	headers = http.Header{}
	native := func() {
		for k, v := range map[string]string{
			"User-Agent": "claude-cli/2.1.351 (external, cli)", "X-App": "cli", "Anthropic-Version": "2023-06-01",
			"Anthropic-Beta":           "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,effort-2025-11-24",
			"X-Claude-Code-Session-Id": "SESSION", "X-Stainless-Lang": "js", "X-Stainless-Runtime": "node",
		} {
			headers.Set(k, v)
		}
	}
	oauth := map[string]string{"api_key": "sk-ant-oat01-test"}
	switch name {
	case "native":
		native()
		return &cliproxyauth.Auth{ID: "a", Provider: "claude", Attributes: oauth, Metadata: claudeOAuthTestMetadata()}, headers
	case "subagent":
		native()
		headers.Set("X-Claude-Code-Agent-Id", "agent-7")
		return &cliproxyauth.Auth{ID: "a", Provider: "claude", Attributes: oauth, Metadata: claudeOAuthTestMetadata()}, headers
	case "gateway":
		native()
		return &cliproxyauth.Auth{ID: "a", Provider: "claude", Attributes: map[string]string{"api_key": "key-1", "base_url": "https://gateway.example"}}, headers
	}
	key := map[string]string{"api_key": "key-1"}
	switch name {
	case "never", "helper": // the client is detected from the final body once more
		native()
		if name == "helper" {
			headers.Del("Anthropic-Beta")
			headers.Set("User-Agent", "claude-cli/2.1.351 (external, claude-desktop)")
		}
		return &cliproxyauth.Auth{ID: "a", Provider: "claude", Attributes: oauth, Metadata: claudeOAuthTestMetadata()}, headers
	case "uncloak":
		native()
		key["cloak_mode"] = "never"
		return &cliproxyauth.Auth{ID: "a", Provider: "claude", Attributes: key}, headers
	}
	headers.Set("User-Agent", "curl/8")
	switch name {
	case "words":
		oauth["cloak_mode"], oauth["cloak_sensitive_words"] = "always", "scheduler,conversation"
	case "five minutes":
		oauth["cloak_mode"], oauth["cloak_cache_ttl"] = "always", "5m"
	}
	return &cliproxyauth.Auth{ID: "a", Provider: "claude", Attributes: oauth, Metadata: claudeOAuthTestMetadata()}, headers
}

func tprConfig(setup string) *config.Config {
	return &config.Config{DisableClaudeCloakMode: setup == "never" || setup == "helper"}
}

var (
	tprClaudeUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	tprDigit      = regexp.MustCompile(`cch=[0-9a-f]{5}`)
)

// tprSend runs one request and returns what went upstream, with random IDs and
// hashes over them replaced.
func tprSend(e *ClaudeExecutor, how, setup, body, session string) string {
	auth, headers := tprClaudeSetup(setup)
	auth.ID = session // turns are counted per credential when a client names no session
	for k := range headers {
		headers.Set(k, strings.ReplaceAll(headers.Get(k), "SESSION", session))
	}
	payload := []byte(strings.ReplaceAll(body, "SESSION", session))
	untouched := string(payload)
	var out strings.Builder
	ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		fmt.Fprintf(&out, "%s %s\n", r.Method, r.URL)
		names := make([]string, 0, len(r.Header))
		for name := range r.Header {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fmt.Fprintf(&out, "%s: %s\n", name, strings.Join(r.Header[name], " | "))
		}
		fmt.Fprintf(&out, "\n%s\n", raw)
		reply, kind := `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`, "application/json"
		if how == "stream" {
			reply, kind = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":1}}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", "text/event-stream"
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {kind}}, Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
	}))
	model := "claude-sonnet-5-5"
	if m := regexp.MustCompile(`"model":"([^"]+)"`).FindStringSubmatch(body); m != nil {
		model = m[1]
	}
	req := cliproxyexecutor.Request{Model: model, Payload: payload}
	opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, OriginalRequest: payload, Headers: headers, Stream: how == "stream"}
	var err error
	switch how {
	case "stream":
		var result *cliproxyexecutor.StreamResult
		if result, err = e.ExecuteStream(ctx, auth, req, opts); err == nil {
			for range result.Chunks {
			}
		}
	case "count":
		_, err = e.CountTokens(ctx, auth, req, opts)
	default:
		_, err = e.Execute(ctx, auth, req, opts)
	}
	if err != nil {
		fmt.Fprintf(&out, "error: %v\n", err)
	}
	if string(payload) != untouched {
		out.WriteString("the payload was changed\n")
	}
	ids := map[string]string{}
	text := tprClaudeUUID.ReplaceAllStringFunc(out.String(), func(id string) string {
		if ids[id] == "" {
			ids[id] = fmt.Sprintf("<uuid-%d>", len(ids))
		}
		return ids[id]
	})
	return tprDigit.ReplaceAllString(text, "cch=<hash>")
}

func TestTPRClaudeRequestIsUnchanged(t *testing.T) {
	level := log.GetLevel()
	log.SetLevel(log.PanicLevel)
	defer log.SetLevel(level)
	n := 0
	session := func() string { n++; return fmt.Sprintf("0199a2c4-0000-4000-8000-%012d", n) }
	for _, setup := range []string{"native", "subagent", "gateway", "plain", "never", "helper", "uncloak", "words", "five minutes"} {
		for _, how := range []string{"stream", "execute", "count"} {
			t.Run(setup+"/"+how, func(t *testing.T) {
				before, after := NewClaudeExecutor(tprConfig(setup)), NewClaudeExecutor(tprConfig(setup))
				cases, sent := tprCases(), 0
				for _, c := range cases {
					a, b := session(), session()
					for turn := range 2 { // the second turn finds the session's state
						enable := reqbody.Disable()
						want := tprSend(before, how, setup, c.body, a)
						enable()
						if got := tprSend(after, how, setup, c.body, b); got != want {
							t.Errorf("%s, turn %d:\n%s", c.name, turn, tprDiff(want, got))
						}
						if strings.HasPrefix(want, "POST ") {
							sent++
						}
					}
				}
				// Tokens for a gateway are counted here, without a request.
				if sent < 2*len(cases)*3/4 && setup+how != "gatewaycount" {
					t.Errorf("only %d of %d requests went upstream", sent, 2*len(cases))
				}
			})
		}
	}
}

// TestTPRSignaturesAreAccepted makes sure the bodies above cover conversations that
// keep their thinking blocks, which is what Claude Code sends.
func TestTPRSignaturesAreAccepted(t *testing.T) {
	body := tprBodyWith()
	sent := tprSend(NewClaudeExecutor(&config.Config{}), "stream", "native", body, "0199a2c4-0000-4000-8000-00000000abcd")
	if got, want := strings.Count(sent, `"type":"thinking"`), strings.Count(body, `"type":"thinking"`); got != want || got == 0 {
		t.Fatalf("%d of %d thinking blocks went upstream", got, want)
	}
	doc := ojson.NewDoc([]byte(body))
	defer reqbody.Track(doc, []byte(body))()
	if !tprSignaturesSettled(doc, "claude-sonnet-5-5", false) || tprMayHoldCommentary(doc) {
		t.Error("an ordinary conversation is not recognised as settled")
	}
}

// TestTPRSigningMatches compares signatures of final bodies.
func TestTPRSigningMatches(t *testing.T) {
	signed := 0
	system := `[` + tprBilling + `,` + tprIdentity + `]`
	var bodies []string
	for _, c := range tprCases() {
		bodies = append(bodies, c.body)
	}
	for _, extra := range [][]string{
		{}, {"max_tokens", "-"}, {"fallbacks", `[{"model":"x","max_tokens":1}]`, "fallback_credit_token", `"t"`},
		{"model", `"a \\" b\\\\"`}, {"messages", `[{"role":"user","content":[{"type":"tool_use","id":"t","name":"n","input":{"model":"m","max_tokens":5,"a":{"fallbacks":[],"max_tokens":1}}},{"type":"text","text":` + tprQuote(tprText(5000)) + `}]}]`},
	} {
		bodies = append(bodies, tprBodyWith(append(extra, "system", system)...), " "+strings.ReplaceAll(tprBodyWith(append(extra, "system", system)...), `":`, `" : `)+"\n")
	}
	for _, body := range bodies {
		raw := []byte(body)
		want, wantErr := signAnthropicMessagesBody([]byte(body))
		doc := ojson.NewDoc(raw)
		release := reqbody.Track(doc, raw)
		got, err := tprSignAnthropicMessagesBody(doc, raw)
		if string(got) != string(want) || fmt.Sprint(err) != fmt.Sprint(wantErr) {
			t.Errorf("signed %s\nwant %s\n(%v, %v)", tprDiff(string(want), string(got)), body[:min(300, len(body))], err, wantErr)
		}
		if string(raw) != body {
			t.Fatal("the body was changed")
		}
		if wantErr == nil && string(want) != body && reqbody.Sound(doc) {
			signed++
		}
		release()
	}
	if signed < 10 {
		t.Errorf("only %d bodies were signed the short way", signed)
	}
}

func tprDiff(want, got string) string {
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	cut := func(s string) string { return s[max(0, i-200):min(len(s), i+200)] }
	return fmt.Sprintf("differs at byte %d\nwant ...%s\n got ...%s", i, cut(want), cut(got))
}

// BenchmarkTPRClaudeRequest measures the phase before the upstream call alone, for
// a 600 KB body: conversations with valid signatures, as they are, and with
// invalid ones, which are dropped.
func BenchmarkTPRClaudeRequest(b *testing.B) {
	log.SetLevel(log.PanicLevel)
	tools := make([]string, 24)
	for i := range tools {
		tools[i] = fmt.Sprintf(`{"name":"tool_%d","description":%s,"input_schema":{"type":"object","properties":{"path":{"type":"string","description":%s}}}}`, i, tprQuote(tprText(900)), tprQuote(tprText(200)))
	}
	system := `[` + tprBilling + `,` + tprIdentity + `,{"type":"text","text":` + tprQuote(tprText(14000)) + `,"cache_control":{"type":"ephemeral"}}]`
	for name, signature := range map[string]string{"valid": tprClaudeSignature(100), "dropped": strings.Repeat("EqQBCkYI", 60)} {
		body := strings.ReplaceAll(tprBodyWith("messages", tprTurns(560, signature), "tools", `[`+strings.Join(tools, ",")+`]`, "system", system, "output_config", `{"effort":"high"}`), "SESSION", "0199a2c4-0000-4000-8000-000000000001")
		for _, setup := range []string{"native", "gateway"} {
			for _, mode := range []string{"off", "on"} {
				b.Run(name+"/"+setup+"/"+mode, func(b *testing.B) {
					if mode == "off" {
						defer reqbody.Disable()()
					}
					auth, headers := tprClaudeSetup(setup)
					headers.Set("X-Claude-Code-Session-Id", "0199a2c4-0000-4000-8000-000000000001")
					ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")), Request: r}, nil
					}))
					e := NewClaudeExecutor(&config.Config{})
					payload := []byte(body)
					b.SetBytes(int64(len(payload)))
					b.ReportAllocs()
					for b.Loop() {
						result, err := e.ExecuteStream(ctx, auth, cliproxyexecutor.Request{Model: "claude-sonnet-5-5", Payload: payload}, cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, OriginalRequest: payload, Headers: headers, Stream: true})
						if err != nil {
							b.Fatal(err)
						}
						for range result.Chunks {
						}
					}
				})
			}
		}
	}
}

// TestTPRSigningScannerFindsTheSameStrings compares the scanner's string reader
// with the byte loop it had.
func TestTPRSigningScannerFindsTheSameStrings(t *testing.T) {
	loop := func(body []byte, start int) int {
		for i := start + 1; i < len(body); i++ {
			switch body[i] {
			case '\\':
				i++
			case '"':
				return i + 1
			}
		}
		return -1
	}
	texts := []string{``, `a`, `\`, `\"`, `\\`, `\\"`, `\\\"`, strings.Repeat(`\`, 41), strings.Repeat(`\`, 40), strings.Repeat("x", 15), strings.Repeat("x", 16) + `\"y`, strings.Repeat(`ab\\\"`, 30), tprText(300)}
	for _, a := range texts {
		for _, b := range texts {
			for _, body := range []string{`"` + a + b + `"`, `"` + a + `"` + b + `"`, `"` + a + b} {
				scanner := claudeCCHJSONScanner{body: []byte(body)}
				start, end, err := scanner.parseString()
				if want := loop([]byte(body), 0); want < 0 {
					if err == nil {
						t.Errorf("%q: end = %d, want an error", body, end)
					}
				} else if err != nil || start != 0 || end != want || scanner.pos != want {
					t.Errorf("%q: start, end = %d, %d (%v), want 0, %d", body, start, end, err, want)
				}
			}
		}
	}
}
