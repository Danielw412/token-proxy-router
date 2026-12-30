package auth

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// copyingFront is a scheduler front that upstream gives copies of everything.
type copyingFront struct {
	decide func(pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool)
	next   PluginScheduler
}

func (f *copyingFront) SetNextScheduler(next PluginScheduler) { f.next = next }
func (f *copyingFront) HasScheduler() bool                    { return true }
func (f *copyingFront) SchedulerWantsAcrossPriorities() bool  { return true }
func (f *copyingFront) PickAuth(ctx context.Context, req pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool, error) {
	if resp, handled := f.decide(req); handled {
		return resp, true, nil
	}
	if f.next == nil {
		return pluginapi.SchedulerPickResponse{}, false, nil
	}
	return f.next.PickAuth(ctx, req)
}

// borrowingFront makes the same decisions from borrowed data.
type borrowingFront struct {
	copyingFront
	owns  string
	lent  []pluginapi.SchedulerPickRequest
	asked int // how often it was asked with copies instead
}

func (f *borrowingFront) PickAuth(ctx context.Context, req pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool, error) {
	f.asked++
	return f.copyingFront.PickAuth(ctx, req)
}

func (f *borrowingFront) Borrows(provider string) bool { return provider == f.owns }
func (f *borrowingFront) PickBorrowed(_ context.Context, req pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool, PluginScheduler) {
	f.lent = append(f.lent, req)
	resp, handled := f.decide(req)
	return resp, handled, f.next
}

// recordingPlugin stands for an upstream scheduler plugin behind the front.
type recordingPlugin struct {
	id   string
	seen []pluginapi.SchedulerPickRequest
}

func (p *recordingPlugin) PickAuth(_ context.Context, req pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool, error) {
	delete(req.Options.Metadata, cliproxyexecutor.SelectionIDMetadataKey) // random
	p.seen = append(p.seen, req)
	return pluginapi.SchedulerPickResponse{Handled: p.id != "", AuthID: p.id}, p.id != "", nil
}

const tprTestModel = "tpr-selection-model"

func tprTestManager(t *testing.T, selector Selector, front SchedulerFront, plugin PluginScheduler) *Manager {
	t.Helper()
	m := NewManager(nil, selector, nil)
	for _, provider := range []string{"codex", "claude"} {
		m.RegisterExecutor(&afterAuthTestExecutor{id: provider})
	}
	for i, id := range []string{"codex-a", "codex-b", "codex-c", "codex-cooling", "codex-off", "claude-a"} {
		a := &Auth{ID: id, Provider: "codex", Status: StatusActive,
			Attributes: map[string]string{"priority": fmt.Sprint(i % 2), "api_key": "k-" + id, "plan_type": "plus"},
			Metadata:   map[string]any{"email": id + "@example.com", "access_token": "t-" + id}}
		switch id {
		case "claude-a":
			a.Provider = "claude"
		case "codex-cooling":
			a.Unavailable, a.NextRetryAfter = true, time.Now().Add(time.Hour)
			a.Quota = QuotaState{Exceeded: true, Reason: "quota", NextRecoverAt: time.Now().Add(time.Hour)}
		case "codex-off":
			a.Disabled = true
		}
		if _, err := m.Register(context.Background(), a); err != nil {
			t.Fatal(err)
		}
		registry.GetGlobalRegistry().RegisterClient(id, a.Provider, []*registry.ModelInfo{{ID: tprTestModel}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
	}
	m.SetPluginScheduler(plugin)
	m.SetSchedulerFront(front)
	return m
}

// TestBorrowedPickMatchesCopies runs the same decisions through a front that gets
// upstream's copies and one that borrows. The outcome must be the same, and a
// scheduler plugin behind them must see exactly the same request.
func TestBorrowedPickMatchesCopies(t *testing.T) {
	choose := func(resp pluginapi.SchedulerPickResponse, handled bool) func(pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool) {
		return func(pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool) { return resp, handled }
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		selector Selector
		decide   func(pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool)
		plugin   *recordingPlugin
		tried    map[string]struct{}
		provider string
		model    string
		metadata map[string]any
	}{
		{name: "chosen", decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-b"}, true)},
		{name: "lower priority chosen", decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-c"}, true)},
		{name: "rejected", decide: choose(pluginapi.SchedulerPickResponse{Handled: true, Reject: true, RejectCode: "code", RejectReason: "why"}, true)},
		{name: "unknown account", decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "gone"}, true), plugin: &recordingPlugin{id: "codex-a"}},
		{name: "cooling account", decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-cooling"}, true)},
		{name: "tried account", decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-b"}, true), tried: map[string]struct{}{"codex-b": {}}},
		{name: "everything tried", decide: choose(pluginapi.SchedulerPickResponse{}, false), tried: map[string]struct{}{"codex-a": {}, "codex-b": {}, "codex-c": {}, "codex-cooling": {}}},
		{name: "only a cooling account left", decide: choose(pluginapi.SchedulerPickResponse{}, false), tried: map[string]struct{}{"codex-a": {}, "codex-b": {}, "codex-c": {}}},
		{name: "passed on, nothing behind", decide: choose(pluginapi.SchedulerPickResponse{}, false)},
		{name: "passed on to a plugin", decide: choose(pluginapi.SchedulerPickResponse{}, false), plugin: &recordingPlugin{id: "codex-c"}},
		{name: "passed on to a plugin that declines", decide: choose(pluginapi.SchedulerPickResponse{}, false), plugin: &recordingPlugin{}},
		{name: "cancelled", ctx: cancelled, decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-b"}, true)},
		{name: "another pool", provider: "claude", decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "claude-a"}, true), plugin: &recordingPlugin{id: "claude-a"}},
		{name: "weighted selector", selector: &WeightedRoundRobinSelector{}, decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-b"}, true)},
		{name: "pinned", metadata: map[string]any{cliproxyexecutor.PinnedAuthMetadataKey: "codex-a"}, decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-a"}, true)},
		{name: "unknown model", model: "no-such-model", decide: choose(pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-a"}, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, provider, model := tc.ctx, tc.provider, tc.model
			if ctx == nil {
				ctx = context.Background()
			}
			if provider == "" {
				provider = "codex"
			}
			if model == "" {
				model = tprTestModel
			}
			type outcome struct {
				auth, index, provider, err string
				executor, selection        bool
				attributes                 map[string]string
				metadata                   map[string]any
				seen                       []pluginapi.SchedulerPickRequest
			}
			run := func(front SchedulerFront, mixed bool) outcome {
				var plugin PluginScheduler
				var recorded *recordingPlugin
				if tc.plugin != nil {
					recorded = &recordingPlugin{id: tc.plugin.id}
					plugin = recorded
				}
				m := tprTestManager(t, tc.selector, front, plugin)
				opts := cliproxyexecutor.Options{Headers: http.Header{"Session_id": {"s"}}, Metadata: map[string]any{"canonical_session_id": "codex:s"}}
				for k, v := range tc.metadata {
					opts.Metadata[k] = v
				}
				var (
					out      outcome
					auth     *Auth
					executor ProviderExecutor
					err      error
				)
				if mixed {
					auth, executor, out.provider, err = m.pickNextMixed(ctx, []string{provider}, model, opts, tc.tried)
				} else {
					auth, executor, err = m.pickNext(ctx, provider, model, opts, tc.tried)
				}
				if auth != nil {
					out.auth, out.index, out.attributes, out.metadata = auth.ID, auth.Index, auth.Attributes, auth.Metadata
					if auth == m.auths[auth.ID] {
						t.Error("the manager's own account was handed out")
					}
				}
				out.err = fmt.Sprintf("%T %v", err, err)
				out.executor = executor != nil
				out.selection = opts.Metadata[cliproxyexecutor.SelectionIDMetadataKey] != nil
				if recorded != nil {
					out.seen = recorded.seen
				}
				return out
			}
			for _, mixed := range []bool{false, true} {
				lender := &borrowingFront{copyingFront: copyingFront{decide: tc.decide}, owns: "codex"}
				want, got := run(&copyingFront{decide: tc.decide}, mixed), run(lender, mixed)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("mixed=%v\n got %+v\nwant %+v", mixed, got, want)
				}
				if provider != "codex" && len(lender.lent) > 0 {
					t.Fatal("a request of another pool was lent to the front")
				}
				if len(lender.lent) > 0 && lender.asked > 0 {
					t.Fatalf("mixed=%v: the front was asked again after it passed the request on", mixed)
				}
				for _, req := range lender.lent {
					for _, c := range req.Candidates {
						if c.Attributes != nil || c.ID == "codex-cooling" || c.ID == "codex-off" {
							t.Fatalf("lent candidate %+v", c)
						}
					}
				}
			}
		})
	}
}

// TestBorrowedPickUsesTheCurrentAccount covers a decision that takes long, as while
// requests are paused: the account may have been replaced or removed meanwhile, and
// the manager must stay usable.
func TestBorrowedPickUsesTheCurrentAccount(t *testing.T) {
	var m *Manager
	during := func() {}
	front := &borrowingFront{owns: "codex", copyingFront: copyingFront{decide: func(pluginapi.SchedulerPickRequest) (pluginapi.SchedulerPickResponse, bool) {
		during()
		return pluginapi.SchedulerPickResponse{Handled: true, AuthID: "codex-b"}, true
	}}}
	m = tprTestManager(t, nil, front, nil)
	during = func() {
		updated, _ := m.GetByID("codex-b")
		updated.Metadata["access_token"] = "renewed"
		if _, err := m.Update(context.Background(), updated); err != nil {
			t.Error(err)
		}
	}
	auth, _, _, err := m.pickNextMixed(context.Background(), []string{"codex"}, tprTestModel, cliproxyexecutor.Options{}, nil)
	if err != nil || auth.Metadata["access_token"] != "renewed" {
		t.Fatalf("auth = %+v, err = %v", auth, err)
	}
	during = func() { m.Remove(context.Background(), "codex-b") }
	auth, _, _, err = m.pickNextMixed(context.Background(), []string{"codex"}, tprTestModel, cliproxyexecutor.Options{}, nil)
	if err != nil || auth == nil || auth.ID != "codex-b" {
		t.Fatalf("auth = %+v, err = %v", auth, err)
	}
}
