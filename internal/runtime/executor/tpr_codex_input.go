package executor

import (
	"bytes"
	"context"
	"io"
	"strconv"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/codexinput"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// A Codex request passes through some twenty steps that each walk all of its
// input items, and for a long session that is most of the time TPR adds. Nearly
// all of those items are plain history that no step changes. So the steps run on a
// body whose input holds only the special items, and the input is put back before
// the first step that reads the plain ones, the check of encrypted reasoning.
//
// This relies on what the steps in between do with input:
//
//   - They change special items one by one, or remove every item of one of the
//     types in tprRemovable. attach carries both over to the whole input.
//   - Nothing else in the request depends on a plain item.
//
// TestTPRDetachedInputMatchesUpstream and its fuzz test compare the request that
// goes out with the one the original path sends. When an upstream merge adds a
// step, they show whether these still hold.

// tprDetachMinInput is the input size in bytes from which detaching pays off.
var tprDetachMinInput = 1 << 10

// tprRemovable are the item types that steps remove from the input: all of them or
// none.
var tprRemovable = map[string]bool{"configuration_update": true, "web_search_call": true}

type tprKeepInputKey struct{}

// tprKeepInput returns a context in which tprDetachInput does nothing.
func tprKeepInput(ctx context.Context) context.Context {
	return context.WithValue(ctx, tprKeepInputKey{}, true)
}

// tprInput is the input of a request whose steps run without its plain items.
type tprInput struct {
	*codexinput.Body
	special []int // where the special items are in the attached input
	req     cliproxyexecutor.Request
	opts    cliproxyexecutor.Options
}

// tprDetachInput gives req and opts a body without the plain input items. They keep
// it for the rest of the request: later code reads only other fields of it. It
// returns nil, and changes nothing, when a step may need the whole input.
func (e *CodexExecutor) tprDetachInput(ctx context.Context, name string, auth *cliproxyauth.Auth, baseModel string, req *cliproxyexecutor.Request, opts *cliproxyexecutor.Options) *tprInput {
	if len(req.Payload) < tprDetachMinInput || opts.SourceFormat != sdktranslator.FormatOpenAIResponse ||
		cliproxyexecutor.ResponseFormatOrSource(*opts) != sdktranslator.FormatOpenAIResponse ||
		ctx.Value(tprKeepInputKey{}) != nil || sdktranslator.RequestHooksActive() {
		return nil
	}
	if len(opts.OriginalRequest) > 0 && !bytes.Equal(opts.OriginalRequest, req.Payload) {
		return nil
	}
	cfg := e.cfg
	if auth != nil && auth.AuthKind() == cliproxyauth.AuthKindAPIKey {
		cfg = cfg.ForAPIKey()
	}
	if cfg != nil && cfg.Codex.OrphanDelegationCompatibility || e.resolveCodexModelIsCompat(auth, *req, baseModel) {
		return nil
	}
	if wholeOriginal, _ := helps.NeedsOriginalPayloadSnapshot(e.cfg, name, baseModel, "codex", *req, *opts, auth); wholeOriginal {
		return nil
	}
	body := codexinput.Take(ctx, req.Payload)
	if body == nil || len(body.Input) < tprDetachMinInput {
		return nil
	}
	lean := body.Lean()
	if body.Compaction && (opts.CompactionHooks != nil || helps.HasRecognizedResponsesCompactionItem(lean)) ||
		ojson.GetBytesNoCopy(lean, "reasoning.experimental").Exists() {
		return nil
	}
	in := &tprInput{Body: body, req: *req, opts: *opts}
	req.Payload = lean
	if len(opts.OriginalRequest) > 0 {
		opts.OriginalRequest = lean
	}
	return in
}

// attach puts the whole input back into doc, with what the steps changed, and
// returns its items. It reports false when it cannot tell what a step did. Then
// the request has to start over with its input kept.
func (in *tprInput) attach(doc *ojson.Doc, items []ojson.Result) ([]ojson.Result, bool) {
	if in == nil {
		return items, true
	}
	input := doc.Get("input")
	if !input.IsArray() {
		return nil, false
	}
	left := input.Array()
	var removed []int
	n := 0
	for _, i := range in.Special {
		typ := in.Items[i].Get("type").String()
		if n < len(left) && left[n].Get("type").String() == typ {
			n++
		} else if tprRemovable[typ] {
			removed = append(removed, i)
		} else {
			return nil, false
		}
	}
	if n != len(left) || doc.SetRaw("input", in.Input) != nil {
		return nil, false
	}
	items, n = in.Items, 0
	gone := 0
	for _, i := range in.Special {
		if gone < len(removed) && removed[gone] == i {
			gone++
			continue
		}
		if item := left[n]; item.Raw != items[i].Raw {
			if doc.SetRaw("input."+strconv.Itoa(i), item.Raw) != nil {
				return nil, false
			}
			items[i] = item
		}
		in.special = append(in.special, i-gone)
		n++
	}
	for k := len(removed) - 1; k >= 0; k-- {
		i := removed[k]
		if doc.Delete("input."+strconv.Itoa(i)) != nil {
			return nil, false
		}
		items = append(items[:i], items[i+1:]...)
	}
	return items, true
}

// logBody returns doc, the finished request, for the request log.
func (in *tprInput) logBody(doc *ojson.Doc) io.WriterTo {
	if in == nil {
		return doc
	}
	return helps.TPRLogBody{Doc: doc, Input: in.Input}
}

// relevant returns the items of the attached input that the steps after the check
// of encrypted reasoning still act on. Those steps repair item IDs, which is only
// needed when an ID is not plain, and read some of the special items.
func (in *tprInput) relevant(items []ojson.Result) []ojson.Result {
	if in == nil || items == nil || !in.PlainIDs {
		return items
	}
	special := make([]ojson.Result, 0, len(in.special))
	for _, i := range in.special {
		special = append(special, items[i])
	}
	return special
}
