package router

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
)

// resetFakeHost adds banked resets to fakeHost.
type resetFakeHost struct {
	*fakeHost
	mu      sync.Mutex
	resets  map[string][]engine.BankedReset
	listErr error
	outcome ResetOutcome
	useErr  error
	lists   []string
	used    []string
}

func (f *resetFakeHost) ListResets(_ context.Context, _ string, id string) ([]engine.BankedReset, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists = append(f.lists, id)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]engine.BankedReset(nil), f.resets[id]...), nil
}

func (f *resetFakeHost) UseReset(_ context.Context, _ string, id string, r engine.BankedReset) (ResetOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.used = append(f.used, id+":"+r.ID)
	return f.outcome, f.useErr
}

func newResetPool(t *testing.T) (*Pool, *resetFakeHost) {
	t.Helper()
	r, host := newTestRouter(t)
	rh := &resetFakeHost{fakeHost: host, resets: map[string][]engine.BankedReset{}, outcome: ResetOutcome{Spent: true, Code: "reset"}}
	pool := r.Pool("codex")
	pool.host = rh
	pool.persist = false
	now := time.Now()
	for _, id := range []string{"codex-a.json", "codex-b.json"} {
		pool.Engine.ApplyPolledQuota(id, engine.Quota{ObservedAt: now, Source: "poll",
			Long: &engine.Window{UsedPercent: 40, WindowMinutes: 10080, ResetAt: now.Add(72 * time.Hour), ObservedAt: now}}, nil)
	}
	return pool, rh
}

// lastHistory returns the newest banked-reset history entry.
func lastHistory(p *Pool) string {
	for _, h := range p.Engine.View(0).History {
		if h.Kind == "reset" {
			return h.Reason
		}
	}
	return ""
}

func TestRunResetsSpendsExpiringReset(t *testing.T) {
	pool, host := newResetPool(t)
	now := time.Now()
	host.resets["codex-a.json"] = []engine.BankedReset{{ID: "c1", ExpiresAt: now.Add(10 * time.Minute)}}
	host.resets["codex-b.json"] = []engine.BankedReset{{ID: "c2", ExpiresAt: now.Add(5 * time.Hour)}}
	tracks := map[string]*resetTrack{}

	wait := pool.runResets(context.Background(), host, tracks, now)
	if got := strings.Join(host.used, ","); got != "codex-a.json:c1" {
		t.Fatalf("used = %q, want only the expiring reset", got)
	}
	if !strings.Contains(lastHistory(pool), "used a banked reset") {
		t.Fatalf("history = %q", lastHistory(pool))
	}
	if wait <= 0 || wait > resetIdleWait {
		t.Fatalf("wait = %v", wait)
	}
	// Claude-only and other-provider accounts are never read by the Codex pool.
	for _, id := range host.lists {
		if !strings.HasPrefix(id, "codex-") {
			t.Fatalf("read %s from the codex pool", id)
		}
	}

	// A second pass right away neither re-reads nor spends again.
	host.lists = nil
	pool.runResets(context.Background(), host, tracks, now.Add(time.Second))
	if len(host.used) != 1 || len(host.lists) != 0 {
		t.Fatalf("second pass used %v, read %v", host.used, host.lists)
	}

	// After the hold, a reset still due on the same account is spent.
	host.resets["codex-a.json"] = []engine.BankedReset{{ID: "c3", ExpiresAt: now.Add(40 * time.Minute)}}
	pool.runResets(context.Background(), host, tracks, now.Add(31*time.Minute))
	if got := strings.Join(host.used, ","); got != "codex-a.json:c1,codex-a.json:c3" {
		t.Fatalf("used = %q", got)
	}
}

func TestRunResetsOffSpendsNothing(t *testing.T) {
	pool, host := newResetPool(t)
	s, _ := pool.Engine.Settings()
	s.AutoUseExpiringResets = false
	pool.Engine.Configure(s, nil)
	host.resets["codex-a.json"] = []engine.BankedReset{{ID: "c1", ExpiresAt: time.Now().Add(time.Minute)}}
	pool.runResets(context.Background(), host, map[string]*resetTrack{}, time.Now())
	if len(host.lists) != 0 || len(host.used) != 0 {
		t.Fatalf("off but read %v, used %v", host.lists, host.used)
	}
}

func TestRunResetsUnknownOutcomeHolds(t *testing.T) {
	pool, host := newResetPool(t)
	now := time.Now()
	host.resets["codex-a.json"] = []engine.BankedReset{{ID: "c1", ExpiresAt: now.Add(20 * time.Minute)}}
	host.useErr = ErrResetOutcomeUnknown
	tracks := map[string]*resetTrack{}
	pool.runResets(context.Background(), host, tracks, now)
	pool.runResets(context.Background(), host, tracks, now.Add(10*time.Minute))
	if len(host.used) != 1 {
		t.Fatalf("an unknown outcome must not be retried soon: %v", host.used)
	}
	if !strings.Contains(lastHistory(pool), "did not confirm") {
		t.Fatalf("history = %q", lastHistory(pool))
	}
}

func TestRunResetsBlockedIsNotedOnce(t *testing.T) {
	pool, host := newResetPool(t)
	now := time.Now()
	host.resets["codex-a.json"] = []engine.BankedReset{{ID: "g1", ExpiresAt: now.Add(20 * time.Minute), Blocker: "not_limited"}}
	tracks := map[string]*resetTrack{}
	pool.runResets(context.Background(), host, tracks, now)
	pool.runResets(context.Background(), host, tracks, now.Add(6*time.Minute))
	if len(host.used) != 0 {
		t.Fatalf("a blocked reset was spent: %v", host.used)
	}
	reads := 0
	for _, id := range host.lists {
		if id == "codex-a.json" {
			reads++
		}
	}
	if reads != 2 {
		t.Fatalf("a blocked due reset should be re-read, got %d reads", reads)
	}
	v := pool.Engine.View(10)
	notes := 0
	for _, h := range v.History {
		if h.Kind == "reset" {
			notes++
		}
	}
	if notes != 1 {
		t.Fatalf("blocked reset noted %d times", notes)
	}

	// Once the account is at its limit, the reset is spent.
	host.resets["codex-a.json"][0].Blocker = ""
	pool.runResets(context.Background(), host, tracks, now.Add(12*time.Minute))
	if len(host.used) != 1 {
		t.Fatalf("used = %v", host.used)
	}
}

func TestRunResetsWaitsForAQuotaRead(t *testing.T) {
	r, host := newTestRouter(t)
	rh := &resetFakeHost{fakeHost: host, resets: map[string][]engine.BankedReset{}}
	pool := r.Pool("codex")
	pool.persist = false
	if wait := pool.runResets(context.Background(), rh, map[string]*resetTrack{}, time.Now()); wait != TickEvery {
		t.Fatalf("wait = %v, want a quick retry", wait)
	}
	if len(rh.lists) != 0 {
		t.Fatalf("read resets before any quota read: %v", rh.lists)
	}
}

func TestRunResetsReadErrorBacksOff(t *testing.T) {
	pool, host := newResetPool(t)
	host.listErr = errors.New("usage endpoint returned HTTP 500")
	tracks := map[string]*resetTrack{}
	now := time.Now()
	pool.runResets(context.Background(), host, tracks, now)
	n := len(host.lists)
	pool.runResets(context.Background(), host, tracks, now.Add(time.Minute))
	if len(host.lists) != n {
		t.Fatalf("read again within the error back-off")
	}
}

func TestParseClaudeResetGrants(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"five_hour":{"utilization":100},"cedar_ember":{"eligible":true,"at_limit":false,"cooldown_until":null,
	  "grants":[
	    {"id":"g_one","resets_total":2,"resets_left":1,"ends_at":"2026-12-01T12:20:00Z","usable_now":true,"use_requires_limit":false},
	    {"id":"g_two","resets_total":1,"resets_left":1,"ends_at":"2026-12-01T13:00:00Z","usable_now":true},
	    {"id":"g_none","resets_total":1,"resets_left":0,"ends_at":"2026-12-01T12:05:00Z","usable_now":true},
	    {"id":"BAD ID","resets_total":1,"resets_left":1,"ends_at":"2026-12-01T12:05:00Z","usable_now":true}
	  ]}}`)
	got, err := parseClaudeResetGrants(body, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if got[0].ID != "g_one" || got[0].Blocker != "" {
		t.Fatalf("g_one = %+v", got[0])
	}
	if got[1].ID != "g_two" || got[1].Blocker != "not_limited" {
		t.Fatalf("g_two = %+v, want not_limited (use_requires_limit defaults on)", got[1])
	}
	if _, err := parseClaudeResetGrants([]byte(`{"five_hour":{}}`), now); err == nil {
		t.Fatal("a missing block must be an error")
	}
}

func TestParseCodexResetCredits(t *testing.T) {
	body := []byte(`{"available_count":2,"credits":[
	  {"id":"a","reset_type":"codex_rate_limits","status":"available","expires_at":"2026-12-02T00:00:00Z"},
	  {"id":"b","reset_type":"codex_rate_limits","status":"redeemed","expires_at":"2026-12-02T00:00:00Z"},
	  {"id":"c","reset_type":"other","status":"available","expires_at":"2026-12-02T00:00:00Z"},
	  {"id":"d","reset_type":"codex_rate_limits","status":"available","expires_at":1796256000}
	]}`)
	got, err := parseCodexResetCredits(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "d" || got[1].ExpiresAt.Unix() != 1796256000 {
		t.Fatalf("got %+v", got)
	}
}
