package router

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type benchExecutor struct{ coreauth.ProviderExecutor }

func (benchExecutor) Identifier() string { return "codex" }

// BenchmarkSelectAuth is a whole selection in the auth manager with the router in
// front: filtering the accounts, the routing decision and copying the chosen one.
func BenchmarkSelectAuth(b *testing.B) {
	r, request := benchRouter(b)
	m := coreauth.NewManager(nil, nil, nil)
	m.RegisterExecutor(benchExecutor{})
	models := make([]*registry.ModelInfo, 0, 20)
	for i := range 20 {
		models = append(models, &registry.ModelInfo{ID: fmt.Sprintf("model-%d", i)})
	}
	models = append(models, &registry.ModelInfo{ID: "gpt-6-luna"})
	for i := range benchAccounts {
		id := fmt.Sprintf("codex-user%d@example.com-plus.json", i)
		now := time.Now().Format(time.RFC3339)
		_, err := m.Register(context.Background(), &coreauth.Auth{ID: id, FileName: id, Provider: "codex", Label: "user", Status: coreauth.StatusActive,
			Attributes: map[string]string{"path": "/data/auth/" + id, "source": "/data/auth/" + id, "plan_type": "plus", "auth_kind": "oauth", "websockets": "true"},
			Metadata: map[string]any{"type": "codex", "email": "user@example.com", "account_id": "0199a2c4-0000-7000-8000-000000000001", "plan_type": "plus",
				"access_token": strings.Repeat("x", 1800), "id_token": strings.Repeat("y", 1800), "refresh_token": strings.Repeat("z", 90),
				"expired": time.Now().Add(240 * time.Hour).Format(time.RFC3339), "last_refresh": now, "disabled": false},
			ModelStates: map[string]*coreauth.ModelState{"gpt-6-luna": {Status: coreauth.StatusActive}, "model-1": {Status: coreauth.StatusActive}},
		})
		if err != nil {
			b.Fatal(err)
		}
		registry.GetGlobalRegistry().RegisterClient(id, "codex", models)
		b.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
	}
	m.SetSchedulerFront(r)
	reqs := make([]http.Header, 500)
	for i := range reqs {
		reqs[i] = http.Header(request(i).Options.Headers)
	}
	before := r.Pool(engine.ProviderCodex).Engine.View(1).Picks
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		opts := cliproxyexecutor.Options{Headers: reqs[i%len(reqs)], Metadata: map[string]any{"canonical_session_id": "codex:x", "requested_model": "gpt-6-luna"}}
		if _, err := m.SelectAuth(context.Background(), "codex", "gpt-6-luna", opts); err != nil {
			b.Fatal(err)
		}
		i++
	}
	if picks := r.Pool(engine.ProviderCodex).Engine.View(1).Picks - before; picks < int64(i) {
		b.Fatalf("the router decided %d of %d selections", picks, i)
	}
}
