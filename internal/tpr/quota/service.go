package quota

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/store"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	log "github.com/sirupsen/logrus"
)

// Window names of the API.
const (
	WindowWeekly  = "weekly"
	WindowSession = "session"
)

const (
	// minSampleGap bounds how often one account is recorded, however busy it is.
	minSampleGap = time.Minute
	// heartbeatGap records an unchanged account now and then, so a flat line on
	// the chart is a measured one rather than a gap.
	heartbeatGap = 10 * time.Minute
	// changeEpsilon is a change in remaining percent worth a new sample.
	changeEpsilon = 0.5
	flushEvery    = 5 * time.Second
	// refreshEvery rate limits POST /quota/refresh.
	refreshEvery = time.Minute
	// burnLookback reaches past the burn window for the baseline sample.
	burnLookback = 24 * time.Hour
	// maxCacheSpan bounds how wide a history window the in-memory sample cache holds.
	maxCacheSpan = 31 * 24 * time.Hour
)

type sampleCacheEntry struct {
	gen     uint64 // the store's SamplesGeneration
	rewrite uint64 // and SamplesRewritten
	from    time.Time
	samples map[string][]store.Sample
	firstAt map[string]time.Time
}

// Service records samples from the router's observations and answers queries.
// It does no polling of its own: the router's pools already poll idle accounts,
// and every reading reaches this collector, so an account is never polled twice.
type Service struct {
	store  *store.Store
	router *router.Router
	now    func() time.Time

	mu           sync.Mutex
	last         map[accountKey]store.Sample
	pending      []store.SampleRecord
	usagePending map[store.AccountMinute]store.UsageCounts
	flushMu      sync.Mutex
	stopped      atomic.Bool

	cacheMu     sync.Mutex
	sampleCache map[string]sampleCacheEntry

	lastRefresh atomic.Int64
	cancel      context.CancelFunc
	done        chan struct{}
}

type accountKey struct{ provider, id string }

var current atomic.Pointer[Service]

// Current returns the running service, or nil before it starts.
func Current() *Service { return current.Load() }

// New builds a service. The clock is injected for tests.
func New(st *store.Store, r *router.Router, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{
		store:       st,
		router:      r,
		now:         now,
		last:        map[accountKey]store.Sample{},
		sampleCache: map[string]sampleCacheEntry{},
	}
}

// Start begins collecting from the router and makes the service current.
func Start(st *store.Store, r *router.Router) *Service {
	s := New(st, r, time.Now)
	s.restoreLast()
	r.AddObserver(s.Observe)
	usage.RegisterNamedPlugin("tpr-account-usage", s)
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done = cancel, make(chan struct{})
	go s.loop(ctx)
	current.Store(s)
	return s
}

// Stop writes what is pending and stops the background loop.
func (s *Service) Stop() {
	s.stopped.Store(true)
	current.CompareAndSwap(s, nil)
	if s.cancel != nil {
		s.cancel()
		<-s.done
	}
	s.Flush()
}

func (s *Service) loop(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(flushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Flush()
		}
	}
}

// restoreLast seeds the de-duplication state so a restart does not write a burst
// of samples for accounts that did not change.
func (s *Service) restoreLast() {
	if s.router == nil {
		return
	}
	now := s.now()
	for _, provider := range router.Providers {
		pool := s.router.Pool(provider)
		if pool == nil {
			continue
		}
		for _, id := range pool.Engine.AccountIDs() {
			samples, err := s.store.Samples(provider, id, now.Add(-heartbeatGap), now)
			if err == nil && len(samples) > 0 {
				s.last[accountKey{provider, id}] = samples[len(samples)-1]
			}
		}
	}
}

// Observe takes one account's latest quota. It runs on the usage and polling
// goroutines, so it only buffers: Flush does the writing.
func (s *Service) Observe(provider, id string, q engine.Quota) {
	at := q.ObservedAt
	if at.IsZero() {
		at = s.now()
	}
	key := accountKey{provider, id}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, seen := s.last[key]
	if seen && at.Sub(prev.At) < minSampleGap {
		return // most readings: worthRecording would say the same
	}
	sample := store.Sample{At: at, Source: q.Source, Plan: q.Plan, Short: windowSample(q.Short, at), Long: windowSample(q.Long, at)}
	if sample.Short == nil && sample.Long == nil {
		return
	}
	if seen && !worthRecording(prev, sample) {
		return
	}
	s.last[key] = sample
	s.pending = append(s.pending, store.SampleRecord{Provider: provider, Account: id, Sample: sample})
}

func windowSample(w *engine.Window, at time.Time) *store.WindowSample {
	if w == nil {
		return nil
	}
	remaining, _ := w.Remaining(at)
	return &store.WindowSample{Remaining: remaining, ResetAt: w.ResetAt}
}

// worthRecording keeps busy accounts at one sample a minute and quiet ones at a
// heartbeat. A reading older than the last one recorded adds nothing.
func worthRecording(prev, next store.Sample) bool {
	gap := next.At.Sub(prev.At)
	if gap < minSampleGap {
		return false
	}
	if gap >= heartbeatGap {
		return true
	}
	return windowChanged(prev.Short, next.Short) || windowChanged(prev.Long, next.Long)
}

func windowChanged(a, b *store.WindowSample) bool {
	if (a == nil) != (b == nil) {
		return true
	}
	if a == nil {
		return false
	}
	return math.Abs(a.Remaining-b.Remaining) >= changeEpsilon || a.ResetAt.Sub(b.ResetAt).Abs() > time.Minute
}

// Flush writes buffered samples. A failed write keeps them for the next try.
func (s *Service) Flush() {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.flushUsage()
	s.mu.Lock()
	pending := s.pending
	s.pending = nil
	s.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	if err := s.store.AppendSamples(pending); err != nil {
		log.Warnf("quota: could not record %d samples: %v", len(pending), err)
		s.mu.Lock()
		if len(s.pending) < 10000 {
			s.pending = append(pending, s.pending...)
		}
		s.mu.Unlock()
	}
}

// Query is what GET /quota/pools asks for.
type Query struct {
	From, To time.Time
	Burn     time.Duration
	Window   string
	Future   string
	// Accounts limits the numbers to these account IDs. Empty means every account.
	// Plan weights still come from the whole pool, so a filter does not rescale them.
	Accounts map[string]bool
}

// AccountView is one account in a pool's response.
type AccountView struct {
	ID               string     `json:"id"`
	Label            string     `json:"label"`
	Email            string     `json:"email"`
	Plan             string     `json:"plan"`
	Weight           float64    `json:"weight"`
	RemainingPercent *float64   `json:"remaining_percent"`
	ResetAt          *time.Time `json:"reset_at"`
	Status           string     `json:"status"`
	// FiveHour is the account's 5-hour window whichever window the request
	// chose, so a page can show both windows from one response.
	FiveHourRemainingPercent *float64   `json:"five_hour_remaining_percent"`
	FiveHourResetAt          *time.Time `json:"five_hour_reset_at"`
}

// PoolView is one pool's response.
type PoolView struct {
	Provider   string        `json:"provider"`
	Accounts   []AccountView `json:"accounts"`
	WeightNote string        `json:"weight_note"`
	// FiveHour totals are weighted and counted like remaining_percent and
	// capacity_percent, over the accounts whose 5-hour window is known.
	FiveHourRemainingPercent float64 `json:"five_hour_remaining_percent"`
	FiveHourCapacityPercent  float64 `json:"five_hour_capacity_percent"`
	Result
}

// Pools computes every pool's numbers at the service's clock.
func (s *Service) Pools(q Query) ([]PoolView, time.Time, error) {
	s.Flush()
	now := s.now()
	out := make([]PoolView, 0, len(router.Providers))
	for _, provider := range router.Providers {
		pool := s.router.Pool(provider)
		if pool == nil {
			continue
		}
		view, err := s.poolView(provider, pool, now, q)
		if err != nil {
			return nil, now, err
		}
		if len(q.Accounts) > 0 && len(view.Accounts) == 0 {
			continue
		}
		out = append(out, view)
	}
	return out, now, nil
}

func (s *Service) poolView(provider string, pool *router.Pool, now time.Time, q Query) (PoolView, error) {
	state := pool.Engine.View(1)
	accounts := append([]engine.AccountView(nil), state.Accounts...)
	// The order the router would drain them in, from the router's own ranking.
	// Accounts it would not choose right now sort after those it would.
	drain := map[string]int{}
	for i, id := range pool.Engine.DrainOrder() {
		drain[id] = i + 1
	}
	sort.SliceStable(accounts, func(i, j int) bool {
		a, b := accounts[i], accounts[j]
		ra, rb := drain[a.ID], drain[b.ID]
		if (ra != 0) != (rb != 0) {
			return ra != 0
		}
		if ra != rb {
			return ra < rb
		}
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.Label < b.Label
	})

	plans := make([]string, 0, len(accounts))
	for _, a := range accounts {
		plans = append(plans, a.Plan)
	}
	weights, note := planWeights(provider, plans)

	seriesFrom := q.From
	if lookback := now.Add(-q.Burn - burnLookback); lookback.Before(seriesFrom) {
		seriesFrom = lookback
	}
	accountIDs := make([]string, 0, len(accounts))
	for _, a := range accounts {
		if len(q.Accounts) > 0 && !q.Accounts[a.ID] {
			continue
		}
		accountIDs = append(accountIDs, a.ID)
	}
	samplesByID, firstByID, err := s.poolSamples(provider, accountIDs, seriesFrom, now)
	if err != nil {
		return PoolView{}, fmt.Errorf("read history: %w", err)
	}
	views := make([]AccountView, 0, len(accountIDs))
	inputs := make([]AccountInput, 0, len(accountIDs))
	fiveHour := make([]AccountInput, 0, len(accountIDs))
	var firstSample *time.Time
	for _, a := range accounts {
		if len(q.Accounts) > 0 && !q.Accounts[a.ID] {
			continue
		}
		w := a.Long
		period := 7 * 24 * time.Hour
		if q.Window == WindowSession {
			w, period = a.Short, 5*time.Hour
		}
		view := AccountView{ID: a.ID, Label: a.Label, Email: a.Email, Plan: a.Plan, Weight: round2(weights[a.Plan]), Status: a.State}
		input := AccountInput{
			ID:      a.ID,
			Weight:  weights[a.Plan],
			Period:  period,
			Counted: a.Role != engine.RoleOff && !a.Disabled,
			// Claude's weekly window keeps a fixed weekly schedule; a Codex window
			// and a 5-hour window start with the first request after a reset.
			Anchored: provider == engine.ProviderClaude && q.Window != WindowSession,
		}
		if w != nil {
			if w.WindowMinutes > 0 {
				input.Period = time.Duration(w.WindowMinutes) * time.Minute
			}
			remaining := w.RemainingPercent
			view.RemainingPercent = &remaining
			input.Known, input.Remaining, input.ResetAt = true, remaining, w.ResetAt
			if !w.ResetAt.IsZero() {
				at := w.ResetAt
				view.ResetAt = &at
			}
		}
		if a.Short != nil {
			remaining := a.Short.RemainingPercent
			view.FiveHourRemainingPercent = &remaining
			if !a.Short.ResetAt.IsZero() {
				at := a.Short.ResetAt
				view.FiveHourResetAt = &at
			}
			fiveHour = append(fiveHour, AccountInput{Weight: input.Weight, Counted: input.Counted, Known: true, Remaining: remaining})
		}
		input.Series = seriesFor(samplesByID[a.ID], q.Window)
		if first, ok := firstByID[a.ID]; ok && (firstSample == nil || first.Before(*firstSample)) {
			firstValue := first
			firstSample = &firstValue
		}
		views = append(views, view)
		inputs = append(inputs, input)
	}
	result := Forecast(Params{Now: now, From: q.From, To: q.To, Burn: q.Burn, Future: q.Future}, inputs)
	result.Coverage.FirstSampleAt = firstSample
	sort.SliceStable(views, func(i, j int) bool { return views[i].Label < views[j].Label })
	fiveHourRemaining, fiveHourCapacity := PoolTotals(fiveHour)
	return PoolView{
		Provider: provider, Accounts: views, WeightNote: note,
		FiveHourRemainingPercent: fiveHourRemaining, FiveHourCapacityPercent: fiveHourCapacity,
		Result: result,
	}, nil
}

func (s *Service) poolSamples(provider string, ids []string, from, to time.Time) (map[string][]store.Sample, map[string]time.Time, error) {
	if len(ids) == 0 {
		return map[string][]store.Sample{}, map[string]time.Time{}, nil
	}
	if to.Sub(from) > maxCacheSpan {
		return s.store.PoolSamples(provider, ids, from, to)
	}
	gen, rewrite := s.store.SamplesGeneration(), s.store.SamplesRewritten()
	s.cacheMu.Lock()
	entry, ok := s.sampleCache[provider]
	if ok && entry.gen == gen && !from.Before(entry.from) && hasAllAccounts(entry.samples, ids) {
		sliced := make(map[string][]store.Sample, len(ids))
		for _, id := range ids {
			sliced[id] = sliceSamples(entry.samples[id], from, to)
		}
		firstAt := entry.firstAt
		s.cacheMu.Unlock()
		return sliced, firstAt, nil
	}
	s.cacheMu.Unlock()

	var all map[string][]store.Sample
	var firstAt map[string]time.Time
	var err error
	if ok && entry.rewrite == rewrite && !from.Before(entry.from) && hasAllAccounts(entry.samples, ids) {
		all, firstAt, err = s.appendedSamples(provider, ids, entry, from)
	} else {
		all, firstAt, err = s.store.PoolSamples(provider, ids, from, time.Time{})
	}
	if err != nil {
		return nil, nil, err
	}
	if s.store.SamplesGeneration() == gen {
		s.cacheMu.Lock()
		if s.sampleCache == nil {
			s.sampleCache = map[string]sampleCacheEntry{}
		}
		s.sampleCache[provider] = sampleCacheEntry{gen: gen, rewrite: rewrite, from: from, samples: all, firstAt: firstAt}
		s.cacheMu.Unlock()
	}
	sliced := make(map[string][]store.Sample, len(ids))
	for _, id := range ids {
		sliced[id] = sliceSamples(all[id], from, to)
	}
	return sliced, firstAt, nil
}

// appendedSamples brings an outdated cache entry up to date for samples since from,
// reading only what was recorded after it. Under load a pool gets a sample every
// minute, and decoding a whole day again for each would be most of the work here.
func (s *Service) appendedSamples(provider string, ids []string, entry sampleCacheEntry, from time.Time) (map[string][]store.Sample, map[string]time.Time, error) {
	// Samples that arrive out of order count as rewritten, so the rest are newer.
	since := func(id string) time.Time {
		if cached := entry.samples[id]; len(cached) > 0 {
			return cached[len(cached)-1].At.Add(time.Millisecond) // the resolution of a recorded time
		}
		return entry.from
	}
	start := since(ids[0])
	for _, id := range ids[1:] {
		if at := since(id); at.Before(start) {
			start = at
		}
	}
	recent, firstAt, err := s.store.PoolSamples(provider, ids, start, time.Time{})
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		cached, added := entry.samples[id], recent[id]
		cached = cached[firstSampleFrom(cached, from):]
		added = added[firstSampleFrom(added, since(id)):]
		// A new slice: readers may still hold the old one.
		recent[id] = append(append(make([]store.Sample, 0, len(cached)+len(added)), cached...), added...)
	}
	return recent, firstAt, nil
}

// firstSampleFrom is the index of the first sample at or after a time.
func firstSampleFrom(samples []store.Sample, from time.Time) int {
	return sort.Search(len(samples), func(i int) bool { return !samples[i].At.Before(from) })
}

func hasAllAccounts(samples map[string][]store.Sample, ids []string) bool {
	for _, id := range ids {
		if _, ok := samples[id]; !ok {
			return false
		}
	}
	return true
}

func sliceSamples(all []store.Sample, from, to time.Time) []store.Sample {
	if len(all) == 0 {
		return nil
	}
	lo := firstSampleFrom(all, from)
	if lo >= len(all) {
		return nil
	}
	hi := sort.Search(len(all)-lo, func(i int) bool { return all[lo+i].At.After(to) }) + lo
	return all[lo:hi]
}

func seriesFor(samples []store.Sample, window string) []SeriesPoint {
	out := make([]SeriesPoint, 0, len(samples))
	for _, sample := range samples {
		w := pickWindow(sample, window)
		if w == nil {
			continue
		}
		out = append(out, SeriesPoint{At: sample.At, Remaining: w.Remaining, ResetAt: w.ResetAt})
	}
	return out
}

func pickWindow(sample store.Sample, window string) *store.WindowSample {
	if window == WindowSession {
		return sample.Short
	}
	return sample.Long
}

// HistoryPoint is one sample of one account's window.
type HistoryPoint struct {
	At      time.Time  `json:"at"`
	Percent float64    `json:"percent"`
	ResetAt *time.Time `json:"reset_at"`
	Source  string     `json:"source"`
}

// AccountHistory is the response of GET /quota/accounts/:id/history.
type AccountHistory struct {
	ID       string         `json:"id"`
	Provider string         `json:"provider"`
	Window   string         `json:"window"`
	Samples  []HistoryPoint `json:"samples"`
}

// ErrUnknownAccount means no pool knows the account and it has no history.
var ErrUnknownAccount = fmt.Errorf("unknown account")

// History returns one account's recorded samples in a window, in remaining percent.
func (s *Service) History(id, window string, from, to time.Time) (AccountHistory, error) {
	s.Flush()
	provider := s.providerOf(id)
	if provider == "" {
		return AccountHistory{}, ErrUnknownAccount
	}
	samples, err := s.store.Samples(provider, id, from, to)
	if err != nil {
		return AccountHistory{}, fmt.Errorf("read history: %w", err)
	}
	out := AccountHistory{ID: id, Provider: provider, Window: window, Samples: make([]HistoryPoint, 0, len(samples))}
	for _, sample := range samples {
		w := pickWindow(sample, window)
		if w == nil {
			continue
		}
		point := HistoryPoint{At: sample.At, Percent: round2(w.Remaining), Source: sample.Source}
		if !w.ResetAt.IsZero() {
			at := w.ResetAt
			point.ResetAt = &at
		}
		out.Samples = append(out.Samples, point)
	}
	return out, nil
}

func (s *Service) providerOf(id string) string {
	for _, provider := range router.Providers {
		pool := s.router.Pool(provider)
		if pool == nil {
			continue
		}
		for _, known := range pool.Engine.AccountIDs() {
			if known == id {
				return provider
			}
		}
	}
	for _, provider := range router.Providers {
		if _, ok, err := s.store.FirstSampleAt(provider, id); err == nil && ok {
			return provider
		}
	}
	return ""
}

// ErrRefreshTooSoon is returned when POST /quota/refresh arrives inside the limit.
type ErrRefreshTooSoon struct{ RetryAfter time.Duration }

func (e ErrRefreshTooSoon) Error() string {
	return fmt.Sprintf("quota was refreshed moments ago; try again in %d seconds", int(math.Ceil(e.RetryAfter.Seconds())))
}

// Refresh polls every account now, at most once a minute, whoever asks.
func (s *Service) Refresh() error {
	now := s.now()
	last := s.lastRefresh.Load()
	if last != 0 {
		if wait := time.Unix(last, 0).Add(refreshEvery).Sub(now); wait > 0 {
			return ErrRefreshTooSoon{RetryAfter: wait}
		}
	}
	if !s.lastRefresh.CompareAndSwap(last, now.Unix()) {
		return ErrRefreshTooSoon{RetryAfter: refreshEvery}
	}
	s.router.RequestPollAll()
	return nil
}

func normalizeWindow(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", WindowWeekly:
		return WindowWeekly, true
	case WindowSession:
		return WindowSession, true
	}
	return "", false
}
