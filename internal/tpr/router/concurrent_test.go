package router

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// TestConcurrentUse is for the race detector: requests, readings, saves, settings
// and the panel all at once. Observers keep the quota they were given, as the quota
// history does, while newer readings arrive.
func TestConcurrentUse(t *testing.T) {
	r, _ := newTestRouter(t)
	pool := r.Pool(engine.ProviderCodex)
	var mu sync.Mutex
	latest := map[string]engine.Quota{}
	r.AddObserver(func(_, id string, q engine.Quota) {
		mu.Lock()
		defer mu.Unlock()
		if old, ok := latest[id]; ok && old.Short != nil && old.Short.UsedPercent < 0 {
			t.Error("a window changed after it was handed out")
		}
		latest[id] = q
	})
	path := filepath.Join(t.TempDir(), "state.json")
	ids := []string{"codex-a.json", "codex-b.json"}
	headers := func(i int) http.Header {
		return http.Header{"X-Codex-Primary-Used-Percent": {fmt.Sprint(i % 60)}, "X-Codex-Primary-Window-Minutes": {"300"}, "X-Codex-Primary-Reset-After-Seconds": {"3600"}}
	}
	work := []func(i int){
		func(i int) {
			req := pickReq("codex", map[string][]string{"Session_id": {fmt.Sprint("s", i%50)}, "Thread_id": {fmt.Sprint("t", i%7)}}, ids...)
			if resp, handled, err := r.PickAuth(context.Background(), req); !handled || err != nil || resp.Reject {
				t.Errorf("pick %d: %+v %v %v", i, resp, handled, err)
			}
		},
		func(i int) {
			r.HandleUsage(context.Background(), usage.Record{Provider: "codex", AuthID: ids[i%2], ResponseHeaders: headers(i)})
		},
		func(i int) { r.ObserveHeaders("codex", ids[i%2], headers(i)) },
		func(i int) {
			if _, err := pool.Engine.Save(path); err != nil {
				t.Error(err)
			}
			pool.Engine.Export()
		},
		func(i int) {
			s, _ := pool.Engine.Settings()
			s.AccountOrder = []string{ids[i%2]}
			pool.Engine.Configure(s, nil)
			pool.state(5)
			pool.Engine.DrainOrder()
		},
		func(i int) {
			pool.Engine.Tick()
			_ = pool.Engine.SetSlowDown(0)
			_ = pool.Engine.Select(ids[i%2])
		},
	}
	var wg sync.WaitGroup
	for _, fn := range work {
		for range 2 {
			wg.Go(func() {
				for i := range 60 {
					fn(i)
				}
			})
		}
	}
	wg.Wait()
	st, ok, err := engine.LoadState(path)
	if !ok || err != nil || len(st.Accounts) != 2 {
		t.Fatalf("saved state: ok=%v err=%v accounts=%d", ok, err, len(st.Accounts))
	}
}
