package quota

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/store"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func isNear(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-6 }

// observe records a reading, and makes it the router's current one.
func observe(s *Service, r *router.Router, provider, id string, q engine.Quota) {
	s.Observe(provider, id, q)
	r.Pool(provider).Engine.ApplyPolledQuota(id, q, nil)
}

// request records one request with only output tokens.
func request(s *Service, provider, id, model string, at time.Time, output int64) {
	s.HandleUsage(context.Background(), usage.Record{
		Provider: provider, AuthType: "oauth", AuthID: id, Model: model, ReasoningEffort: "high",
		RequestedAt: at, Latency: 90 * time.Second, Detail: usage.Detail{OutputTokens: output},
	})
}

func report(t *testing.T, s *Service, from, to time.Time) usageReport {
	t.Helper()
	r, err := s.accountUsage(from, to, timeBucket{size: time.Hour}, true)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func benchmarksOf(r usageReport, window string) map[string]benchmark {
	out := map[string]benchmark{}
	for _, b := range r.Benchmarks {
		if b.Window == window {
			out[b.Plan+" "+b.Model] = b
		}
	}
	return out
}

func TestSubscriptionAttribution(t *testing.T) {
	s, _, r := newService(t)
	start := now.Add(-time.Hour)
	observe(s, r, "claude", "claude-a", reading(start, 10, 20, now.Add(week)))
	observe(s, r, "claude", "claude-a", reading(now, 20, 22, now.Add(week)))
	rec := usage.Record{
		AuthID: "claude-a", AuthType: "oauth", Provider: "claude", Model: "claude-opus-5-6", Alias: "alias",
		APIKey: "private-marker", SessionID: "private-marker", RequestedAt: start.Add(time.Minute), Latency: time.Minute,
		ReasoningEffort: "high", ServiceTier: "auto",
		Detail: usage.Detail{InputTokens: 75, OutputTokens: 25, CacheReadTokens: 10, CacheCreationTokens: 3, Speed: "fast"},
	}
	s.HandleUsage(t.Context(), rec)
	s.Flush()
	rec.Failed = true
	rec.Model = "claude-sonnet-5-6"
	s.HandleUsage(t.Context(), rec)
	rec.AuthID = "claude-b"
	s.HandleUsage(t.Context(), rec)
	rec.AuthID = "claude-gone"
	s.HandleUsage(t.Context(), rec)
	rec.AuthType = "api_key"
	s.HandleUsage(t.Context(), rec)
	rec.AuthType = "oauth"
	rec.Generate = usage.GenerateFlag(false)
	s.HandleUsage(t.Context(), rec)

	got := report(t, s, start, now)
	if len(got.Accounts) != 3 {
		t.Fatalf("accounts: %+v", got.Accounts)
	}
	a, b, gone := got.Accounts[0], got.Accounts[1], got.Accounts[2]
	if a.ID != "claude-a" || a.Number != 1 || a.PlanName != "Max 5x" || !isNear(a.PlanPrice, 100) ||
		a.Requests != 2 || a.Failures != 1 || a.Total != 226 || a.CacheRead != 20 || a.CacheCreation != 6 ||
		a.DurationMS != 120_000 || len(a.Workloads) != 2 ||
		a.Workloads[0].Model != "claude-opus-5-6" || a.Workloads[0].Tier != "fast" || a.Workloads[0].Effort != "high" {
		t.Fatalf("usage: %+v", a)
	}
	for _, c := range []struct {
		w    *windowReport
		drop float64
	}{{a.Weekly, 2}, {a.Session, 10}} {
		if c.w.Samples != 2 || !isNear(c.w.Used, c.drop) || c.w.MatchedTokens != 226 || c.w.MatchedPercent != c.drop ||
			!isNear(c.w.TokensPerPercent, 226/c.drop) || !isNear(c.w.CostPerPercent, a.CostUSD/c.drop) ||
			!isNear(c.w.RemainingCost, a.CostUSD/c.drop**c.w.Remaining) {
			t.Fatalf("window: %+v", c.w)
		}
	}
	if b.Number != 2 || b.Requests != 1 || b.Weekly != nil || b.Session != nil {
		t.Fatalf("no quota known: %+v", b)
	}
	if gone.Number != 0 || gone.Requests != 1 || gone.PlanPrice != nil {
		t.Fatalf("removed: %+v", gone)
	}

	e := gin.New()
	registerRoutes(e.Group("/tpr"))
	current.Store(s)
	t.Cleanup(func() { current.Store(nil) })
	for _, q := range []string{"?bucket=bad", "?from=no", "?from=2020-01-01T00:00:00Z"} {
		if code, _ := apiCall(t, e, "GET", "/tpr/usage/accounts"+q); code != 400 {
			t.Fatalf("%s: %d", q, code)
		}
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tpr/usage/accounts?bucket=day", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "private-marker") || strings.Contains(w.Body.String(), "Unpriced") {
		t.Fatalf("response: %d %s", w.Code, w.Body)
	}
}

func TestDropIsSplitByCostAndMergedPerPlan(t *testing.T) {
	s, _, r := newService(t)
	planned := func(q engine.Quota, plan string) engine.Quota { q.Plan = plan; return q }
	start, reset := now.Add(-time.Hour), now.Add(3*day)
	for i, used := range []float64{40, 46, 50} {
		at := start.Add(time.Duration(i) * 30 * time.Minute)
		observe(s, r, "claude", "claude-a", planned(reading(at, used, used, reset), "max")) // another name of max5
	}
	observe(s, r, "claude", "claude-b", planned(reading(start, 10, 10, reset), "max5"))
	observe(s, r, "claude", "claude-b", planned(reading(now, 12, 12, reset), "max5"))
	// 1000 output tokens cost $.02 on opus and $.01 on sonnet: 6% is 4 and 2.
	request(s, "claude", "claude-a", "claude-opus-5-6", start.Add(time.Minute), 1000)
	request(s, "claude", "claude-a", "claude-sonnet-5-6", start.Add(2*time.Minute), 1000)
	// Then 4% of opus alone, and 2% on the other account.
	request(s, "claude", "claude-a", "claude-opus-5-6", start.Add(40*time.Minute), 2000)
	request(s, "claude", "claude-b", "claude-opus-5-6", start.Add(40*time.Minute), 1000)

	got := report(t, s, start, now)
	for _, window := range []string{WindowWeekly, WindowSession} {
		rows := benchmarksOf(got, window)
		opus, sonnet := rows["max5 claude-opus-5-6"], rows["max5 claude-sonnet-5-6"]
		if len(rows) != 2 || opus.Accounts != 2 || opus.PlanName != "Max 5x" || opus.Requests != 3 || opus.Tokens != 4000 ||
			!isNear(&opus.Percent, 10) || !isNear(&opus.SoloPercent, 6) || !isNear(&opus.CostUSD, .08) ||
			!isNear(opus.RequestsPerWindow, 30) || !isNear(opus.TokensPerWindow, 40_000) ||
			!isNear(opus.HoursPerWindow, .75) || !isNear(opus.CostPerWindow, .8) {
			t.Fatalf("%s opus: %+v", window, opus)
		}
		if sonnet.Accounts != 1 || !isNear(&sonnet.Percent, 2) || sonnet.SoloPercent != 0 || !isNear(sonnet.TokensPerWindow, 50_000) {
			t.Fatalf("%s sonnet: %+v", window, sonnet)
		}
	}
	models := got.Accounts[0].Series[0].Models
	if len(models) != 2 || models[0].Model != "claude-opus-5-6" || models[0].Tokens != 3000 || !isNear(&models[0].CostUSD, .06) {
		t.Fatalf("series: %+v", got.Accounts[0].Series)
	}
	raw, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("example response: %s", raw)
}

func TestFailedRequestsAreNotPartOfABenchmark(t *testing.T) {
	s, _, r := newService(t)
	start := now.Add(-time.Hour)
	observe(s, r, "claude", "claude-a", reading(start, 0, 10, now.Add(day)))
	observe(s, r, "claude", "claude-a", reading(now, 0, 12, now.Add(day)))
	request(s, "claude", "claude-a", "claude-opus-5-6", start.Add(time.Minute), 1000)
	for range 9 {
		s.HandleUsage(context.Background(), usage.Record{
			Provider: "claude", AuthType: "oauth", AuthID: "claude-a", Model: "claude-opus-5-6",
			ReasoningEffort: "high", RequestedAt: start.Add(time.Minute), Failed: true,
		})
	}
	got := report(t, s, start, now)
	if a := got.Accounts[0]; a.Requests != 10 || a.Failures != 9 {
		t.Fatalf("account: %+v", a)
	}
	for _, row := range got.Benchmarks {
		if row.Window == WindowWeekly && (row.Requests != 1 || !isNear(row.RequestsPerWindow, 50)) {
			t.Fatalf("benchmark: %+v", row)
		}
	}
}

func TestLifetimeReachesBackPastAYear(t *testing.T) {
	s, _, r := newService(t)
	if first, err := s.store.FirstAccountUsage(); err != nil || !first.IsZero() {
		t.Fatalf("nothing recorded: %v %v", first, err)
	}
	old := now.Add(-500 * day)
	observe(s, r, "claude", "claude-a", reading(now, 0, 10, now.Add(day)))
	request(s, "claude", "claude-a", "claude-opus-5-6", old, 1000)
	request(s, "claude", "claude-a", "claude-opus-5-6", now.Add(-time.Hour), 1000)
	s.Flush()
	first, err := s.store.FirstAccountUsage()
	if err != nil || !first.Equal(old.Truncate(time.Minute)) {
		t.Fatalf("first: %v %v", first, err)
	}
	got, err := s.accountUsage(first, now, timeBucket{size: day}, false)
	if err != nil {
		t.Fatal(err)
	}
	a := got.Accounts[0]
	if a.Requests != 2 || len(a.Series) != 2 || a.Weekly != nil || a.Session != nil || len(got.Benchmarks) != 0 {
		t.Fatalf("lifetime: %+v", got)
	}
}

func TestDaysStartAtTheReadersMidnight(t *testing.T) {
	at := time.Date(2026, 12, 26, 3, 30, 0, 0, time.UTC)
	for offset, want := range map[time.Duration]time.Time{
		0:                            time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC),
		-5 * time.Hour:               time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC), // still Christmas in New York
		5*time.Hour + 30*time.Minute: time.Date(2026, 12, 25, 18, 30, 0, 0, time.UTC),
	} {
		if got := (timeBucket{day, offset}).start(at); !got.Equal(want) {
			t.Fatalf("offset %s: %s, want %s", offset, got, want)
		}
	}
}

func TestOnlyAccountsTheRouterCanUseAreUsable(t *testing.T) {
	for state, want := range map[string]bool{"ok": true, "low": true, "exhausted": true, "unknown": true, "off": false, "unavailable": false} {
		if got := (accountInput{number: 1, view: engine.AccountView{State: state}}).usable(); got != want {
			t.Fatalf("%s: usable = %v", state, got)
		}
	}
	if (accountInput{view: engine.AccountView{State: "ok"}}).usable() {
		t.Fatal("a removed account is not usable")
	}
}

func TestReservedQuotaIsReported(t *testing.T) {
	s, _, r := newService(t)
	settings, _ := r.Pool("codex").Engine.Settings()
	settings.AccountLimits = map[string]engine.AccountLimit{"codex-a": {Short: 10, Long: 5}}
	r.Pool("codex").Engine.Configure(settings, nil)
	observe(s, r, "codex", "codex-a", reading(now.Add(-time.Hour), 10, 10, now.Add(day)))
	observe(s, r, "codex", "codex-a", reading(now, 20, 20, now.Add(day)))
	request(s, "codex", "codex-a", "gpt-6.2-sol", now.Add(-time.Minute), 1000)
	a := report(t, s, now.Add(-day), now).Accounts[0]
	if a.Session.Reserved != 10 || a.Weekly.Reserved != 5 {
		t.Fatalf("reserved %d%% and %d%%", a.Session.Reserved, a.Weekly.Reserved)
	}
}

func TestPlanChangeKeepsBenchmarksApart(t *testing.T) {
	s, _, r := newService(t)
	start := now.Add(-2 * time.Hour)
	for i, plan := range []string{"plus", "plus", "pro"} {
		at := start.Add(time.Duration(i) * time.Hour)
		q := reading(at, 0, float64(i*4), now.Add(day))
		q.Plan = plan
		observe(s, r, "codex", "codex-a", q)
		request(s, "codex", "codex-a", "gpt-6.2-sol", at.Add(time.Minute), 1000)
	}
	got := report(t, s, start, now)
	rows := benchmarksOf(got, WindowWeekly)
	plus, pro := rows["plus gpt-6.2-sol"], rows["pro gpt-6.2-sol"]
	if got.Accounts[0].Plan != "pro" || plus.Percent != 4 || pro.Percent != 4 || !isNear(plus.PlanPrice, 20) || !isNear(pro.PlanPrice, 200) {
		t.Fatalf("plans: %+v", rows)
	}
}

func TestUnpricedModelsSplitByTokens(t *testing.T) {
	s, _, r := newService(t)
	start := now.Add(-time.Hour)
	observe(s, r, "codex", "codex-a", reading(start, 0, 10, now.Add(day)))
	observe(s, r, "codex", "codex-a", reading(now, 0, 14, now.Add(day)))
	request(s, "codex", "codex-a", "gpt-6.2-astra", start.Add(time.Minute), 1000)
	request(s, "codex", "codex-a", "gpt-next", start.Add(time.Minute), 3000)
	got := report(t, s, start, now)
	a, rows := got.Accounts[0], benchmarksOf(got, WindowWeekly)
	next := rows["plus gpt-next"]
	if priced := rows["plus gpt-6.2-astra"]; !isNear(&priced.Percent, 1) || !isNear(priced.CostPerWindow, 4) {
		t.Fatalf("priced: %+v", priced)
	}
	if !isNear(&next.Percent, 3) || next.UnpricedTokens != 3000 || !isNear(next.TokensPerWindow, 100_000) || next.CostPerWindow != nil {
		t.Fatalf("unpriced: %+v", next)
	}
	if a.UnpricedTokens != 3000 || !isNear(&a.CostUSD, .04) || a.Weekly.CostPerPercent != nil || !isNear(a.Weekly.TokensPerPercent, 1000) {
		t.Fatalf("account: %+v %+v", a, a.Weekly)
	}

	// A row stored before its price was known is priced when read, and never as
	// long context, because it can be several requests.
	key := store.AccountMinute{Provider: "codex", Account: "codex-a", At: start.Add(-time.Hour), Workload: store.Workload{Model: "gpt-6.2-sol", Tier: "priority"}}
	split := store.TokenSplit{Input: 400_000, CacheRead: 100_000, CacheWriteLong: 1000, Output: 1000}
	if err := s.store.AddAccountUsage(map[store.AccountMinute]store.UsageCounts{key: {TokenCounts: store.TokenCounts{Total: split.Total()}, Unpriced: split}}); err != nil {
		t.Fatal(err)
	}
	// 2 * (400000*2 + 100000*.1 + 1000*5 + 1000*10)
	if late := report(t, s, key.At, key.At.Add(time.Minute)).Accounts[0]; late.UnpricedTokens != 0 || !isNear(&late.CostUSD, 1.65) {
		t.Fatalf("priced late: %+v", late)
	}
}

func TestNoFigureBelowOnePercent(t *testing.T) {
	s, _, r := newService(t)
	start := now.Add(-time.Hour)
	observe(s, r, "codex", "codex-a", reading(start, 5, 10, now.Add(day)))
	observe(s, r, "codex", "codex-a", reading(now, 6, 10.9, now.Add(day)))
	request(s, "codex", "codex-a", "gpt-6.2-sol", start.Add(time.Minute), 1000)
	got := report(t, s, start, now)
	weekly, session := got.Accounts[0].Weekly, got.Accounts[0].Session
	low, enough := benchmarksOf(got, WindowWeekly)["plus gpt-6.2-sol"], benchmarksOf(got, WindowSession)["plus gpt-6.2-sol"]
	if !isNear(&low.Percent, .9) || low.RequestsPerWindow != nil || low.TokensPerWindow != nil || low.HoursPerWindow != nil || low.CostPerWindow != nil ||
		weekly.TokensPerPercent != nil || weekly.CostPerPercent != nil || weekly.RemainingCost != nil {
		t.Fatalf("0.9%%: %+v %+v", low, weekly)
	}
	if !isNear(enough.RequestsPerWindow, 100) || !isNear(session.TokensPerPercent, 1000) {
		t.Fatalf("1%%: %+v %+v", enough, session)
	}
}

func TestCurrentWindowReachesBackBeforeThePeriod(t *testing.T) {
	s, _, r := newService(t)
	reset := now.Add(2 * day) // the window began five days ago
	at := now.Add(-4 * day)
	observe(s, r, "claude", "claude-a", reading(at, 0, 5, reset))
	observe(s, r, "claude", "claude-a", reading(at.Add(time.Hour), 0, 25, reset))
	observe(s, r, "claude", "claude-a", reading(now.Add(-time.Hour), 0, 30, reset))
	observe(s, r, "claude", "claude-a", reading(now, 0, 40, reset))
	request(s, "claude", "claude-a", "claude-opus-5-6", at.Add(time.Minute), 1000)
	request(s, "claude", "claude-a", "claude-sonnet-5-6", now.Add(-30*time.Minute), 500)
	request(s, "claude", "claude-a", "claude-haiku-5-5", now.Add(-6*day), 500) // the window before
	// Another account's usage outside its period and window does not list it.
	observe(s, r, "claude", "claude-b", reading(now, 0, 1, now.Add(6*day)))
	request(s, "claude", "claude-b", "claude-opus-5-6", at, 1000)

	got := report(t, s, now.Add(-2*time.Hour), now)
	if len(got.Accounts) != 1 {
		t.Fatalf("accounts: %+v", got.Accounts)
	}
	a := got.Accounts[0]
	cur := a.Weekly.Current
	if a.Total != 500 || len(a.Workloads) != 1 || a.Weekly.MatchedPercent != 10 || a.Weekly.Samples != 2 {
		t.Fatalf("the period: %+v %+v", a, a.Weekly)
	}
	if !cur.Since.Equal(now.Add(-5*day)) || cur.Used != 40 || len(cur.Models) != 2 ||
		cur.Models[0].Model != "claude-opus-5-6" || !isNear(&cur.Models[0].Percent, 20) || cur.Models[0].Tokens != 1000 || cur.Models[0].Requests != 1 ||
		!isNear(&cur.Models[1].Percent, 10) || !isNear(&cur.Unattributed, 10) {
		t.Fatalf("current: %+v", cur)
	}
}

func TestResetInsideThePeriod(t *testing.T) {
	s, _, r := newService(t)
	reset := now.Add(-90 * time.Minute)
	for _, p := range []struct {
		ago   time.Duration
		used  float64
		reset time.Time
	}{{3 * time.Hour, 60, reset}, {2 * time.Hour, 63, reset}, {time.Hour, 2, reset.Add(week)}, {0, 7, reset.Add(week)}} {
		observe(s, r, "claude", "claude-a", reading(now.Add(-p.ago), 0, p.used, p.reset))
		request(s, "claude", "claude-a", "claude-opus-5-6", now.Add(-p.ago+time.Minute), 1000)
	}
	got := report(t, s, now.Add(-4*time.Hour), now)
	w := got.Accounts[0].Weekly
	// 3 before, 2 across the reset and 5 after. The interval with the reset is not matched.
	if !isNear(w.Used, 10) || w.MatchedPercent != 8 || w.MatchedTokens != 2000 || !w.Current.Since.Equal(reset) ||
		!isNear(&w.Current.Models[0].Percent, 5) || !isNear(&w.Current.Unattributed, 2) {
		t.Fatalf("reset: %+v %+v", w, w.Current)
	}
}

func TestPace(t *testing.T) {
	s, _, r := newService(t)
	reset := now.Add(20 * time.Hour)
	start := now.Add(-24 * time.Hour)
	// 24% in 24 hours leaves 56% at the reset; 72% in 24 hours runs out.
	for id, used := range map[string]float64{"claude-a": 24, "claude-b": 72} {
		observe(s, r, "claude", id, reading(start, 0, 0, reset))
		observe(s, r, "claude", id, reading(now, 0, used, reset))
		request(s, "claude", id, "claude-opus-5-6", now.Add(-time.Minute), 10)
	}
	got := report(t, s, now.Add(-time.Hour), now)
	a, b := got.Accounts[0].Weekly, got.Accounts[1].Weekly
	if a.BurnPerHour != 1 || !isNear(a.Projected, 56) || a.EmptyAt != nil || !a.ResetAt.Equal(reset) || a.WindowMinutes != 10080 || a.Stale {
		t.Fatalf("lasts: %+v", a)
	}
	emptyAt := now.Add(9*time.Hour + 20*time.Minute) // 28% at 3 an hour
	if b.BurnPerHour != 3 || !isNear(b.Projected, 0) || b.EmptyAt == nil || b.EmptyAt.Sub(emptyAt).Abs() > time.Second {
		t.Fatalf("runs out: %+v", b)
	}
	if idle := got.Accounts[0].Session; idle.BurnPerHour != 0 || idle.Projected != nil || idle.EmptyAt != nil {
		t.Fatalf("no burn: %+v", idle)
	}
}

func TestMatchExcludesResetsGapsAndUnobservedUsage(t *testing.T) {
	var rows []store.AccountUsage
	var samples []store.Sample
	for i, left := range []float64{60, 58, 97, 95, 94, 93} {
		at := now.Add(time.Duration(i) * time.Hour)
		if i == 5 {
			at = at.Add(3 * time.Hour)
		}
		reset := now.Add(week)
		if i < 2 {
			reset = now.Add(90 * time.Minute)
		}
		samples = append(samples, store.Sample{At: at, Long: &store.WindowSample{Remaining: left, ResetAt: reset}})
		if i != 3 {
			rows = append(rows, store.AccountUsage{AccountMinute: store.AccountMinute{At: at}, UsageCounts: store.UsageCounts{TokenCounts: store.TokenCounts{Total: 100}}})
		}
	}
	a := accountInput{rows: rows, samples: samples, view: engine.AccountView{Long: &engine.WindowView{Estimated: true}}}
	w, _ := a.windowUsage(WindowWeekly, now, now.Add(day), now.Add(day))
	if !isNear(w.Used, 9) || w.MatchedTokens != 200 || w.MatchedPercent != 4 || *w.TokensPerPercent != 50 || !w.Stale || w.RemainingCost != nil || w.Current != nil {
		t.Fatalf("mixed coverage: %+v", w)
	}
}

func TestCompactedQuotaMatchesSameHoursTokens(t *testing.T) {
	s, _, _ := newService(t)
	start := now.Add(-40 * day)
	for i, n := range []int64{1000, 2000, 3000} {
		at := start.Add(time.Duration(i) * time.Hour)
		s.Observe("codex", "codex-a", reading(at.Add(50*time.Minute), float64(i), float64(i), now.Add(week)))
		request(s, "codex", "codex-a", "gpt-6.2-sol", at.Add(15*time.Minute), n)
	}
	before := report(t, s, start, now).Accounts[0]
	if err := s.store.ApplyRetention(now); err != nil {
		t.Fatal(err)
	}
	a := report(t, s, start, now).Accounts[0]
	if a.usageCounts != before.usageCounts || a.Total != 6000 || !isNear(&a.CostUSD, .06) || a.DurationMS != 270_000 {
		t.Fatalf("sums: %+v, before %+v", a, before)
	}
	if a.Weekly.MatchedTokens != 5000 || a.Weekly.MatchedPercent != 2 || len(a.Series) != 3 || *a.Series[2].Used != 1 {
		t.Fatalf("compacted: %+v %+v", a, a.Weekly)
	}
	// History without a current reading has nothing running.
	if a.Weekly.Remaining != nil || a.Weekly.Current != nil || !a.Weekly.Stale {
		t.Fatalf("no current reading: %+v", a.Weekly)
	}
}
