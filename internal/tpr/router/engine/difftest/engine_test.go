package difftest

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
)

var (
	seedsFlag = flag.Int("diff.seeds", 6, "random sequences per provider")
	stepsFlag = flag.Int("diff.steps", 500, "steps per sequence")
)

// TestEngineMatchesReference drives the old and the new engine with the same
// random steps. Run more with -args -diff.seeds=500 -diff.steps=5000.
func TestEngineMatchesReference(t *testing.T) {
	for _, provider := range []string{ProviderCodex, ProviderClaude} {
		for seed := range *seedsFlag {
			t.Run(fmt.Sprintf("%s/%d", provider, seed), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, provider, uint64(seed))
				for w.step = 0; w.step < *stepsFlag; w.step++ {
					w.act()
					if w.chance(0.2) {
						w.compare()
					}
				}
				w.compare()
			})
		}
	}
}

// world is one random sequence: the two engines and what surrounds them.
type world struct {
	t        *testing.T
	r        *rand.Rand
	provider string
	now      time.Time
	ref      *Engine
	sut      *engine.Engine
	settings engine.Settings
	roster   []engine.HostAccount
	outside  []string // accounts that are never in the roster, such as API keys
	quota    map[string]*level
	step     int
	log      []string
	// conversation and kind describe the last request's session.
	conversation, kind int
	stay               bool            // the next request belongs to the same session
	lastPick           string          // the account the last request went to
	away               map[string]bool // accounts the host does not offer now
}

// level is an account's real quota, which readings report with some noise.
type level struct {
	short, long           float64
	shortReset, longReset time.Time
}

func newWorld(t *testing.T, provider string, seed uint64) *world {
	w := &world{t: t, r: rand.New(rand.NewPCG(seed, uint64(len(provider)))), provider: provider,
		now: time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC), quota: map[string]*level{}, away: map[string]bool{}}
	for i := range 2 + w.r.IntN(6) {
		name := string(rune('a' + i))
		w.roster = append(w.roster, engine.HostAccount{ID: provider + "-" + name + "@example.com.json", AuthIndex: strconv.Itoa(i),
			Provider: provider, Email: []string{name + "@example.com", ""}[w.r.IntN(5)/4], Label: "label " + name, Status: "active"})
	}
	w.outside = []string{provider + ":apikey:1", provider + ":apikey:2"}
	w.settings = w.randomSettings()
	clock := func() time.Time { return w.now }
	w.ref = NewForProvider(provider, w.settings, nil, clock)
	w.sut = engine.NewForProvider(provider, w.settings, nil, clock)
	if w.r.IntN(4) > 0 {
		w.observeRoster()
	}
	return w
}

func (w *world) chance(p float64) bool { return w.r.Float64() < p }

func pickOne[T any](w *world, from []T) T { return from[w.r.IntN(len(from))] }

func (w *world) ids() []string {
	ids := make([]string, 0, len(w.roster)+len(w.outside))
	for _, a := range w.roster {
		ids = append(ids, a.ID)
	}
	return append(ids, w.outside...)
}

func (w *world) randomSettings() engine.Settings {
	s := engine.DefaultSettingsFor(w.provider)
	r := w.r
	some := func(p float64) []string {
		var out []string
		for _, id := range w.ids() {
			if w.chance(p) {
				out = append(out, id)
			}
		}
		r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
		return out
	}
	s.SwitchThresholdPercent = pickOne(w, []float64{0, 5, 5, 5, 10, 30, 90})
	s.SwitchBack = w.chance(0.8)
	s.SwitchBackMarginPercent = pickOne(w, []float64{0, 5, 20, 20, 60})
	s.MinDwellMinutes = pickOne(w, []int{0, 1, 20, 20, 120})
	s.CacheWarmMinutes = pickOne(w, []int{0, 5, 30, 30, 240})
	s.Strategy = pickOne(w, []string{"balanced", "priority", "soonest-reset", "most-remaining"})
	if w.chance(0.5) {
		rank := slices.Clone(engine.RankCriteria)
		r.Shuffle(len(rank), func(i, j int) { rank[i], rank[j] = rank[j], rank[i] })
		s.RankBy = rank[:r.IntN(len(rank)+1)]
	}
	if w.chance(0.6) {
		s.AccountOrder = some(0.6)
	}
	if w.chance(0.4) {
		s.ReserveAccounts = some(0.3)
	}
	if w.chance(0.4) {
		s.DisabledAccounts = some(0.25)
	}
	if w.chance(0.3) {
		s.AccountLimits = map[string]engine.AccountLimit{}
		for _, id := range some(0.4) {
			s.AccountLimits[id] = engine.AccountLimit{Short: pickOne(w, []int{0, 5, 20, 100}), Long: pickOne(w, []int{0, 5, 20, 60})}
		}
	}
	s.ManualFallback = pickOne(w, []string{"auto", "auto", "strict"})
	s.QuotaPollMinutes = pickOne(w, []int{0, 2, 10, 60})
	s.StaleAfterMinutes = pickOne(w, []int{1, 30, 300})
	s.ModelLevelLimits = w.chance(0.3)
	s.AutoStartWindows = w.chance(0.5)
	s.StaggerWindows = w.chance(0.5)
	s.HistoryLimit = pickOne(w, []int{10, 25, 200})
	s, _ = s.NormalizeFor(w.provider, nil)
	return s
}

// same reports a difference between the two engines, with the steps that led to it.
func (w *world) same(what string, ref, sut any) {
	w.t.Helper()
	a, errA := json.Marshal(ref)
	b, errB := json.Marshal(sut)
	if errA != nil || errB != nil {
		w.t.Fatal(errA, errB)
	}
	if string(a) != string(b) {
		w.t.Fatalf("step %d: %s differs\n%s\nold %s\nnew %s", w.step, what, strings.Join(w.log[max(0, len(w.log)-12):], "\n"), a, b)
	}
}

func (w *world) note(format string, args ...any) {
	w.log = append(w.log, w.now.Format("Jan 2 15:04:05 ")+fmt.Sprintf(format, args...))
}

func (w *world) compare() {
	w.t.Helper()
	refState, refDirty := w.ref.Export()
	sutState, sutDirty := w.sut.Export()
	w.same("saved state", refState, sutState)
	w.same("dirty flag", refDirty, sutDirty)
	w.same("events", w.ref.DrainEvents(), w.sut.DrainEvents())
	if w.chance(0.3) {
		view := w.sut.View(0)
		w.same("view", w.ref.View(0), view)
		w.same("sessions", w.ref.SessionViews(), w.sut.SessionViews())
		w.same("drain order", w.ref.DrainOrder(), w.sut.DrainOrder())
		w.same("poll targets", w.ref.PollTargets(), w.sut.PollTargets())
		// With an automatic start that is due already, the answer always depended on
		// map order. The view above covers those times.
		if !slices.ContainsFunc(view.Accounts, func(a engine.AccountView) bool { return a.AutoStartAt.Equal(w.now) }) {
			w.same("next start", w.ref.NextStartAt().UTC(), w.sut.NextStartAt().UTC())
		}
		w.same("account IDs", w.ref.AccountIDs(), w.sut.AccountIDs())
	}
}

func (w *world) act() {
	switch n := w.r.IntN(100); {
	case n < 45:
		w.pick()
	case n < 57:
		w.usage()
	case n < 65:
		w.headers()
	case n < 70:
		w.poll()
	case n < 72:
		w.observeRoster()
	case n < 84:
		w.tick()
	case n < 86:
		w.configure()
	case n < 90:
		w.manual()
	case n < 92:
		w.pause()
	case n < 96:
		w.starts()
	case n < 98:
		w.queries()
	case n < 99:
		w.detour()
	default:
		w.restart()
	}
}

// tick moves the clock, often onto the exact moment something expires.
func (w *world) tick() {
	r := w.r
	var d time.Duration
	near := pickOne(w, []time.Duration{-time.Second, 0, 0, 0, time.Second})
	switch n := r.IntN(100); {
	case n < 25:
		d = time.Duration(r.IntN(60)) * time.Second
	case n < 40:
		d = time.Duration(r.IntN(30)) * time.Minute
	case n < 65: // the limits the engine measures from its last pick, switch or note
		d = near + pickOne(w, []time.Duration{detourGrace, detourGrace, time.Minute, historyCoalesce, busyWindow, provisionalWindow, time.Hour,
			time.Duration(w.settings.MinDwellMinutes) * time.Minute, time.Duration(w.settings.CacheWarmMinutes) * time.Minute})
	case n < 75:
		d = time.Duration(r.IntN(6)) * time.Hour
	case n < 78:
		d = time.Duration(r.IntN(60)) * time.Hour
	case n < 80:
		d = -time.Duration(r.IntN(90)) * time.Second
	default:
		id := pickOne(w, w.ids())
		q := w.level(id)
		deadlines := []time.Time{q.shortReset, q.longReset, q.shortReset.Add(-fiveHourMinRunway), w.ref.st.ProvisionalUntil}
		if a := w.ref.st.Accounts[id]; a != nil {
			deadlines = append(deadlines, a.BlockedUntil, a.WindowUntil, a.hostNextRetry)
		}
		deadlines = slices.DeleteFunc(deadlines, func(at time.Time) bool { return !at.After(w.now) })
		if len(deadlines) > 0 {
			d = pickOne(w, deadlines).Sub(w.now) + near
		}
	}
	w.now = w.now.Add(d)
	w.note("clock %+v", d)
	if w.chance(0.6) {
		w.ref.Tick()
		w.sut.Tick()
	}
}

func (w *world) level(id string) *level {
	q := w.quota[id]
	if q == nil {
		q = &level{short: w.r.Float64() * 100, long: w.r.Float64() * 100}
		w.quota[id] = q
	}
	if !q.shortReset.After(w.now) {
		q.short, q.shortReset = 0, w.now.Truncate(10*time.Minute).Add(time.Duration(1+w.r.IntN(30))*10*time.Minute)
	}
	if !q.longReset.After(w.now) {
		// Whole hours, so that some accounts reset exactly a day apart.
		q.long, q.longReset = 0, w.now.Truncate(6*time.Hour).Add(time.Duration(1+w.r.IntN(7*4))*6*time.Hour)
	}
	return q
}

// spend uses some quota, so accounts run low and out as time passes.
func (w *world) spend(id string) *level {
	q := w.level(id)
	step := pickOne(w, []float64{0, 0, 1, 3, 10, 40})
	q.short = min(100, q.short+step)
	q.long = min(100, q.long+step/3)
	return q
}

func (w *world) randomCase(s string) string {
	switch w.r.IntN(4) {
	case 0:
		return strings.ToLower(s)
	case 1:
		return strings.ToUpper(s)
	}
	return http.CanonicalHeaderKey(s)
}

func (w *world) quotaHeaders(id string) map[string][]string {
	q := w.spend(id)
	h := map[string][]string{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"r"}}
	put := func(name, value string) {
		values := []string{value}
		if w.chance(0.05) {
			values = []string{"77", " " + value + " "}
		}
		h[w.randomCase(name)] = values
	}
	num := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	round := func(v float64) float64 { return float64(int(v)) }
	if w.provider == ProviderClaude {
		const p = "anthropic-ratelimit-unified-"
		for _, win := range []struct {
			name  string
			used  float64
			reset time.Time
		}{{"5h", q.short, q.shortReset}, {"7d", q.long, q.longReset}} {
			if w.chance(0.05) {
				continue
			}
			put(p+win.name+"-utilization", pickOne(w, []string{num(round(win.used) / 100), num(round(win.used) / 100), num(round(win.used) / 100), "bad", ""}))
			put(p+win.name+"-reset", pickOne(w, []string{strconv.FormatInt(win.reset.Unix(), 10), strconv.FormatInt(win.reset.Unix(), 10), win.reset.Format(time.RFC3339), "soon", ""}))
			status := "allowed"
			if win.used >= 100 && w.chance(0.7) {
				status = pickOne(w, []string{"rejected", "Rejected"})
			}
			put(p+win.name+"-status", status)
		}
		if w.chance(0.3) {
			put(p+"overage-status", "rejected")
		}
		return h
	}
	for _, win := range []struct {
		name, minutes string
		used          float64
		reset         time.Time
	}{{"primary", "300", q.short, q.shortReset}, {"secondary", "10080", q.long, q.longReset}} {
		if w.chance(0.05) {
			continue
		}
		put("x-codex-"+win.name+"-used-percent", pickOne(w, []string{num(round(win.used)), num(round(win.used)), num(round(win.used)), num(win.used), "NaN"}))
		if w.chance(0.95) {
			put("x-codex-"+win.name+"-window-minutes", win.minutes)
		}
		if w.chance(0.5) {
			put("x-codex-"+win.name+"-reset-at", strconv.FormatInt(win.reset.Unix(), 10))
		} else {
			put("x-codex-"+win.name+"-reset-after-seconds", num(win.reset.Sub(w.now).Seconds()))
		}
	}
	if q.short >= 100 && w.chance(0.4) {
		put("x-codex-limit-reached", pickOne(w, []string{"true", "True", "false"}))
	}
	if w.chance(0.05) {
		put("x-codex-allowed", pickOne(w, []string{"true", "false"}))
	}
	if w.chance(0.3) {
		put("x-codex-plan-type", pickOne(w, []string{"plus", "pro"}))
	}
	return h
}

func (w *world) model() string {
	return pickOne(w, []string{"gpt-6-luna", "gpt-6-luna", " GPT-6-Luna(high)", "claude-opus-5-6", ""})
}

func (w *world) usage() {
	id := pickOne(w, w.ids())
	o := engine.UsageObservation{AuthID: id, Provider: pickOne(w, []string{w.provider, w.provider, strings.ToUpper(w.provider), ""}), Model: w.model(),
		At: w.now.Add(-time.Duration(w.r.IntN(200)) * time.Second), Headers: w.quotaHeaders(id)}
	switch w.r.IntN(20) {
	case 0:
		o.At = time.Time{}
	case 1:
		o.At = w.now.Add(time.Hour)
	case 2:
		o.At = w.now.Add(-7 * time.Hour)
	case 3:
		o.Provider = "gemini"
	case 4:
		o.Headers = nil
	}
	if w.chance(0.25) {
		o.Failed = true
		o.Status = pickOne(w, []int{0, 401, 402, 403, 429, 429, 429, 500})
		o.Body = pickOne(w, []string{
			`{"error":{"type":"usage_limit_reached","resets_in_seconds":3600}}`,
			fmt.Sprintf(`{"error":{"type":"usage_limit_reached","resets_at":%d}}`, w.now.Add(2*time.Hour).Unix()),
			`{"error":{"message":"You have hit your usage limit."}}`, `This request would exceed your account's rate limit`,
			`{"error":{"message":"40000 tokens per minute, usage limit"}}`, "upstream closed", "",
		})
		if w.chance(0.5) {
			o.Headers = nil
		}
		o.LimitRejected = w.chance(0.2)
	}
	w.note("usage %s failed=%v status=%d %v %q", id, o.Failed, o.Status, o.Headers, o.Body)
	w.ref.ObserveUsage(UsageObservation(o))
	w.sut.ObserveUsage(o)
}

func (w *world) headers() {
	id := pickOne(w, w.ids())
	h := w.quotaHeaders(id)
	if w.chance(0.1) {
		h = map[string][]string{"Date": {"x"}}
	}
	at := w.now.Add(-time.Duration(w.r.IntN(5)) * time.Second)
	w.note("headers %s %v", id, h)
	w.ref.ObserveHeaders(id, h, at)
	w.sut.ObserveHeaders(id, h, at)
}

func (w *world) poll() {
	targets := w.sut.PollTargets()
	w.same("poll targets", w.ref.PollTargets(), targets)
	id := pickOne(w, w.ids())
	if len(targets) > 0 {
		id = targets[0].ID
	}
	q := w.spend(id)
	window := func(used float64, minutes int, reset time.Time) (*Window, *engine.Window) {
		win := engine.Window{UsedPercent: float64(int(used)), WindowMinutes: minutes, ResetAt: reset, ObservedAt: w.now}
		switch w.r.IntN(12) {
		case 0:
			return nil, nil
		case 1:
			win.UsedPercent, win.ResetAt, win.NotStarted = 0, time.Time{}, true
		case 2, 3:
			win.UsedPercent, win.ResetAt = 0, w.now.Add(time.Duration(minutes)*time.Minute)
		}
		old := Window(win)
		return &old, &win
	}
	var old Quota
	var cur engine.Quota
	old.Short, cur.Short = window(q.short, 300, q.shortReset)
	old.Long, cur.Long = window(q.long, 10080, q.longReset)
	cur.ObservedAt, cur.Source, cur.Plan = w.now, "poll", pickOne(w, []string{"", "plus", "max5"})
	if w.chance(0.1) {
		cur.ObservedAt = w.now.Add(-time.Hour)
	}
	cur.LimitReached = q.short >= 100 && w.chance(0.8)
	old.ObservedAt, old.Source, old.Plan, old.LimitReached = cur.ObservedAt, cur.Source, cur.Plan, cur.LimitReached
	var err error
	if w.chance(0.1) {
		err = errors.New("usage endpoint returned HTTP 500")
	}
	w.note("poll %s %+v %+v err=%v", id, cur.Short, cur.Long, err)
	w.ref.ApplyPolledQuota(id, old, err)
	w.sut.ApplyPolledQuota(id, cur, err)
}

func (w *world) observeRoster() {
	list := make([]engine.HostAccount, 0, len(w.roster)+1)
	for i := range w.roster {
		a := &w.roster[i]
		if w.chance(0.15) {
			a.Unavailable = !a.Unavailable
			a.NextRetry = pickOne(w, []time.Time{{}, w.now.Add(time.Minute), w.now.Add(time.Hour)})
		}
		if w.chance(0.04) {
			a.Disabled = !a.Disabled
		}
		if w.chance(0.03) {
			a.Email = pickOne(w, []string{"new@example.com", "a@example.com", ""})
		}
		if w.chance(0.05) {
			continue // removed for now
		}
		if w.chance(0.1) {
			a.Plan = "team"
		}
		list = append(list, *a)
	}
	list = append(list, engine.HostAccount{ID: "other.json", Provider: "gemini"}, engine.HostAccount{Provider: w.provider})
	w.note("roster %+v", list)
	old := make([]HostAccount, len(list))
	for i, a := range list {
		old[i] = HostAccount(a)
	}
	w.ref.ObserveAccounts(old)
	w.sut.ObserveAccounts(list)
}

func (w *world) configure() {
	w.settings = w.randomSettings()
	w.note("settings %+v", w.settings)
	w.ref.Configure(w.settings, []string{"w"})
	w.sut.Configure(w.settings, []string{"w"})
}

func (w *world) manual() {
	id := pickOne(w, append(w.ids(), "missing"))
	switch w.r.IntN(5) {
	case 0:
		w.note("pin %s", id)
		w.same("pin", fmt.Sprint(w.ref.Pin(id)), fmt.Sprint(w.sut.Pin(id)))
	case 1:
		w.note("select %s", id)
		w.same("select", fmt.Sprint(w.ref.Select(id)), fmt.Sprint(w.sut.Select(id)))
	default:
		w.note("auto")
		w.ref.SetAuto()
		w.sut.SetAuto()
	}
}

func (w *world) pause() {
	switch w.r.IntN(5) {
	case 0:
		d, every := time.Duration(w.r.IntN(120))*time.Minute, pickOne(w, []int{0, 0, 5, 24, 30})
		w.note("pause %v %d", d, every)
		w.same("pause", fmt.Sprint(w.ref.Pause(d, every)), fmt.Sprint(w.sut.Pause(d, every)))
	case 1:
		n := pickOne(w, []int{0, 0, 5, 240, 300})
		w.note("slow down %d", n)
		w.same("slow down", fmt.Sprint(w.ref.SetSlowDown(n)), fmt.Sprint(w.sut.SetSlowDown(n)))
	case 2:
		w.note("auto-resume")
		w.ref.NoteAutoResume()
		w.sut.NoteAutoResume()
	default:
		w.note("resume")
		w.same("resume", w.ref.Resume(), w.sut.Resume())
	}
	g := w.ref.Gate()
	w.same("gate", g, w.sut.Gate())
	w.same("holding", g.Paused || g.SlowDown > 0, w.sut.Holding())
}

func (w *world) starts() {
	id := pickOne(w, append(w.ids(), "missing", ""))
	switch w.r.IntN(5) {
	case 0:
		delay, stagger := time.Duration(w.r.IntN(300))*time.Minute, time.Duration(w.r.IntN(3)*30)*time.Minute
		a, errA := w.ref.PlanStarts(id, delay, stagger)
		b, errB := w.sut.PlanStarts(id, delay, stagger)
		w.note("plan %s %v %v", id, delay, stagger)
		w.same("plans", a, b)
		w.same("plan error", fmt.Sprint(errA), fmt.Sprint(errB))
	case 1:
		at, daily := w.now.Add(time.Duration(w.r.IntN(600)-10)*time.Minute), w.chance(0.3)
		a, errA := w.ref.PlanManual(id, at, daily)
		b, errB := w.sut.PlanManual(id, at, daily)
		w.note("plan %s at %v daily=%v", id, at, daily)
		w.same("plan", a, b)
		w.same("plan error", fmt.Sprint(errA), fmt.Sprint(errB))
	case 2:
		a, errA := w.ref.CancelStarts("", id)
		b, errB := w.sut.CancelStarts("", id)
		w.note("cancel %s", id)
		w.same("cancelled", a, b)
		w.same("cancel error", fmt.Sprint(errA), fmt.Sprint(errB))
	default:
		due := w.ref.DueStarts()
		w.note("due %+v", due)
		w.same("due starts", due, w.sut.DueStarts())
		for _, p := range due {
			res := engine.StartResult{At: w.now, Account: p.Account, Source: p.Source, Model: "m",
				Status: pickOne(w, []string{StartStarted, StartStarted, StartRunning, StartFailed})}
			if res.Status != StartFailed {
				res.ResetAt = w.now.Add(shortWindow)
			}
			w.ref.RecordStart(StartResult(res))
			w.sut.RecordStart(res)
		}
	}
}

func (w *world) queries() {
	id := pickOne(w, append(w.ids(), "missing"))
	refState, refAt := w.ref.WindowState(id)
	sutState, sutAt := w.sut.WindowState(id)
	w.same("window state", []any{refState, refAt}, []any{sutState, sutAt})
	refShort, refLong := w.ref.UsedPercents(id)
	sutShort, sutLong := w.sut.UsedPercents(id)
	w.same("used", []any{refShort, refLong}, []any{sutShort, sutLong})
	refQuota, refOK := w.ref.QuotaOf(id)
	sutQuota, sutOK := w.sut.QuotaOf(id)
	w.same("quota", []any{refQuota, refOK}, []any{sutQuota, sutOK})
	w.same("at limit", w.ref.AtLimit(id), w.sut.AtLimit(id))
	w.same("quota available", w.ref.QuotaAvailable(id), w.sut.QuotaAvailable(id))
	refIndex, refFound := w.ref.StartTarget(id)
	sutIndex, sutFound := w.sut.StartTarget(id)
	w.same("start target", []any{refIndex, refFound}, []any{sutIndex, sutFound})
	switch w.r.IntN(3) {
	case 0:
		w.ref.ForcePollAll()
		w.sut.ForcePollAll()
	case 1:
		w.ref.RecordReset(id, "used a banked reset", w.now.Add(time.Hour))
		w.sut.RecordReset(id, "used a banked reset", w.now.Add(time.Hour))
	default:
		w.ref.MarkDirty()
		w.sut.MarkDirty()
	}
	w.note("queries %s", id)
}

// restart saves both engines to disk and continues with each from the file the other
// wrote, so that an update and a rollback both keep the state.
func (w *world) restart() {
	w.note("restart")
	refState, _ := w.ref.Export()
	refPath, sutPath := filepath.Join(w.t.TempDir(), "old.json"), filepath.Join(w.t.TempDir(), "new.json")
	indented, err := json.MarshalIndent(refState, "", "  ")
	if err != nil {
		w.t.Fatal(err)
	}
	if err = os.WriteFile(refPath, indented, 0o600); err != nil {
		w.t.Fatal(err)
	}
	w.sut.MarkDirty()
	if saved, errSave := w.sut.Save(sutPath); !saved || errSave != nil {
		w.t.Fatal("state was not saved", errSave)
	}
	if saved, errSave := w.sut.Save(sutPath); saved || errSave != nil {
		w.t.Fatal("an unchanged state was saved again", errSave)
	}
	raw, err := os.ReadFile(sutPath)
	if err != nil {
		w.t.Fatal(err)
	}
	var old State
	if err = json.Unmarshal(raw, &old); err != nil {
		w.t.Fatal("the old release could not read the new file", err)
	}
	state, ok, err := engine.LoadState(refPath)
	if !ok || err != nil {
		w.t.Fatal("the new release could not read the old file", err)
	}
	w.same("state on disk", refState, old)
	w.same("state on disk", refState, state)

	clock := func() time.Time { return w.now }
	w.ref = NewForProvider(w.provider, w.settings, nil, clock)
	w.sut = engine.NewForProvider(w.provider, w.settings, nil, clock)
	w.ref.Restore(old)
	w.sut.Restore(state)
	if w.chance(0.7) {
		w.observeRoster()
	}
}

func (w *world) pick() {
	req := engine.PickRequest{Model: w.model(), Headers: map[string][]string{"User-Agent": {"x"}, "Accept": {"*/*"}}}
	if w.chance(0.1) { // the host stops or starts offering an account, as in a cooldown
		id := pickOne(w, w.ids())
		w.away[id] = !w.away[id] && len(w.away) < 3
		if !w.away[id] {
			delete(w.away, id)
		}
	}
	for _, id := range w.ids() {
		if !w.away[id] && w.chance(0.95) {
			req.Candidates = append(req.Candidates, engine.Candidate{ID: id, Provider: pickOne(w, []string{w.provider, w.provider, " " + strings.ToUpper(w.provider)}), Status: "active"})
		}
	}
	if w.chance(0.05) {
		req.Candidates = req.Candidates[:min(1, len(req.Candidates))]
	}
	if w.chance(0.05) {
		req.Candidates = append(req.Candidates, engine.Candidate{ID: "gemini-1", Provider: "gemini"}, engine.Candidate{Provider: w.provider})
	}
	if len(req.Candidates) > 0 && w.chance(0.05) {
		req.Candidates = append(req.Candidates, req.Candidates[0])
	}
	w.r.Shuffle(len(req.Candidates), func(i, j int) { req.Candidates[i], req.Candidates[j] = req.Candidates[j], req.Candidates[i] })
	w.session(&req)
	if w.chance(0.03) {
		if req.Metadata == nil {
			req.Metadata = map[string]any{}
		}
		req.Metadata["pinned_auth_id"] = pickOne(w, append(w.ids(), "missing", ""))
	}
	w.note("pick %d candidates %v %v", len(req.Candidates), req.Headers, req.Metadata)
	old := PickRequest{Headers: req.Headers, Metadata: req.Metadata, Model: req.Model}
	for _, c := range req.Candidates {
		old.Candidates = append(old.Candidates, Candidate(c))
	}
	want := w.ref.Pick(old)
	got := w.sut.Pick(req)
	w.note("→ %+v", want)
	w.same("pick", want, got)
	w.lastPick = got.AuthID
}

// detour takes the last conversation's account away for about as long as a session
// waits before it moves for good.
func (w *world) detour() {
	if w.lastPick == "" {
		return
	}
	w.stay, w.away = true, map[string]bool{w.lastPick: true}
	w.pick()
	w.now = w.now.Add(detourGrace + pickOne(w, []time.Duration{-time.Second, 0, 0, time.Second}))
	w.note("clock, %v after the account went away", detourGrace)
	w.pick()
	w.stay, w.away = false, map[string]bool{}
}

// session gives a request one of a few conversations, some with subagents and forks.
func (w *world) session(req *engine.PickRequest) {
	h := req.Headers
	put := func(name, value string) { h[w.randomCase(name)] = []string{value} }
	if !w.stay && !w.chance(0.5) { // otherwise the last conversation goes on
		w.conversation, w.kind = w.r.IntN(25), w.r.IntN(12)
	}
	main := "s" + strconv.Itoa(w.conversation)
	child := main + "-" + strconv.Itoa(w.r.IntN(3))
	switch w.kind {
	case 0: // no identity at all
	case 1:
		req.Metadata = map[string]any{"canonical_session_id": "claude:" + main}
	case 2:
		req.Metadata = map[string]any{"canonical_session_id": "claude:" + child, "parent_session_id": "claude:" + main}
	case 3:
		put("X-Claude-Code-Session-Id", main)
		put("X-Claude-Code-Agent-Id", child)
	case 4:
		put("Session_id", main)
		put("Thread_id", child)
		put("X-Openai-Subagent", "review")
	case 5:
		h["X-Codex-Turn-Metadata"] = []string{fmt.Sprintf(`{"session_id":%q,"thread_id":%q,"forked_from_thread_id":%q}`, child, child, main)}
	case 6:
		put("X-Session-ID", child)
		put("X-Parent-Session-ID", main)
	case 7, 8:
		put("X-Claude-Code-Session-Id", main)
	default:
		put("Session_id", main)
		put("Thread_id", main)
		h["X-Codex-Turn-Metadata"] = []string{fmt.Sprintf(`{"session_id":%q,"thread_id":%q,"turn_id":"t"}`, main, main)}
	}
}

// TestLargeStateMatchesReference covers the caps on sessions and parent links.
func TestLargeStateMatchesReference(t *testing.T) {
	w := newWorld(t, ProviderCodex, 1)
	w.observeRoster()
	for i := range maxLinks + 600 {
		w.now = w.now.Add(time.Second / 2)
		req := engine.PickRequest{Candidates: []engine.Candidate{{ID: w.roster[i%2].ID, Provider: w.provider}},
			Headers: map[string][]string{"Session_id": {"s" + strconv.Itoa(i/4)}, "Thread_id": {"t" + strconv.Itoa(i)}}}
		old := PickRequest{Candidates: []Candidate{{ID: w.roster[i%2].ID, Provider: w.provider}}, Headers: req.Headers}
		w.same("pick", w.ref.Pick(old), w.sut.Pick(req))
	}
	w.compare()
	w.ref.Tick()
	w.sut.Tick()
	w.compare()
	w.restart()
	w.compare()
	w.now = w.now.Add(familyTTL - time.Hour)
	w.ref.Tick()
	w.sut.Tick()
	w.compare()
}
