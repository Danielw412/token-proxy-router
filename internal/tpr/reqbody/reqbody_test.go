package reqbody

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody/reqbodytest"
)

const cc = reqbodytest.CacheControl

var pad = reqbodytest.Pad

// The tests compare every answer with the plain walk over the document that
// upstream does for the same question.

// walk calls visit for each content block as upstream's functions see them.
func walk(messages ojson.Result, visit func(path string, message, block ojson.Result)) {
	if !messages.IsArray() {
		return
	}
	for i, m := range messages.Array() {
		content := m.Get("content")
		if !content.IsArray() {
			continue
		}
		for j, b := range content.Array() {
			visit(fmt.Sprintf("messages.%d.content.%d", i, j), m, b)
		}
	}
}

func contains(messages ojson.Result, want func(block ojson.Result) bool) bool {
	found := false
	walk(messages, func(_ string, _, b ojson.Result) { found = found || want(b) })
	return found
}

func text(s string) string {
	if len(s) > 600 {
		return s[:300] + " ... " + s[len(s)-300:]
	}
	return s
}

// checkDoc compares the answers about a tracked doc with walks over the same text.
func checkDoc(t *testing.T, doc *ojson.Doc) {
	t.Helper()
	before := doc.String()
	plain := ojson.Get(before, "messages")
	fail := func(what string, args ...any) {
		t.Helper()
		t.Errorf(what+"\nin %s", append(args, text(before))...)
	}
	for _, types := range [][]string{{"web_search_tool_result"}, {"tool_addition"}, {"thinking", "redacted_thinking"}} {
		if got := Messages(doc, types...); got.Raw != plain.Raw {
			if got.Exists() || contains(plain, func(b ojson.Result) bool {
				typ := strings.TrimSpace(b.Get("type").String())
				return typ == types[0] || typ == types[len(types)-1]
			}) {
				fail("Messages(%v) = %q", types, text(got.Raw))
			}
		}
	}
	if got := AdvisorMessages(doc); got.Raw != plain.Raw {
		if got.Exists() || contains(plain, func(b ojson.Result) bool {
			typ, inner := b.Get("type").String(), b.Get("content")
			nested := inner.IsObject() && inner.Get("type").String() == advisorResultType
			for _, sub := range inner.Array() {
				nested = nested || inner.IsArray() && sub.Get("type").String() == advisorResultType
			}
			return typ == "server_tool_use" || typ == "advisor_tool_result" || typ == advisorResultType || nested
		}) {
			fail("AdvisorMessages = %q", text(got.Raw))
		}
	}
	system := func(messages ojson.Result) (out string) {
		if messages.IsArray() {
			for _, m := range messages.Array() {
				if m.Get("role").String() == "system" {
					out += m.Raw + "\n"
				}
			}
		}
		return out
	}
	if got, want := system(SystemMessages(doc)), system(plain); got != want {
		fail("SystemMessages = %q, want %q", got, want)
	}
	if got := EmptyTextMessages(doc); got.Raw != plain.Raw {
		if got.Exists() || contains(plain, func(b ojson.Result) bool { return b.Get("type").String() == "text" && b.Get("text").Raw == `""` }) {
			fail("EmptyTextMessages = %q", text(got.Raw))
		}
	}
	if got := ToolIDMessages(doc); got.Raw != plain.Raw {
		if got.Exists() || contains(plain, func(b ojson.Result) bool {
			id := b.Get(map[string]string{"tool_use": "id", "tool_result": "tool_use_id"}[b.Get("type").String()] + "")
			return strings.HasPrefix(b.Get("type").String(), "tool_") && id.Type == ojson.String && !portable(id.String())
		}) {
			fail("ToolIDMessages = %q", text(got.Raw))
		}
	}
	accept := func(s string) bool { return s == "good" }
	if SignaturesSettled(doc, accept) && contains(plain, func(b ojson.Result) bool {
		switch b.Get("type").String() {
		case "thinking":
			return !accept(b.Get("signature").String())
		case "tool_use":
			return b.Get("signature").Exists() || b.Get("model").Exists() || b.Get("extra_content").Exists()
		}
		return false
	}) {
		fail("SignaturesSettled, but a block is not")
	}
	if !AnySignature(doc, accept) && contains(plain, func(b ojson.Result) bool {
		return b.Get("type").String() == "thinking" && accept(b.Get("signature").String())
	}) {
		fail("AnySignature missed one")
	}
	if Sound(doc) {
		seen := map[string]bool{}
		ojson.Parse(before).ForEach(func(key, _ ojson.Result) bool {
			if seen[key.String()] {
				fail("Sound, but %q repeats", key.String())
			}
			seen[key.String()] = true
			return true
		})
		if !ojson.Valid(before) {
			fail("Sound, but the document is not valid")
		}
	}
	var got, want []string
	if EachCacheControl(doc, func(path string, v ojson.Result) bool { got = append(got, path+"="+v.Raw); return true }) {
		for _, part := range []string{"tools", "system"} {
			if array := ojson.Get(before, part); array.IsArray() {
				for i, item := range array.Array() {
					if v := item.Get("cache_control"); v.Exists() {
						want = append(want, fmt.Sprintf("%s.%d=%s", part, i, v.Raw))
					}
				}
			}
		}
		walk(plain, func(path string, _, b ojson.Result) {
			if v := b.Get("cache_control"); v.Exists() {
				want = append(want, path+"="+v.Raw)
			}
		})
		if v := ojson.Get(before, "cache_control"); v.Exists() {
			want = append(want, "="+v.Raw)
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			fail("EachCacheControl = %q, want %q", got, want)
		}
	} else if got != nil {
		fail("EachCacheControl called visit and reported false")
	}
	if after := doc.String(); after != before {
		fail("questions changed the document to %s", text(after))
	}
}

func check(t *testing.T, body string) {
	t.Helper()
	raw := []byte(body)
	doc := ojson.NewDoc(raw)
	release := Track(doc, raw)
	if got := doc.String(); got != body {
		t.Errorf("Track changed the document\nfrom %s\n  to %s", text(body), text(got))
	}
	checkDoc(t, doc)
	// The same questions after edits inside and outside the messages.
	for _, e := range []func(){
		func() { _ = doc.Set("model", "other") },
		func() { _ = doc.Delete("messages.0.content.0.cache_control") },
		func() { _ = doc.Set("messages.0.content.0.type", "thinking") },
		func() {
			_ = doc.SetRaw("messages.1", `{"role":"system","content":[{"type":"text","text":"",`+cc+`}]}`)
		},
		func() { _ = doc.Delete("messages.0") },
		func() { _ = doc.Set("cache_control.ttl", "1h") },
	} {
		if !ojson.Valid(body) {
			break // edits of malformed text promise nothing
		}
		e()
		checkDoc(t, doc)
	}
	release()
	if _, left := docs.Load(doc); left {
		t.Error("the document is still tracked")
	}
	checkViews(t, body)
}

// settingPaths are the settings that upstream reads from a stand-in.
var settingPaths = []string{"model", "stream", "thinking", "thinking.type", "thinking.budget_tokens", "output_config.effort", "service_tier", "generate", "reasoning.effort", "max_tokens", "metadata.user_id", "cache_control", "missing", "missing.x"}

func checkViews(t *testing.T, body string) {
	t.Helper()
	raw := []byte(body)
	doc := ojson.NewDoc(raw)
	defer Track(doc, raw)()
	small := string(ForHeaders(doc, raw))
	settings := string(Settings(raw))
	if string(raw) != body {
		t.Fatalf("a view changed the body %s", text(body))
	}
	if !ojson.Valid(body) {
		if small != body || settings != body {
			t.Errorf("invalid JSON was shortened: %s", text(body))
		}
		return
	}
	read := Reader(raw)
	for _, path := range settingPaths {
		want := ojson.Get(body, path)
		for name, got := range map[string]ojson.Result{"ForHeaders": ojson.Get(small, path), "Settings": ojson.Get(settings, path), "Reader": read(path)} {
			if got.Raw != want.Raw || got.Type != want.Type || got.Str != want.Str || got.Num != want.Num {
				t.Errorf("%s: %s = %q, want %q\nin %s", name, path, got.Raw, want.Raw, text(body))
			}
		}
	}
	if small != body {
		if !ojson.Valid(small) {
			t.Errorf("ForHeaders is not JSON: %s", text(small))
		}
		if strings.Contains(body, `"evict_on_complete"`) != strings.Contains(small, `"evict_on_complete"`) {
			t.Errorf("ForHeaders lost evict_on_complete of %s", text(body))
		}
		skeleton := func(s string) (out string) {
			messages := ojson.Get(s, "messages")
			if tools := ojson.Get(s, "tools"); tools.IsArray() {
				for _, tool := range tools.Array() {
					out += "tool:" + tool.Get("name").Raw + tool.Get("type").Raw + tool.Get("cache_control").Raw + tool.Get("defer_loading").Raw + "\n"
				}
			}
			all := messages.Array()
			out += fmt.Sprint(min(len(all), 4)) + "\n"
			for i, m := range all {
				line := ""
				var blocks []ojson.Result
				if content := m.Get("content"); content.IsArray() {
					blocks = content.Array()
				}
				for _, b := range blocks {
					typ := b.Get("type").String()
					if allowed := boringBlocks[typ]; allowed != nil {
						b.ForEach(func(key, value ojson.Result) bool {
							if !slices.Contains(allowed, key.String()) {
								line += key.Raw + value.Raw
							}
							return true
						})
						continue
					}
					line += b.Raw
				}
				role := m.Get("role").String()
				if ends := i < 2 || i >= len(all)-2; line != "" || ends || role != "user" && role != "assistant" || m.Get("output_config").Exists() {
					out += role + ":" + m.Get("output_config").Raw + ":" + fmt.Sprint(m.Get("content").IsArray()) + line + "\n"
				}
			}
			return out
		}
		if got, want := skeleton(small), skeleton(body); got != want {
			t.Errorf("ForHeaders messages:\n%s\nwant\n%s", got, want)
		}
	}
	if settings != body {
		if !ojson.Valid(settings) {
			t.Errorf("Settings is not JSON: %s", text(settings))
		}
		directives := func(s string) (out string) {
			for _, m := range ojson.Get(s, "messages").Array() {
				out += m.Get("output_config").Raw
			}
			for _, item := range ojson.Get(s, "input").Array() {
				if item.Get("type").String() == "configuration_update" {
					out += item.Raw
				}
			}
			return out
		}
		if got, want := directives(settings), directives(body); got != want {
			t.Errorf("Settings directives = %q, want %q\nin %s", got, want, text(body))
		}
	}
}

func TestAnswersMatchPlainWalks(t *testing.T) {
	for _, body := range reqbodytest.Bodies() {
		check(t, body)
	}
}

// TestRequestsDoNotShareOutlines runs many requests at once, because outlines are
// reused from one request to the next.
func TestRequestsDoNotShareOutlines(t *testing.T) {
	bodies := reqbodytest.Bodies()
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := worker; i < len(bodies); i += 3 {
				check(t, bodies[i])
			}
		})
	}
	wg.Wait()
}

// TestOrdinaryBodiesUseTheOutline makes sure the comparisons above do not pass
// because everything is refused.
func TestOrdinaryBodiesUseTheOutline(t *testing.T) {
	body := `{"model":"m","messages":[{"role":"user","content":"` + pad + `"},{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"good"},{"type":"tool_use","id":"toolu_1","name":"n","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"r",` + cc + `}]}],"system":[{"type":"text","text":"s",` + cc + `}]}`
	raw := []byte(body)
	doc := ojson.NewDoc(raw)
	defer Track(doc, raw)()
	_ = doc.Set("messages.1.content.0.thinking", "edited")
	if Messages(doc, "tool_addition").Exists() || AdvisorMessages(doc).Exists() || SystemMessages(doc).Exists() || EmptyTextMessages(doc).Exists() || ToolIDMessages(doc).Exists() {
		t.Error("a question about something absent was not answered")
	}
	if !Messages(doc, "thinking").Exists() || !SignaturesSettled(doc, func(s string) bool { return s == "good" }) || !UniqueMessages(doc) {
		t.Error("a question about something present was not answered")
	}
	var paths []string
	if !EachCacheControl(doc, func(path string, _ ojson.Result) bool { paths = append(paths, path); return true }) || strings.Join(paths, " ") != "system.0 messages.2.content.0" {
		t.Errorf("cache controls = %v", paths)
	}
	if !Sound(doc) || AnySignature(doc, func(s string) bool { return s == "other" }) || !AnySignature(doc, func(s string) bool { return s == "good" }) {
		t.Error("a question about the whole document was not answered")
	}
	final := doc.Bytes()
	if small := ForHeaders(doc, final); len(small) > 700 {
		t.Errorf("ForHeaders kept %d of %d bytes", len(small), len(final))
	}
	if trackedDoc(doc) != nil {
		t.Error("ForHeaders did not end the tracking")
	}
	if Sound(ojson.NewDoc(raw)) {
		t.Error("an untracked document was called sound")
	}
	if settings := Settings(raw); len(settings) > 100 {
		t.Errorf("Settings = %s", settings)
	}
}

func FuzzAnswers(f *testing.F) {
	for i, body := range reqbodytest.Bodies() {
		if i%5 == 0 && len(body) < 9000 {
			// A shorter text lets the fuzzer reach the structure sooner.
			f.Add(strings.ReplaceAll(body, pad, "p"), true)
			f.Add(strings.ReplaceAll(body, pad, "p"), false)
		}
	}
	f.Fuzz(func(t *testing.T, body string, long bool) {
		if long { // reach the views, which leave small bodies alone
			body = strings.Replace(body, `"p"`, `"`+pad+`"`, 1)
		}
		check(t, body)
	})
}
