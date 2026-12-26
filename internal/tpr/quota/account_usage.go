package quota

import (
	"cmp"
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/store"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	log "github.com/sirupsen/logrus"
)

const maxPendingUsage = 10000

// HandleUsage records only a fixed set of counters and dimensions. An attempt
// belongs to the credential the executor used, even after a routing change.
func (s *Service) HandleUsage(_ context.Context, rec usage.Record) {
	provider := strings.ToLower(strings.TrimSpace(rec.Provider))
	if rec.AuthID == "" || rec.AuthType != coreauth.AuthKindOAuth || rec.Fail.StateOnly || !usage.GenerateEnabled(rec.Generate) {
		return
	}
	if provider != engine.ProviderClaude && provider != engine.ProviderCodex {
		return
	}
	at := rec.RequestedAt
	if at.IsZero() {
		at = s.now()
	}
	key := store.AccountMinute{
		Provider: provider, Account: rec.AuthID, At: at.UTC().Truncate(time.Minute),
		Workload: store.Workload{
			Model:  router.SanitizeError(cmp.Or(rec.Model, rec.Alias, "unknown")),
			Effort: router.SanitizeError(rec.ReasoningEffort),
			Tier:   router.SanitizeError(servedTier(provider, rec)),
		},
	}
	counts := countTokens(provider, key.Tier, key.Model, rec)
	if rec.Failed {
		counts.Failures = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped.Load() {
		s.bufferUsage(key, counts)
	}
}

// servedTier is the tier a request ran at, which can differ from the one it asked
// for. Claude reports its fast mode as a speed, and its requested service tier says
// nothing about that.
func servedTier(provider string, rec usage.Record) string {
	served := cmp.Or(rec.ResponseServiceTier, rec.Detail.ResponseServiceTier)
	if provider == engine.ProviderClaude {
		served = cmp.Or(rec.Detail.Speed, served)
	} else {
		served = cmp.Or(served, rec.EffectiveServiceTier, rec.ServiceTier)
	}
	return strings.ToLower(strings.TrimSpace(served))
}

// countTokens sorts one request's tokens into parts that do not overlap, whatever
// the provider includes in its input count, and prices them.
func countTokens(provider, tier, model string, rec usage.Record) store.UsageCounts {
	d := usage.EnsureTokenBreakdownForProvider(rec.Detail, provider, rec.ExecutorType)
	b := d.TokenBreakdown
	split := store.TokenSplit{Input: b.Input.UncachedTokens, CacheRead: b.Input.CacheReadTokens, CacheWrite: b.Input.CacheWriteTokens, Output: b.Output.TotalTokens}
	reasoning := b.Output.ReasoningTokens
	if b.UnclassifiedTokens > 0 && split.Total() == 0 {
		// The reported total did not match the parts. Keep the parts.
		split = store.TokenSplit{Input: d.InputTokens, CacheRead: max(d.CacheReadTokens, 0), CacheWrite: max(d.CacheCreationTokens, 0), Output: max(d.OutputTokens, 0)}
		if provider == engine.ProviderCodex {
			split.CacheRead = max(cmp.Or(d.CacheReadTokens, d.CachedTokens), 0)
			split.Input -= split.CacheRead + split.CacheWrite
		}
		split.Input = max(split.Input, 0)
		reasoning = min(max(d.ReasoningTokens, 0), split.Output)
	}
	counts := store.UsageCounts{TokenCounts: store.TokenCounts{
		Requests: 1, Input: split.Input, Output: split.Output, CacheRead: split.CacheRead, CacheCreation: split.CacheWrite,
		Reasoning: reasoning, Total: split.Total(), DurationMS: max(rec.Latency.Milliseconds(), 0),
	}}
	// Writes of an unreported lifetime count as the shorter, cheaper one.
	for _, long := range []*int64{d.CacheCreation1hTokens, d.CacheCreation12hTokens} {
		if long != nil {
			n := min(max(*long, 0), split.CacheWrite)
			split.CacheWrite -= n
			split.CacheWriteLong += n
		}
	}
	if price, ok := priceOf(model); ok {
		counts.CostMicros = price.costMicros(provider, tier, split, split.Total()-split.Output)
	} else {
		counts.Unpriced = split
	}
	return counts
}

func (s *Service) bufferUsage(key store.AccountMinute, delta store.UsageCounts) {
	if s.usagePending == nil {
		s.usagePending = make(map[store.AccountMinute]store.UsageCounts)
	}
	counts, ok := s.usagePending[key]
	if !ok && len(s.usagePending) >= maxPendingUsage {
		return
	}
	counts.Add(delta)
	s.usagePending[key] = counts
}

func (s *Service) flushUsage() {
	s.mu.Lock()
	rows := s.usagePending
	s.usagePending = nil
	s.mu.Unlock()
	if err := s.store.AddAccountUsage(rows); err != nil {
		log.Warnf("quota: could not record account usage: %v", err)
		s.mu.Lock()
		defer s.mu.Unlock()
		for key, counts := range rows {
			s.bufferUsage(key, counts)
		}
	}
}

const (
	// minPercent is the measured quota a per-percent figure needs behind it.
	minPercent = 1
	// soloShare of an interval's weight makes its drop one workload's own.
	soloShare = 0.95
	// maxMatchGap is two hourly bins: further apart, too much went unseen.
	maxMatchGap = 2 * time.Hour
)

// usageCounts is the counter block every level of the report shares.
type usageCounts struct {
	store.TokenCounts
	CostUSD        float64 `json:"cost_usd"`
	UnpricedTokens int64   `json:"unpriced_tokens"`
}

func usd(micros int64) float64 { return float64(micros) / 1e6 }

func reportCounts(c store.UsageCounts) usageCounts {
	return usageCounts{c.TokenCounts, usd(c.CostMicros), c.Unpriced.Total()}
}

type workloadUsage struct {
	store.Workload
	usageCounts
}

type pointModel struct {
	Model   string  `json:"model"`
	Tokens  int64   `json:"tokens"`
	CostUSD float64 `json:"cost_usd"`
}

type usagePoint struct {
	At      time.Time    `json:"at"`
	Tokens  int64        `json:"tokens"`
	CostUSD float64      `json:"cost_usd"`
	Used    *float64     `json:"used_percent"`
	Models  []pointModel `json:"models"`
}

type windowModel struct {
	Model    string  `json:"model"`
	Percent  float64 `json:"percent"`
	CostUSD  float64 `json:"cost_usd"`
	Tokens   int64   `json:"tokens"`
	Requests int64   `json:"requests"`
}

type currentWindow struct {
	Since        time.Time     `json:"since"`
	Used         float64       `json:"used_percent"`
	Models       []windowModel `json:"models"`
	Unattributed float64       `json:"unattributed_percent"`
}

type windowReport struct {
	Remaining     *float64       `json:"remaining_percent"`
	Reserved      int            `json:"reserved_percent"` // the user's own limit: TPR leaves this much
	ResetAt       *time.Time     `json:"reset_at"`
	WindowMinutes int            `json:"window_minutes"`
	Stale         bool           `json:"stale"`
	BurnPerHour   float64        `json:"burn_per_hour"`
	Projected     *float64       `json:"projected_percent"`
	EmptyAt       *time.Time     `json:"empty_at"`
	Current       *currentWindow `json:"current"`

	Used             *float64 `json:"used_percent"`
	Samples          int      `json:"samples"`
	MatchedTokens    int64    `json:"matched_tokens"`
	MatchedPercent   float64  `json:"matched_percent"`
	MatchedCostUSD   float64  `json:"matched_cost_usd"`
	TokensPerPercent *float64 `json:"tokens_per_percent"`
	CostPerPercent   *float64 `json:"cost_per_percent_usd"`
	RemainingCost    *float64 `json:"remaining_cost_usd"`
}

type accountReport struct {
	Provider  string   `json:"provider"`
	ID        string   `json:"id"`
	Number    int      `json:"number"`
	Usable    bool     `json:"usable"` // the router can send work to it
	Label     string   `json:"label"`
	Email     string   `json:"email"`
	Plan      string   `json:"plan"`
	PlanName  string   `json:"plan_name"`
	PlanPrice *float64 `json:"plan_price_usd"`
	usageCounts
	Weekly    *windowReport   `json:"weekly"`
	Session   *windowReport   `json:"session"`
	Workloads []workloadUsage `json:"workloads"`
	Series    []usagePoint    `json:"series"`
}

type benchmarkKey struct {
	Window   string `json:"window"`
	Provider string `json:"provider"`
	Plan     string `json:"plan"`
	store.Workload
}

type benchmark struct {
	benchmarkKey
	PlanName          string   `json:"plan_name"`
	PlanPrice         *float64 `json:"plan_price_usd"`
	Accounts          int      `json:"accounts"`
	Requests          int64    `json:"requests"`
	Tokens            int64    `json:"total_tokens"`
	DurationMS        int64    `json:"duration_ms"`
	CostUSD           float64  `json:"cost_usd"`
	UnpricedTokens    int64    `json:"unpriced_tokens"`
	Percent           float64  `json:"percent"`
	SoloPercent       float64  `json:"solo_percent"`
	RequestsPerWindow *float64 `json:"requests_per_window"`
	TokensPerWindow   *float64 `json:"tokens_per_window"`
	HoursPerWindow    *float64 `json:"hours_per_window"`
	CostPerWindow     *float64 `json:"cost_per_window_usd"`
}

type usageReport struct {
	From       time.Time       `json:"from"`
	To         time.Time       `json:"to"`
	Now        time.Time       `json:"now"`
	PricesAsOf string          `json:"prices_as_of"`
	Accounts   []accountReport `json:"accounts"`
	Benchmarks []benchmark     `json:"benchmarks"`
}

// quotaStep is the quota used between two readings of one window. It has rows only
// when they can be compared with that drop.
type quotaStep struct {
	at   time.Time // of the later reading
	plan string    // as last reported by then, "" when never
	drop float64
	rows []store.AccountUsage
}

// quotaSteps pairs each two consecutive readings with the tokens bracketed by them.
// Rows and samples are ordered by time.
func quotaSteps(rows []store.AccountUsage, samples []store.Sample, window string) (steps []quotaStep, readings int) {
	// Full readings reflect the start of the response. Compacted readings
	// instead represent the last observation of the hour named by their key.
	var prev SeriesPoint
	var plan string
	for _, sample := range samples {
		plan = cmp.Or(sample.Plan, plan)
		w := pickWindow(sample, window)
		if w == nil {
			continue
		}
		readings++
		next := SeriesPoint{At: sample.At, Remaining: w.Remaining, ResetAt: w.ResetAt}
		if sample.Hourly {
			next.At = next.At.Add(time.Hour - time.Nanosecond)
		}
		if prev.At.IsZero() || !next.At.After(prev.At) {
			prev = next
			continue
		}
		step := quotaStep{at: sample.At, plan: plan, drop: dropBetween(prev, next)}
		start, end := prev.At.Add(time.Nanosecond).Truncate(time.Minute), next.At.Add(time.Nanosecond).Truncate(time.Minute)
		rows = rows[firstRowFrom(rows, start):]
		n := firstRowFrom(rows, end)
		// An observed drop can include traffic outside TPR. Exclude intervals
		// with no tokens, a reset, a refill, or a gap longer than two hourly bins.
		reset := !prev.ResetAt.IsZero() && !next.At.Before(prev.ResetAt)
		if next.At.Sub(prev.At) <= maxMatchGap && next.Remaining <= prev.Remaining && !reset && sumRows(rows[:n]).Total > 0 {
			step.rows = rows[:n]
		}
		rows = rows[n:]
		steps = append(steps, step)
		prev = next
	}
	return steps, readings
}

func firstRowFrom(rows []store.AccountUsage, from time.Time) int {
	return sort.Search(len(rows), func(i int) bool { return !rows[i].At.Before(from) })
}

func sumRows(rows []store.AccountUsage) (sum store.UsageCounts) {
	for _, row := range rows {
		sum.Add(row.UsageCounts)
	}
	return sum
}

type workloadShare struct {
	store.UsageCounts
	percent, solo float64
}

// shares splits a step's drop over the workloads active in it by API cost, the best
// known stand-in for what a provider counts. A workload without a price would get
// nothing that way, so then the whole step is split by tokens.
func (s quotaStep) shares() map[store.Workload]workloadShare {
	total := sumRows(s.rows)
	byTokens := total.CostMicros == 0 || total.Unpriced.Total() > 0
	out := map[store.Workload]workloadShare{}
	for _, row := range s.rows {
		share := out[row.Workload]
		share.Add(row.UsageCounts)
		out[row.Workload] = share
	}
	for workload, share := range out {
		if share.Total == 0 {
			delete(out, workload) // failures only
			continue
		}
		weight := float64(share.CostMicros) / float64(total.CostMicros)
		if byTokens {
			weight = float64(share.Total) / float64(total.Total)
		}
		share.percent = weight * s.drop
		if weight >= soloShare {
			share.solo = share.percent
		}
		out[workload] = share
	}
	return out
}

// perPercent is null until enough quota was measured to divide by.
func perPercent(amount, percent float64) *float64 {
	if percent < minPercent {
		return nil
	}
	rate := amount / percent
	return &rate
}

// accountInput is what the report knows about one account.
type accountInput struct {
	provider, id string
	number       int // 0: the account was removed
	view         engine.AccountView
	limit        engine.AccountLimit
	rows         []store.AccountUsage // from the period and the running windows
	samples      []store.Sample
}

// usable is false for an account that was removed, is turned off or is failing.
func (a accountInput) usable() bool {
	return a.number > 0 && !a.view.Disabled && a.view.State != "off" && a.view.State != "unavailable"
}

func (a accountInput) window(window string) (w *engine.WindowView, length time.Duration, burn time.Duration) {
	w, length, burn = a.view.Long, 7*24*time.Hour, 24*time.Hour
	if window == WindowSession {
		w, length, burn = a.view.Short, 5*time.Hour, 3*time.Hour
	}
	if w != nil && w.WindowMinutes > 0 {
		length = time.Duration(w.WindowMinutes) * time.Minute
	}
	return w, length, burn
}

// since is when the window running now began, or zero when that is not known.
func (a accountInput) since(window string) time.Time {
	w, length, _ := a.window(window)
	if w == nil || w.ResetAt.IsZero() {
		return time.Time{}
	}
	return w.ResetAt.Add(-length)
}

func (a accountInput) rowsBetween(from, to time.Time) []store.AccountUsage {
	rows := a.rows[firstRowFrom(a.rows, from):]
	return rows[:sort.Search(len(rows), func(i int) bool { return rows[i].At.After(to) })]
}

// active: the account has usage in the period or in a window running now. The rows
// can reach back further, to the start of another account's window.
func (a accountInput) active(from, to, now time.Time) bool {
	active := len(a.rowsBetween(from, to)) > 0
	for _, window := range []string{WindowWeekly, WindowSession} {
		since := a.since(window)
		active = active || !since.IsZero() && len(a.rowsBetween(since.Truncate(time.Minute), now)) > 0
	}
	return active
}

// currentUsage splits the window running now over the models used in it.
func (a accountInput) currentUsage(window string, remaining float64, now time.Time) *currentWindow {
	since := a.since(window)
	if since.IsZero() {
		return nil
	}
	cur := &currentWindow{Since: since, Used: 100 - remaining, Models: []windowModel{}}
	rows := a.rowsBetween(since.Truncate(time.Minute), now)
	models := map[string]*windowModel{}
	for _, row := range rows {
		m := models[row.Model]
		if m == nil {
			m = &windowModel{Model: row.Model}
			models[row.Model] = m
		}
		m.CostUSD += usd(row.CostMicros)
		m.Tokens += row.Total
		m.Requests += row.Requests
	}
	steps, _ := quotaSteps(rows, sliceSamples(a.samples, since, now), window)
	for _, step := range steps {
		for workload, share := range step.shares() {
			models[workload.Model].Percent += share.percent
		}
	}
	cur.Unattributed = cur.Used
	for _, m := range models {
		cur.Models = append(cur.Models, *m)
		cur.Unattributed -= m.Percent
	}
	cur.Unattributed = max(cur.Unattributed, 0)
	sort.Slice(cur.Models, func(i, j int) bool {
		x, y := cur.Models[i], cur.Models[j]
		return cmp.Or(cmp.Compare(y.Percent, x.Percent), cmp.Compare(y.Tokens, x.Tokens), cmp.Compare(x.Model, y.Model)) < 0
	})
	return cur
}

// windowUsage reports one window, or nil when the account has none. It also returns
// the period's steps, which the benchmarks and the series are made of.
func (a accountInput) windowUsage(window string, from, to, now time.Time) (*windowReport, []quotaStep) {
	w, length, burn := a.window(window)
	steps, readings := quotaSteps(a.rowsBetween(from, to), sliceSamples(a.samples, from, to), window)
	if w == nil && readings == 0 {
		return nil, nil
	}
	r := &windowReport{Samples: readings, WindowMinutes: int(length.Minutes()), Stale: true}
	var used float64
	var matched store.UsageCounts
	for _, step := range steps {
		used += step.drop
		if len(step.rows) > 0 {
			matched.Add(sumRows(step.rows))
			r.MatchedPercent += step.drop
		}
	}
	if readings >= 2 {
		r.Used = &used
	}
	r.MatchedTokens, r.MatchedCostUSD = matched.Total, usd(matched.CostMicros)
	r.TokensPerPercent = perPercent(float64(matched.Total), r.MatchedPercent)
	if matched.Unpriced.Total() == 0 { // otherwise the cost is only a part of it
		r.CostPerPercent = perPercent(r.MatchedCostUSD, r.MatchedPercent)
	}
	if w == nil {
		return r, steps // removed: there is history, but nothing is running
	}

	remaining := w.RemainingPercent
	r.Remaining, r.Stale = &remaining, a.view.Stale || w.Estimated
	r.Reserved = a.limit.Long
	if window == WindowSession {
		r.Reserved = a.limit.Short
	}
	r.Current = a.currentUsage(window, remaining, now)
	if r.CostPerPercent != nil && !r.Stale {
		left := *r.CostPerPercent * remaining
		r.RemainingCost = &left
	}
	r.BurnPerHour = BurnPerHour(now, burn, []AccountInput{{Series: seriesFor(sliceSamples(a.samples, time.Time{}, now), window)}})
	if w.ResetAt.IsZero() {
		return r, steps
	}
	resetAt := w.ResetAt
	r.ResetAt = &resetAt
	if r.BurnPerHour > 0 {
		projected := max(remaining-r.BurnPerHour*resetAt.Sub(now).Hours(), 0)
		r.Projected = &projected
		// Compared in hours: a tiny burn would overflow a duration.
		if hours := remaining / r.BurnPerHour; hours < resetAt.Sub(now).Hours() {
			emptyAt := now.Add(time.Duration(hours * float64(time.Hour)))
			r.EmptyAt = &emptyAt
		}
	}
	return r, steps
}

// timeBucket groups the series. The offset is the reader's distance from UTC, so that a
// day starts at their midnight.
type timeBucket struct{ size, offset time.Duration }

func (b timeBucket) start(at time.Time) time.Time {
	return at.UTC().Add(b.offset).Truncate(b.size).Add(-b.offset)
}

// report builds one account's part and adds its steps to the shared benchmarks.
func (a accountInput) report(from, to, now time.Time, bucket timeBucket, bench benchmarks) accountReport {
	plan := a.view.Plan
	for i := len(a.samples) - 1; i >= 0 && plan == ""; i-- {
		plan = a.samples[i].Plan // a removed account's last known plan
	}
	plan = planKey(plan)
	_, name := planSize(a.provider, plan)
	r := accountReport{
		Provider: a.provider, ID: a.id, Number: a.number, Usable: a.usable(), Label: a.view.Label, Email: a.view.Email,
		Plan: plan, PlanName: name, PlanPrice: planPrice(a.provider, plan),
		Workloads: []workloadUsage{}, Series: []usagePoint{},
	}
	var weekly, session []quotaStep
	r.Weekly, weekly = a.windowUsage(WindowWeekly, from, to, now)
	r.Session, session = a.windowUsage(WindowSession, from, to, now)
	bench.add(a, WindowWeekly, plan, weekly)
	bench.add(a, WindowSession, plan, session)

	var total store.UsageCounts
	workloads := map[store.Workload]store.UsageCounts{}
	points := map[time.Time]*usagePoint{}
	models := map[time.Time]map[string]pointModel{}
	point := func(at time.Time) *usagePoint {
		at = bucket.start(at)
		if points[at] == nil {
			points[at] = &usagePoint{At: at, Models: []pointModel{}}
			models[at] = map[string]pointModel{}
		}
		return points[at]
	}
	for _, row := range a.rowsBetween(from, to) {
		total.Add(row.UsageCounts)
		counts := workloads[row.Workload]
		counts.Add(row.UsageCounts)
		workloads[row.Workload] = counts
		p := point(row.At)
		p.Tokens += row.Total
		p.CostUSD += usd(row.CostMicros)
		m := models[p.At][row.Model]
		m.Model = row.Model
		m.Tokens += row.Total
		m.CostUSD += usd(row.CostMicros)
		models[p.At][row.Model] = m
	}
	r.usageCounts = reportCounts(total)
	for w, c := range workloads {
		r.Workloads = append(r.Workloads, workloadUsage{w, reportCounts(c)})
	}
	sort.Slice(r.Workloads, func(i, j int) bool {
		x, y := r.Workloads[i], r.Workloads[j]
		return cmp.Or(cmp.Compare(y.Total, x.Total), compareWorkloads(x.Workload, y.Workload)) < 0
	})
	for _, step := range weekly {
		p := point(step.at)
		if p.Used == nil {
			p.Used = new(float64)
		}
		*p.Used += step.drop
	}
	for at, p := range points {
		for _, m := range models[at] {
			p.Models = append(p.Models, m)
		}
		sort.Slice(p.Models, func(i, j int) bool {
			x, y := p.Models[i], p.Models[j]
			return cmp.Or(cmp.Compare(y.Tokens, x.Tokens), cmp.Compare(x.Model, y.Model)) < 0
		})
		r.Series = append(r.Series, *p)
	}
	sort.Slice(r.Series, func(i, j int) bool { return r.Series[i].At.Before(r.Series[j].At) })
	return r
}

func compareWorkloads(x, y store.Workload) int {
	return cmp.Or(cmp.Compare(x.Model, y.Model), cmp.Compare(x.Effort, y.Effort), cmp.Compare(x.Tier, y.Tier))
}

type benchmarkSum struct {
	workloadShare
	accounts map[string]bool
}

// benchmarks adds up the matched steps of every account on the same plan.
type benchmarks map[benchmarkKey]*benchmarkSum

func (b benchmarks) add(a accountInput, window, plan string, steps []quotaStep) {
	for _, step := range steps {
		for workload, share := range step.shares() {
			// The plan of that time, in case the account has since changed plans.
			key := benchmarkKey{window, a.provider, planKey(cmp.Or(step.plan, plan)), workload}
			sum := b[key]
			if sum == nil {
				sum = &benchmarkSum{accounts: map[string]bool{}}
				b[key] = sum
			}
			sum.Add(share.UsageCounts)
			sum.percent += share.percent
			sum.solo += share.solo
			sum.accounts[a.id] = true
		}
	}
}

func (b benchmarks) rows() []benchmark {
	out := make([]benchmark, 0, len(b))
	for key, sum := range b {
		_, name := planSize(key.Provider, key.Plan)
		perWindow := func(amount float64) *float64 { return perPercent(amount*100, sum.percent) }
		served := sum.Requests - sum.Failures // a failed request is not something a plan gets you
		row := benchmark{
			benchmarkKey: key, PlanName: name, PlanPrice: planPrice(key.Provider, key.Plan), Accounts: len(sum.accounts),
			Requests: served, Tokens: sum.Total, DurationMS: sum.DurationMS,
			CostUSD: usd(sum.CostMicros), UnpricedTokens: sum.Unpriced.Total(),
			Percent: sum.percent, SoloPercent: sum.solo,
			RequestsPerWindow: perWindow(float64(served)),
			TokensPerWindow:   perWindow(float64(sum.Total)),
			HoursPerWindow:    perWindow(float64(sum.DurationMS) / float64(time.Hour/time.Millisecond)),
		}
		if row.UnpricedTokens == 0 {
			row.CostPerWindow = perWindow(row.CostUSD)
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		return cmp.Or(
			cmp.Compare(y.Window, x.Window), // weekly first
			cmp.Compare(x.Provider, y.Provider), cmp.Compare(x.Plan, y.Plan),
			cmp.Compare(y.Percent, x.Percent), compareWorkloads(x.Workload, y.Workload),
		) < 0
	})
	return out
}

// accountUsage reports the usage from..to. Without quota it leaves out the limits and
// what is learned from them, so that a long history stays cheap to read.
func (s *Service) accountUsage(from, to time.Time, bucket timeBucket, withQuota bool) (usageReport, error) {
	s.Flush()
	now := s.now()
	report := usageReport{From: from, To: to, Now: now, PricesAsOf: pricesAsOf, Accounts: []accountReport{}}

	accounts := map[accountKey]*accountInput{}
	readFrom, readTo := from, to
	if now.After(to) {
		readTo = now
	}
	for _, provider := range router.Providers {
		pool := s.router.Pool(provider)
		if pool == nil {
			continue
		}
		settings, _ := pool.Engine.Settings()
		for i, view := range pool.Engine.View(1).Accounts {
			if !withQuota {
				view.Long, view.Short = nil, nil
			}
			a := &accountInput{provider: provider, id: view.ID, number: i + 1, view: view, limit: settings.AccountLimits[view.ID]}
			accounts[accountKey{provider, view.ID}] = a
			for _, window := range []string{WindowWeekly, WindowSession} {
				if since := a.since(window); !since.IsZero() && since.Before(readFrom) {
					readFrom = since.Truncate(time.Hour) // older rows can be hourly
				}
			}
		}
	}
	rows, err := s.store.AccountUsage(readFrom, readTo)
	if err != nil {
		return report, err
	}
	for _, row := range rows {
		if price, ok := priceOf(row.Model); ok && row.Unpriced.Total() > 0 {
			// Recorded before its price was known.
			row.CostMicros += price.costMicros(row.Provider, row.Tier, row.Unpriced, 0)
			row.Unpriced = store.TokenSplit{}
		}
		key := accountKey{row.Provider, row.Account}
		a := accounts[key]
		if a == nil {
			a = &accountInput{provider: row.Provider, id: row.Account}
			accounts[key] = a
		}
		a.rows = append(a.rows, row)
	}

	// The pace needs a day of readings and one before it.
	samplesFrom := now.Add(-24*time.Hour - burnLookback)
	if readFrom.Before(samplesFrom) {
		samplesFrom = readFrom
	}
	bench := benchmarks{}
	for _, provider := range router.Providers {
		var ids []string
		for key := range accounts {
			if key.provider == provider {
				ids = append(ids, key.id)
			}
		}
		sort.Strings(ids)
		var samples map[string][]store.Sample
		if withQuota {
			var errRead error
			if samples, _, errRead = s.poolSamples(provider, ids, samplesFrom, readTo); errRead != nil {
				return report, errRead
			}
		}
		for _, id := range ids {
			a := accounts[accountKey{provider, id}]
			if !a.active(from, to, now) {
				continue
			}
			a.samples = samples[id]
			report.Accounts = append(report.Accounts, a.report(from, to, now, bucket, bench))
		}
	}
	report.Benchmarks = bench.rows()
	return report, nil
}

func handleAccountUsage(c *gin.Context) {
	s := running(c)
	if s == nil {
		return
	}
	now := s.now()
	var from, to time.Time
	if c.Query("from") == "first" {
		// Everything since tracking began, however long that is.
		s.Flush()
		first, err := s.store.FirstAccountUsage()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read account usage"})
			return
		}
		if from, to = first, now; first.IsZero() {
			from = now.Add(-defaultSpan)
		}
	} else {
		var ok bool
		if from, to, ok = parseRange(c, now, now); !ok {
			return
		}
	}
	bucket := timeBucket{size: time.Hour}
	switch c.Query("bucket") {
	case "", "hour":
	case "day":
		bucket.size = 24 * time.Hour
	default:
		badRequest(c, "bucket must be hour or day")
		return
	}
	if raw := c.Query("offset"); raw != "" {
		minutes, errOffset := strconv.Atoi(raw)
		if errOffset != nil || minutes < -14*60 || minutes > 14*60 {
			badRequest(c, "offset must be minutes from UTC, up to 14 hours")
			return
		}
		bucket.offset = time.Duration(minutes) * time.Minute
	}
	if from.Before(now.Add(-store.FullDetailFor).Truncate(time.Hour)) {
		from = from.Truncate(time.Hour)
	} else {
		from = from.Truncate(time.Minute)
	}
	report, err := s.accountUsage(from, to, bucket, c.Query("quota") != "0")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read account usage"})
		return
	}
	c.JSON(http.StatusOK, report)
}
