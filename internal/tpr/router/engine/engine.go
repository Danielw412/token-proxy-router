// Package engine implements quota-aware, cache-preserving account routing for
// one provider pool (Codex or Claude). It does no I/O, starts no goroutines and
// takes time only from an injected clock, so every routing rule can be unit
// tested. The router package owns one Engine per pool and does the I/O.
package engine

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ModeAuto   = "auto"
	ModeManual = "manual"

	// ProviderCodex and ProviderClaude name the pools that have an engine.
	ProviderCodex  = "codex"
	ProviderClaude = "claude"

	// detourGrace is how long a session's account may be missing from the
	// host's candidate list (cooldown, retry exclusion) before the session is
	// rebound. Shorter gaps are treated as transient: the request detours but
	// the session keeps its binding (and its prompt cache).
	detourGrace = 3 * time.Minute
	// Ranking tolerances: weekly resets closer together than weeklyTie, or
	// remaining quota within remainingTie points, count as equal so the next
	// criterion decides. Switching back for an earlier 5-hour reset needs at
	// least fiveHourLead and at least fiveHourMinRunway left in that window.
	weeklyTie = 24 * time.Hour
	// busyWindow: a session that sent a request this recently counts as
	// working now; otherwise it is idle (its cache may still be warm).
	busyWindow        = 5 * time.Minute
	remainingTie      = 5.0
	fiveHourLead      = 30 * time.Minute
	fiveHourMinRunway = 10 * time.Minute
	// familyTTL bounds memory for idle sessions.
	familyTTL   = 24 * time.Hour
	maxFamilies = 4000
	// defaultBlock is used when a quota failure carries no reset time.
	defaultBlock = 15 * time.Minute
	// maxLinks bounds remembered child->parent session links.
	maxLinks = 20000
	// historyCoalesce merges repeated identical events (e.g. several sessions
	// migrating for the same reason) into one entry with a count.
	historyCoalesce = 2 * time.Minute
	// fallbackNoteEvery rate-limits "pinned account unavailable" notes.
	fallbackNoteEvery = 5 * time.Minute
	// provisionalWindow bounds how long an initial choice may be re-ranked.
	provisionalWindow = 15 * time.Minute
)

// Candidate is one credential offered by the host for a request.
type Candidate struct {
	ID       string
	Provider string
	Priority int
	Status   string
}

// PickRequest is the routing context for one scheduler pick.
type PickRequest struct {
	Candidates []Candidate
	Headers    map[string][]string
	Metadata   map[string]any
	Model      string
}

// PickResult is the engine's decision. Handled=false defers to upstream
// selection (including its own session affinity).
type PickResult struct {
	Handled      bool
	AuthID       string
	Reject       bool
	RejectCode   string
	RejectReason string
	Reason       string
}

// HostAccount is a credential as reported by host.auth.list.
type HostAccount struct {
	ID          string
	AuthIndex   string
	Provider    string
	Label       string
	Email       string
	Plan        string
	Disabled    bool
	Unavailable bool
	Status      string
	NextRetry   time.Time
}

// UsageObservation is the subset of a the proxy usage record the engine needs.
type UsageObservation struct {
	AuthID   string
	Provider string
	Model    string
	At       time.Time
	Headers  map[string][]string
	Failed   bool
	Status   int
	Body     string
	// LimitRejected marks a response the provider explicitly rejected on a
	// shared usage window, as judged by the caller from the raw headers.
	LimitRejected bool
}

// Account is the engine's view of one credential.
type Account struct {
	ID              string    `json:"id"`
	Label           string    `json:"label,omitempty"`
	Email           string    `json:"email,omitempty"`
	Plan            string    `json:"plan,omitempty"`
	Quota           *Quota    `json:"quota,omitempty"`
	BlockedUntil    time.Time `json:"blocked_until,omitzero"`
	BlockReason     string    `json:"block_reason,omitempty"`
	Down            bool      `json:"down,omitempty"` // last logged health transition
	LastPolled      time.Time `json:"last_polled,omitzero"`
	PollError       string    `json:"poll_error,omitempty"`
	authIndex       string
	hostDisabled    bool
	hostUnavailable bool
	hostNextRetry   time.Time
	hostStatus      string
	inRoster        bool
	unavailSince    time.Time
	// EverInRoster: the account came from the proxy's auth-file roster
	// (persisted, so a deletion is noticed right after a restart).
	EverInRoster bool `json:"roster,omitempty"`
	lastSeen     time.Time
	forcePoll    bool
	// ModelBlocks holds per-model usage limits (e.g. a model with its own
	// quota) that must not take the whole account out of rotation.
	ModelBlocks map[string]time.Time `json:"model_blocks,omitzero"`
	// WindowUntil: the 5-hour window is known to be running until then
	// (set by real traffic or by a window start).
	WindowUntil time.Time `json:"window_until,omitzero"`
	// LastUsed is when the account last served a successful request.
	LastUsed time.Time `json:"last_used,omitzero"`
	// autoRetryAt holds off the next automatic window start after one was
	// tried; autoFails counts failures in a row (both in memory only).
	autoRetryAt time.Time
	autoFails   int
	// staggerSent: a staggered start was handed out for this account at
	// staggerSent and its result is not in yet (in memory only).
	staggerSent time.Time
	// role, order and limit are what the settings say about this account. Only
	// Engine.applySettings sets them.
	role  string
	order int
	limit AccountLimit
	// offeredTo is the number of the last pick that may use this account.
	offeredTo int64
}

// Binding pins a session family (a main agent plus its subagents/forks) to an account.
type Binding struct {
	Account     string    `json:"account"`
	BoundAt     time.Time `json:"bound_at"`
	LastSeen    time.Time `json:"last_seen"`
	Requests    int64     `json:"requests"`
	DetourSince time.Time `json:"detour_since,omitzero"`
	// Last is the account the session's most recent request went to. It
	// differs from Account while a request detours or a websocket stays
	// pinned elsewhere.
	Last string `json:"last,omitempty"`
}

// Link records a child session's parent so subagents resolve to their family root.
type Link struct {
	Parent string    `json:"parent"`
	Seen   time.Time `json:"seen"`
}

// HistoryEntry is one routing event shown in the UI.
type HistoryEntry struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	From   string    `json:"from,omitempty"`
	To     string    `json:"to,omitempty"`
	Reason string    `json:"reason"`
	Count  int       `json:"count,omitempty"`
}

// State is everything persisted across restarts and upgrades.
type State struct {
	Version      int       `json:"version"`
	Mode         string    `json:"mode"`
	Pinned       string    `json:"pinned,omitempty"`
	Active       string    `json:"active,omitempty"`
	ActiveManual bool      `json:"active_manual,omitempty"`
	ActiveReason string    `json:"active_reason,omitempty"`
	ActiveSince  time.Time `json:"active_since,omitzero"`
	// ProvisionalUntil marks an initial choice made before every account's
	// quota was known; until then it may be re-ranked once clearly better
	// data arrives. The deadline never extends.
	ProvisionalUntil time.Time           `json:"provisional_until,omitzero"`
	LastSwitch       time.Time           `json:"last_switch,omitzero"`
	History          []HistoryEntry      `json:"history"`
	Families         map[string]*Binding `json:"families"`
	Links            map[string]Link     `json:"links"`
	Accounts         map[string]*Account `json:"accounts"`
	Starts           []StartPlan         `json:"starts,omitempty"`
	StartLog         []StartResult       `json:"start_log,omitempty"`
	// Pause, when set, holds new requests at the router (see pause.go).
	Pause *Pause `json:"pause,omitempty"`
	// SlowDownSeconds makes every request wait this long before it is sent.
	SlowDownSeconds int `json:"slow_down_seconds,omitempty"`
}

// Engine is safe for concurrent use.
type Engine struct {
	mu             sync.Mutex
	provider       string
	now            func() time.Time
	settings       Settings
	warnings       []string
	st             State
	accounts       []*Account // the accounts of st.Accounts, sorted by ID
	ranking        []rankItem // rank's result, reused by the next call
	dirty          bool
	lastNote       time.Time
	picks          int64
	lastPoll       time.Time
	listening      bool // true once a host roster has been received
	listeningSince time.Time
	pending        []HistoryEntry
	stats          map[string]int64

	// enabled and holding repeat settings.Enabled and whether a pause or slow down
	// is on, so that a request can check them without the lock.
	enabled atomic.Bool
	holding atomic.Bool

	saveMu sync.Mutex // one Save at a time, so an older state never replaces a newer one
}

// New creates a Codex pool engine with the given settings.
func New(settings Settings, warnings []string, clock func() time.Time) *Engine {
	return NewForProvider(ProviderCodex, settings, warnings, clock)
}

// NewForProvider creates an engine for one provider pool.
func NewForProvider(provider string, settings Settings, warnings []string, clock func() time.Time) *Engine {
	if clock == nil {
		clock = time.Now
	}
	e := &Engine{provider: provider, now: clock, settings: settings, warnings: warnings}
	e.st = emptyState()
	e.enabled.Store(settings.Enabled)
	return e
}

func emptyState() State {
	return State{
		Version:  1,
		Mode:     ModeAuto,
		Families: map[string]*Binding{},
		Links:    map[string]Link{},
		Accounts: map[string]*Account{},
	}
}

// Configure applies new settings (from the settings API).
func (e *Engine) Configure(settings Settings, warnings []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	old := e.settings
	e.settings = settings
	e.warnings = warnings
	e.enabled.Store(settings.Enabled)
	for _, a := range e.accounts {
		e.applySettings(a)
	}
	e.trimHistory()
	if old.AutoStartWindows != settings.AutoStartWindows {
		if settings.AutoStartWindows {
			e.addHistory("window", "", "", "Auto-start on: each account's next 5-hour window starts a minute after the last one resets")
		} else {
			e.addHistory("window", "", "", "Auto-start off: 5-hour windows start with the next request or a start you schedule")
		}
		old.AutoStartWindows = settings.AutoStartWindows
	}
	if old.StaggerWindows != settings.StaggerWindows {
		if settings.StaggerWindows {
			e.addHistory("window", "", "", "Stagger on: auto-start spaces 5-hour window starts evenly, 5 hours divided by the number of accounts")
		} else {
			e.addHistory("window", "", "", "Stagger off: auto-start starts each window a minute after the last one resets")
		}
		old.StaggerWindows = settings.StaggerWindows
	}
	if !settingsEqual(old, settings) {
		e.addHistory("settings", "", "", "Routing preferences updated")
	}
	e.dirty = true
}

// Enabled reports whether the pool's router is on.
func (e *Engine) Enabled() bool { return e.enabled.Load() }

// Settings returns the effective settings and any normalization warnings.
func (e *Engine) Settings() (Settings, []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings, append([]string(nil), e.warnings...)
}

// Restore loads persisted state on startup.
func (e *Engine) Restore(st State) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if st.Families == nil {
		st.Families = map[string]*Binding{}
	}
	if st.Links == nil {
		st.Links = map[string]Link{}
	}
	if st.Accounts == nil {
		st.Accounts = map[string]*Account{}
	}
	if st.Mode != ModeManual {
		st.Mode = ModeAuto
	}
	for id, a := range st.Accounts {
		if a == nil {
			delete(st.Accounts, id)
			continue
		}
		a.ID = id
	}
	if st.Pause != nil && st.Pause.Since.IsZero() {
		st.Pause = nil
	}
	if st.Pause != nil && (st.Pause.AutoResumeMinutes < 0 || st.Pause.AutoResumeMinutes > MaxAutoResumeMinutes) {
		st.Pause.AutoResumeMinutes = 0
	}
	if st.SlowDownSeconds < 0 || st.SlowDownSeconds > MaxSlowDownSeconds {
		st.SlowDownSeconds = 0
	}
	st.Version = 1
	e.st = st
	e.accounts = make([]*Account, 0, len(st.Accounts))
	for _, a := range st.Accounts {
		e.applySettings(a)
		e.accounts = append(e.accounts, a)
	}
	slices.SortFunc(e.accounts, compareIDs)
	e.updateHolding()
	e.trimHistory()
}

func compareIDs(a, b *Account) int { return strings.Compare(a.ID, b.ID) }

// applySettings copies what the settings say about an account into it, so that
// routing need not search their lists. It runs whenever the settings change and
// for every account that is added.
func (e *Engine) applySettings(a *Account) {
	a.role = e.settings.Role(a.ID)
	a.order = e.settings.OrderIndex(a.ID)
	a.limit = e.settings.AccountLimits[a.ID]
}

// snapshot is a copy of the state that can be used outside the lock. Its sessions
// and links are lists, because filling a map with thousands of entries would hold
// up every request; State.Families and State.Links are left out.
type snapshot struct {
	State
	families []savedFamily
	links    []savedLink
}

type savedFamily struct {
	id string
	Binding
}

type savedLink struct {
	id string
	Link
}

// snapshot copies the state and reports whether it changed since the last snapshot.
// Unless always is set, an unchanged state is not copied.
func (e *Engine) snapshot(always bool) (s snapshot, dirty bool) {
	e.mu.Lock()
	families, links, skip := len(e.st.Families), len(e.st.Links), !e.dirty && !always
	e.mu.Unlock()
	if skip {
		return s, false
	}
	// The memory for thousands of entries is set aside before the lock is taken again.
	s.families = make([]savedFamily, 0, families+families/8)
	s.links = make([]savedLink, 0, links+links/8)

	e.mu.Lock()
	defer e.mu.Unlock()
	dirty, e.dirty = e.dirty, false
	s.State = e.st
	s.Families, s.Links = nil, nil
	s.History = append([]HistoryEntry(nil), e.st.History...)
	s.Starts = append([]StartPlan(nil), e.st.Starts...)
	s.StartLog = append([]StartResult(nil), e.st.StartLog...)
	if e.st.Pause != nil {
		p := *e.st.Pause
		s.Pause = &p
	}
	s.Accounts = make(map[string]*Account, len(e.st.Accounts))
	for id, account := range e.st.Accounts {
		a := *account
		if a.Quota != nil {
			q := *a.Quota
			a.Quota = &q
		}
		a.ModelBlocks = maps.Clone(a.ModelBlocks)
		s.Accounts[id] = &a
	}
	for id, b := range e.st.Families {
		s.families = append(s.families, savedFamily{id, *b})
	}
	// Everything above is from one moment. Each link stands alone, so one that is
	// added or renewed while requests get their turn is right either way.
	for id, l := range e.st.Links {
		e.letRequestsIn(len(s.links))
		s.links = append(s.links, savedLink{id, l})
	}
	return s, dirty
}

// letRequestsIn gives up the lock for a moment every thousandth step of a loop, so
// that a long one does not hold up requests. The state may change meanwhile.
func (e *Engine) letRequestsIn(step int) {
	if step%1000 == 999 {
		e.mu.Unlock()
		e.mu.Lock()
	}
}

// Export returns a copy of the state and whether it changed since the last export
// or save.
func (e *Engine) Export() (State, bool) {
	s, dirty := e.snapshot(true)
	s.Families = make(map[string]*Binding, len(s.families))
	for i := range s.families {
		s.Families[s.families[i].id] = &s.families[i].Binding
	}
	s.Links = make(map[string]Link, len(s.links))
	for i := range s.links {
		s.Links[s.links[i].id] = s.links[i].Link
	}
	return s.State, dirty
}

// MarkDirty forces the next Export to report a change.
func (e *Engine) MarkDirty() {
	e.mu.Lock()
	e.dirty = true
	e.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Scheduler pick
// ---------------------------------------------------------------------------

// Pick chooses the credential for one request.
func (e *Engine) Pick(req PickRequest) PickResult {
	ids := make([]string, 0, 16)
	others := 0
	for i := range req.Candidates {
		c := &req.Candidates[i]
		if c.ID != "" && strings.EqualFold(strings.TrimSpace(c.Provider), e.provider) {
			ids = append(ids, c.ID)
		} else {
			others++
		}
	}
	if len(ids) == 0 {
		return PickResult{Reason: "no " + e.provider + " candidates"}
	}
	// Everything that depends only on the request happens before the lock.
	ref, hasSession := ExtractSession(req.Headers, req.Metadata)
	pinned := metaString(req.Metadata, "pinned_auth_id")
	model := normalizeModel(req.Model)

	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	e.picks++
	offered := make([]*Account, 0, 16)
	for _, id := range ids {
		a := e.account(id)
		a.lastSeen = now
		a.offeredTo = e.picks
		offered = append(offered, a)
	}
	family := ""
	if hasSession {
		family = e.familyRoot(ref, now)
	}
	res := e.route(offered, others, family, pinned, model, now)
	if res.Handled && !res.Reject && res.AuthID != "" {
		if b := e.binding(family); b != nil {
			b.Last = res.AuthID
		}
	}
	if e.stats == nil {
		e.stats = map[string]int64{}
	}
	e.stats[statKey(res)]++
	return res
}

const (
	reasonWebSocket  = "websocket pinned"
	reasonPin        = "manual pin"
	reasonNewSession = "new session → current account"
	reasonAffinity   = "session affinity"
	reasonRejoined   = "cold session joined current account"
	reasonDetour     = "temporary detour (binding kept)"
)

func statKey(r PickResult) string {
	switch {
	case r.Reject:
		return "rejected"
	case !r.Handled:
		return "deferred"
	}
	switch r.Reason {
	case reasonAffinity:
		return "affinity"
	case reasonNewSession:
		return "new_session"
	case reasonWebSocket:
		return "websocket_pinned"
	case reasonPin:
		return "manual"
	case reasonRejoined:
		return "rejoined"
	case reasonDetour:
		return "detour"
	}
	for _, k := range []struct{ substr, key string }{
		{"websocket pinned", "websocket_pinned"}, {"session affinity", "affinity"}, {"new session", "new_session"},
		{"migrated", "migrated"}, {"detour", "detour"}, {"manual pin", "manual"}, {"cold session", "rejoined"},
		{"below threshold but", "low_no_alternative"},
	} {
		if strings.Contains(r.Reason, k.substr) {
			return k.key
		}
	}
	return "other"
}

// mayUse reports whether the pick being decided may use an account: the host
// offered it, and it is not at a usage limit the user set.
func (e *Engine) mayUse(a *Account) bool { return a != nil && a.offeredTo == e.picks }

// route decides one request. offered are the pool's accounts the host offers for
// it, and others counts candidates of other providers.
func (e *Engine) route(offered []*Account, others int, family, pinned, model string, now time.Time) PickResult {
	// A Responses websocket that already committed to an account is pinned by
	// the proxy; switching it would force a replay, so it always continues.
	if pinned != "" {
		if e.mayUse(e.st.Accounts[pinned]) {
			e.touchFamily(family, now)
			return PickResult{Handled: true, AuthID: pinned, Reason: reasonWebSocket}
		}
		return PickResult{Reason: "pinned auth unavailable"}
	}

	// A reserve is an explicit exclusion, including for manual pins and lenient picks.
	limited := false
	for _, a := range offered {
		if e.atLimit(a, now) {
			a.offeredTo = 0
			limited = true
		}
	}
	if e.st.Mode == ModeManual && e.st.Pinned != "" {
		pin := e.st.Pinned
		if e.mayUse(e.st.Accounts[pin]) {
			e.bindFamily(family, pin, now, "migrate", "pinned account")
			return PickResult{Handled: true, AuthID: pin, Reason: reasonPin}
		}
		if e.settings.ManualFallback == FallbackStrict {
			if others > 0 {
				return PickResult{Reason: "pinned account unavailable; deferring mixed route to upstream selection"}
			}
			return PickResult{
				Handled: true, Reject: true, RejectCode: "quota_router_pinned_unavailable",
				RejectReason: fmt.Sprintf("token-proxy-router: pinned account %s is unavailable (manual mode, strict fallback)", e.label(pin)),
			}
		}
		if now.Sub(e.lastNote) > fallbackNoteEvery {
			e.lastNote = now
			e.addHistory("fallback", pin, "", fmt.Sprintf("Pinned account %s is unavailable; routing automatically until it returns", e.label(pin)))
		}
	} else {
		e.evaluateActive(now)
	}

	target, reason := e.decide(family, model, now)
	if target != "" {
		return PickResult{Handled: true, AuthID: target, Reason: reason}
	}
	// Nothing passes the router's own checks (e.g. every offered account is
	// marked exhausted). The host still offers them, so never reject on the
	// router's say-so: try the least-bad account the user has not switched Off.
	if t := e.lenientPick(family, now); t != "" {
		return PickResult{Handled: true, AuthID: t, Reason: "lenient: every offered account looks exhausted"}
	}
	if others > 0 {
		return PickResult{Reason: "no routable account; deferring to upstream selection"}
	}
	if limited {
		return PickResult{Handled: true, Reject: true, RejectCode: "quota_router_no_account", RejectReason: "token-proxy-router: every available account is Off or at its configured usage limit"}
	}
	return PickResult{
		Handled: true, Reject: true, RejectCode: "quota_router_no_account",
		RejectReason: "token-proxy-router: every available " + e.poolName() + " account is set to Off for automatic routing",
	}
}

// lenientPick chooses among offered accounts that are not switched Off,
// ignoring the router's own quota blocks: the session's bound account if
// possible, otherwise the one with the most remaining quota.
func (e *Engine) lenientPick(family string, now time.Time) string {
	if b := e.binding(family); b != nil {
		if a := e.st.Accounts[b.Account]; e.mayUse(a) && a.role != RoleOff {
			return a.ID
		}
	}
	best, bestRem := "", -1.0
	for _, a := range e.accounts {
		if !e.mayUse(a) || a.role == RoleOff {
			continue
		}
		if r := a.mustRemaining(now); r > bestRem {
			best, bestRem = a.ID, r
		}
	}
	return best
}

// normalizeModel strips thinking suffixes so pick and usage model names match.
func normalizeModel(m string) string {
	m = strings.ToLower(strings.TrimSpace(m))
	if i := strings.IndexByte(m, '('); i > 0 {
		m = m[:i]
	}
	return strings.TrimSpace(m)
}

// decide picks an account for a family among those the request may use.
func (e *Engine) decide(family, model string, now time.Time) (string, string) {
	var active *Account
	if e.st.Mode != ModeManual {
		// Manual mode with the pin unavailable: behave like auto but never
		// move the global active account.
		active = e.st.Accounts[e.st.Active]
	}
	usable := func(a *Account) bool {
		return e.mayUse(a) && e.usableAuto(a, now) && !a.modelBlocked(model, now)
	}
	best := func(exclude *Account) *Account {
		for _, item := range e.rank(now, exclude, e.mayUse) {
			if !item.account.modelBlocked(model, now) {
				return item.account
			}
		}
		return nil
	}
	fallback := func() string {
		if usable(active) {
			return active.ID
		}
		if a := best(nil); a != nil {
			return a.ID
		}
		return ""
	}

	b := e.binding(family)
	if b == nil {
		t := fallback()
		if t != "" && family != "" {
			e.st.Families[family] = &Binding{Account: t, BoundAt: now, LastSeen: now, Requests: 1}
			e.dirty = true
		}
		return t, reasonNewSession
	}

	x := e.st.Accounts[b.Account]
	idle := e.idleFor(b, now)
	b.LastSeen = now
	b.Requests++
	if usable(x) {
		b.DetourSince = time.Time{}
		if !e.low(x, now) {
			// A session idle past the cache window has nothing left to preserve,
			// so it rejoins the current account instead of lingering elsewhere.
			if idle > e.cacheWarm() && active != x && usable(active) && !e.low(active, now) {
				e.rebind(family, b, active.ID, now, "rejoin", "idle long enough that its cache expired")
				return active.ID, reasonRejoined
			}
			return x.ID, reasonAffinity
		}
		if to := best(x); to != nil && !e.low(to, now) {
			if usable(active) && !e.low(active, now) {
				to = active
			}
			e.rebind(family, b, to.ID, now, "migrate", fmt.Sprintf("below %.0f%% remaining", e.settings.SwitchThresholdPercent))
			return to.ID, "migrated: below threshold"
		}
		return x.ID, "below threshold but no healthier account"
	}

	// x is unavailable for this request, blocked, or excluded by the user.
	t := fallback()
	if t == "" {
		return "", ""
	}
	// Quota exhaustion, an Off role, removal from the proxy or a long
	// outage move the session now. A model-specific limit or a short host
	// cooldown/retry exclusion only detours this request: the binding (and
	// its cache) survives for detourGrace.
	why := ""
	switch {
	case e.atLimit(x, now):
		why = "account usage limit reached"
	case e.settings.Role(b.Account) == RoleOff:
		why = "set to Off for automatic routing"
	case !e.hostEnabled(x, now):
		why = "removed or disabled in the proxy"
	case x.blocked(now):
		why = firstSet(x.BlockReason, "quota exhausted")
	case x.hostDownLong(now):
		why = "unavailable in the proxy"
	}
	if why != "" {
		e.rebind(family, b, t, now, "migrate", why)
		return t, "migrated: " + why
	}
	if b.DetourSince.IsZero() {
		b.DetourSince = now
	}
	if now.Sub(b.DetourSince) >= detourGrace {
		e.rebind(family, b, t, now, "migrate", fmt.Sprintf("unavailable for over %d minutes", int(detourGrace.Minutes())))
		return t, "migrated: unavailable"
	}
	return t, reasonDetour
}

func firstSet(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// touchFamily records activity on a session without changing its binding.
func (e *Engine) touchFamily(family string, now time.Time) {
	if b := e.binding(family); b != nil {
		b.LastSeen = now
		b.Requests++
	}
}

func (e *Engine) bindFamily(family, account string, now time.Time, kind, reason string) {
	if family == "" {
		return
	}
	b := e.binding(family)
	if b == nil {
		e.st.Families[family] = &Binding{Account: account, BoundAt: now, LastSeen: now, Requests: 1}
		e.dirty = true
		return
	}
	b.LastSeen = now
	b.Requests++
	if b.Account != account {
		e.rebind(family, b, account, now, kind, reason)
	}
}

func (e *Engine) rebind(family string, b *Binding, to string, now time.Time, kind, reason string) {
	if b == nil || b.Account == to {
		return
	}
	from := b.Account
	b.Account = to
	b.BoundAt = now
	b.DetourSince = time.Time{}
	e.dirty = true
	e.addHistory(kind, from, to, fmt.Sprintf("Session moved from %s to %s (%s)", e.label(from), e.label(to), reason))
}

func (e *Engine) binding(family string) *Binding {
	if family == "" {
		return nil
	}
	return e.st.Families[family]
}

// familyRoot records parent links and resolves a session to its family root.
func (e *Engine) familyRoot(ref SessionRef, now time.Time) string {
	if ref.ParentID != "" && ref.ParentID != ref.ID {
		if l, ok := e.st.Links[ref.ID]; !ok || l.Parent != ref.ParentID || now.Sub(l.Seen) > time.Minute {
			e.st.Links[ref.ID] = Link{Parent: ref.ParentID, Seen: now}
			e.dirty = true
		}
	}
	id := ref.ID
	seen := append(make([]string, 0, 17), id)
	for range 16 {
		l, ok := e.st.Links[id]
		if !ok || l.Parent == "" || slices.Contains(seen, l.Parent) {
			break
		}
		id = l.Parent
		seen = append(seen, id)
	}
	// A child seen before its family root was bound inherits nothing yet;
	// whichever member arrives first binds the family.
	return id
}

// ---------------------------------------------------------------------------
// Active-account policy
// ---------------------------------------------------------------------------

// evaluateActive keeps the global "current account" sticky: it only changes
// on emergencies (exhausted, unavailable, below threshold) or, after the
// minimum dwell time, when a clearly preferable account has recovered.
func (e *Engine) evaluateActive(now time.Time) {
	if e.st.Mode == ModeManual {
		return
	}
	var cur *Account
	if e.st.Active != "" {
		cur = e.st.Accounts[e.st.Active]
	}
	if cur == nil {
		if first := e.best(now, nil); first != nil {
			e.setActive(first.ID, false, now, "switch", "Started with "+first.describe(now))
			if e.anyUnknown(now) {
				e.st.ProvisionalUntil = now.Add(provisionalWindow)
			}
		}
		return
	}
	if !e.st.ProvisionalUntil.IsZero() {
		if !e.st.ActiveManual {
			if first := e.best(now, nil); first != nil && first != cur && e.clearlyBetter(first, cur, now) {
				until := e.st.ProvisionalUntil
				e.setActive(first.ID, false, now, "switch", "Started with "+first.describe(now)+" once more quota data arrived")
				e.st.ProvisionalUntil = until
				cur = first
			}
		}
		if now.After(e.st.ProvisionalUntil) || !e.anyUnknown(now) {
			e.st.ProvisionalUntil = time.Time{}
			e.dirty = true
		}
	}

	emergency := ""
	switch {
	case cur.role == RoleOff:
		emergency = "disabled for automatic routing"
	case e.atLimit(cur, now):
		emergency = "account usage limit reached"
	case cur.blocked(now):
		emergency = firstSet(cur.BlockReason, "quota exhausted")
	case !e.hostEnabled(cur, now):
		emergency = "removed or disabled in the proxy"
	case cur.hostDownLong(now):
		emergency = "unavailable in the proxy for several minutes"
	case e.low(cur, now):
		r, _ := cur.remaining(now)
		emergency = fmt.Sprintf("%.0f%% remaining, below the %.0f%% threshold", r, e.settings.SwitchThresholdPercent)
	}
	if emergency != "" {
		next := e.best(now, cur)
		if next == nil {
			return
		}
		// Only trade a low-but-usable account for one that is actually better.
		if e.usableAuto(cur, now) && e.low(next, now) {
			if r1, _ := next.remaining(now); r1 <= cur.mustRemaining(now) {
				return
			}
		}
		e.setActive(next.ID, false, now, "switch", fmt.Sprintf("Switched from %s to %s: %s", cur.label(), next.describe(now), emergency))
		return
	}

	if !e.settings.SwitchBack || e.st.ActiveManual {
		return
	}
	if now.Sub(e.st.LastSwitch) < time.Duration(e.settings.MinDwellMinutes)*time.Minute {
		return
	}
	first := e.best(now, nil)
	if first == nil || first == cur || !e.strong(first, now) {
		return
	}
	if ok, why := e.preferredOver(first, cur, now); ok {
		e.setActive(first.ID, false, now, "switch", why)
	}
}

func (e *Engine) setActive(id string, manual bool, now time.Time, kind, reason string) {
	from := e.st.Active
	if from == id && e.st.ActiveManual == manual {
		return
	}
	e.st.Active = id
	e.st.ActiveManual = manual
	e.st.ActiveReason = reason
	e.st.ActiveSince = now
	e.st.LastSwitch = now
	e.dirty = true
	if from != id {
		e.addHistory(kind, from, id, reason)
	}
}

// preferredOver reports whether switching the current account to best is
// worth it under the user's ranking. The first criterion on which the two
// differ decides; the switch happens only if best wins it by a clear margin.
// More quota left is not use-it-or-lose-it, so it only moves the account when
// ranked first; lower down it just breaks ties. Only new and cache-cold
// sessions follow the active account, so warm sessions keep their cache.
func (e *Engine) preferredOver(best, cur *Account, now time.Time) (bool, string) {
	rb, rc := best.roleRank(), cur.roleRank()
	if rb < rc {
		return true, fmt.Sprintf("Switched back to %s: it recovered, and %s is a reserve account", best.describe(now), cur.label())
	}
	if rb > rc {
		return false, ""
	}
	b, c := e.rankItem(best, now), e.rankItem(cur, now)
	for i, crit := range e.settings.RankBy {
		if rankTied(crit, &b, &c) {
			continue
		}
		if rankCompare(crit, &b, &c) > 0 {
			return false, ""
		}
		switch crit {
		case RankAccountOrder:
			return true, fmt.Sprintf("Switched back to %s: it recovered and is above %s in your order", best.describe(now), cur.label())
		case RankWeeklyReset:
			if c.weekly.IsZero() {
				return false, ""
			}
			return true, fmt.Sprintf("Switched to %s: its weekly quota resets sooner (%s), so it is used before it expires", best.describe(now), b.weekly.Local().Format("Mon 3:04 PM"))
		case RankFiveHourReset:
			if b.window.Sub(now) < fiveHourMinRunway {
				return false, ""
			}
			if !c.window.IsZero() && c.window.Sub(b.window) < fiveHourLead {
				return false, ""
			}
			return true, fmt.Sprintf("Switched to %s: its 5-hour window resets sooner (%s), so its headroom is used before it expires", best.describe(now), b.window.Local().Format("3:04 PM"))
		case RankMostRemaining:
			if i > 0 || b.rem-c.rem < e.settings.SwitchBackMarginPercent {
				return false, ""
			}
			return true, fmt.Sprintf("Switched to %s: much more quota left than %s (%.0f%%)", best.describe(now), cur.label(), c.rem)
		}
		return false, ""
	}
	return false, ""
}

// ---------------------------------------------------------------------------
// Account health and ranking
// ---------------------------------------------------------------------------

func (e *Engine) account(id string) *Account {
	a := e.st.Accounts[id]
	if a == nil {
		a = &Account{ID: id, Label: labelFromID(id)}
		e.applySettings(a)
		e.st.Accounts[id] = a
		at, _ := slices.BinarySearchFunc(e.accounts, a, compareIDs)
		e.accounts = slices.Insert(e.accounts, at, a)
		e.dirty = true
	}
	return a
}

func (e *Engine) label(id string) string {
	if id == "" {
		return "—"
	}
	if a := e.st.Accounts[id]; a != nil {
		return a.label()
	}
	return labelFromID(id)
}

func (a *Account) label() string {
	if a.Label != "" {
		return a.Label
	}
	return labelFromID(a.ID)
}

// known lists the accounts that still exist, sorted by ID.
func (e *Engine) known(now time.Time) []*Account {
	out := make([]*Account, 0, len(e.accounts))
	for _, a := range e.accounts {
		if e.present(a, now) {
			out = append(out, a)
		}
	}
	return out
}

// The checks below accept nil, for an account the engine does not know.

// present: the account still exists in the proxy. Auth-file accounts must
// be in the latest roster; credentials that never appear in the roster (API
// keys) count as present while recently offered as candidates.
func (e *Engine) present(a *Account, now time.Time) bool {
	if a == nil {
		return false
	}
	if !e.listening {
		return true
	}
	if a.EverInRoster {
		return a.inRoster
	}
	seen := a.lastSeen
	if e.listeningSince.After(seen) {
		seen = e.listeningSince // grace after a restart or upgrade
	}
	return now.Sub(seen) <= time.Hour
}

// hostEnabled: present and not disabled in the proxy.
func (e *Engine) hostEnabled(a *Account, now time.Time) bool {
	return e.present(a, now) && !a.hostDisabled
}

// hostDownLong: the proxy has kept the account unavailable (cooldown) for
// longer than the detour grace and has not offered it recently.
func (a *Account) hostDownLong(now time.Time) bool {
	if a == nil || !a.hostUnavailable || a.unavailSince.IsZero() {
		return false
	}
	if !a.hostNextRetry.IsZero() && !a.hostNextRetry.After(now) {
		return false
	}
	return now.Sub(a.unavailSince) >= detourGrace && now.Sub(a.lastSeen) >= time.Minute
}

// modelBlocked: the account hit a usage limit specific to this model.
func (a *Account) modelBlocked(model string, now time.Time) bool {
	return a != nil && model != "" && len(a.ModelBlocks) > 0 && a.ModelBlocks[model].After(now)
}

func (a *Account) blocked(now time.Time) bool { return a != nil && a.BlockedUntil.After(now) }

func (e *Engine) hostOK(a *Account, now time.Time) bool {
	return e.hostEnabled(a, now) && !a.hostDownLong(now)
}

func (a *Account) remaining(now time.Time) (float64, bool) {
	if a == nil {
		return 0, false
	}
	return a.Quota.MinRemaining(now)
}

// mustRemaining treats unknown quota as full for comparisons.
func (a *Account) mustRemaining(now time.Time) float64 {
	if r, ok := a.remaining(now); ok {
		return r
	}
	return 100
}

func (e *Engine) low(a *Account, now time.Time) bool {
	r, ok := a.remaining(now)
	return ok && r < e.settings.SwitchThresholdPercent
}

// strong: comfortably above the threshold (threshold + switch-back margin).
func (e *Engine) strong(a *Account, now time.Time) bool {
	r, ok := a.remaining(now)
	return ok && r >= e.settings.SwitchThresholdPercent+e.settings.SwitchBackMarginPercent
}

// anyUnknown reports whether a routable account has no quota data yet.
func (e *Engine) anyUnknown(now time.Time) bool {
	for _, a := range e.accounts {
		if !a.Quota.Known() && e.usableAuto(a, now) {
			return true
		}
	}
	return false
}

// AtLimit checks the latest readings after a window starter refreshes quota.
func (e *Engine) AtLimit(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.atLimit(e.st.Accounts[id], e.now())
}

func (e *Engine) atLimit(a *Account, now time.Time) bool {
	if a == nil || a.Quota == nil {
		return false
	}
	reached := func(w *Window, floor int) bool {
		if w == nil || floor == 0 {
			return false
		}
		remaining, _ := w.Remaining(now)
		return remaining <= float64(floor)
	}
	return reached(a.Quota.Short, a.limit.Short) || reached(a.Quota.Long, a.limit.Long)
}

// usableAuto: automatic routing may choose the account. It is always present.
func (e *Engine) usableAuto(a *Account, now time.Time) bool {
	return a != nil && a.role != RoleOff && !e.atLimit(a, now) && !a.blocked(now) && e.hostOK(a, now)
}

func (a *Account) roleRank() int {
	if a.role == RoleReserve {
		return 1
	}
	return 0
}

func (a *Account) longReset(now time.Time) time.Time {
	if a.Quota == nil || a.Quota.Long == nil || !a.Quota.Long.ResetAt.After(now) {
		return time.Time{}
	}
	return a.Quota.Long.ResetAt
}

// windowReset is when the account's running 5-hour window resets, or zero if
// no window is running (an idle window loses nothing while it waits).
func (a *Account) windowReset(now time.Time) time.Time {
	if st, at := a.windowState(now); st == WindowRunning {
		return at
	}
	return time.Time{}
}

// rankItem is what the ranking criteria compare.
type rankItem struct {
	account *Account
	tier    int
	rem     float64
	weekly  time.Time // weekly reset; zero if unknown
	window  time.Time // running 5-hour window's reset; zero if none is running
}

func (e *Engine) rankItem(a *Account, now time.Time) rankItem {
	return rankItem{account: a, tier: e.tier(a, now), rem: a.mustRemaining(now), weekly: a.longReset(now), window: a.windowReset(now)}
}

// soonerFirst orders known times before unknown (zero) ones, earlier first.
func soonerFirst(a, b time.Time) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		return 1
	case b.IsZero():
		return -1
	}
	return a.Compare(b)
}

// rankCompare orders two accounts on one criterion: negative if a is better.
func rankCompare(crit string, a, b *rankItem) int {
	switch crit {
	case RankAccountOrder:
		return a.account.order - b.account.order
	case RankWeeklyReset:
		return soonerFirst(a.weekly, b.weekly)
	case RankFiveHourReset:
		return soonerFirst(a.window, b.window)
	case RankMostRemaining:
		switch {
		case a.rem > b.rem:
			return -1
		case a.rem < b.rem:
			return 1
		}
	}
	return 0
}

// rankTied reports whether two accounts count as equal on a criterion, so the
// next criterion decides: weekly resets within a day, quota within a few
// points, or neither 5-hour window running.
func rankTied(crit string, a, b *rankItem) bool {
	switch crit {
	case RankWeeklyReset:
		if a.weekly.IsZero() || b.weekly.IsZero() {
			return a.weekly.IsZero() && b.weekly.IsZero()
		}
		return a.weekly.Sub(b.weekly).Abs() < weeklyTie
	case RankMostRemaining:
		return math.Abs(a.rem-b.rem) < remainingTie
	}
	return rankCompare(crit, a, b) == 0
}

// best is the first account of the ranking, or nil if none is usable.
func (e *Engine) best(now time.Time, exclude *Account) *Account {
	if items := e.rank(now, exclude, nil); len(items) > 0 {
		return items[0].account
	}
	return nil
}

// rank orders usable accounts from best to worst. Tiers keep healthy accounts
// ahead of thin or low ones, normal ahead of reserve; the user's criteria
// (rank_by) order accounts within a tier. Unusable accounts are excluded, and
// those include does not accept. The result is only valid until the next call.
func (e *Engine) rank(now time.Time, exclude *Account, include func(*Account) bool) []rankItem {
	items := e.ranking[:0]
	for _, a := range e.accounts {
		if a != exclude && (include == nil || include(a)) && e.usableAuto(a, now) {
			items = append(items, e.rankItem(a, now))
		}
	}
	e.ranking = items
	if len(items) < 2 {
		return items
	}
	sortRun(items, func(a, b *rankItem) int {
		if a.tier != b.tier {
			return a.tier - b.tier
		}
		return strings.Compare(a.account.label(), b.account.label())
	})
	for start := 0; start < len(items); {
		end := start + 1
		for end < len(items) && items[end].tier == items[start].tier {
			end++
		}
		refine(items[start:end], e.settings.RankBy)
		start = end
	}
	return items
}

// refine sorts accounts by the first criterion, and each run of tied accounts by
// the next one. A run is anchored at its best member, so "within a day" never
// chains across a week.
func refine(run []rankItem, by []string) {
	if len(run) < 2 || len(by) == 0 {
		return
	}
	sortRun(run, func(a, b *rankItem) int { return rankCompare(by[0], a, b) })
	for start := 0; start < len(run); {
		end := start + 1
		for end < len(run) && rankTied(by[0], &run[start], &run[end]) {
			end++
		}
		refine(run[start:end], by[1:])
		start = end
	}
}

// sortRun is a stable insertion sort. A pool has a handful of accounts, usually
// in order already.
func sortRun(run []rankItem, compare func(a, b *rankItem) int) {
	for i := 1; i < len(run); i++ {
		for j := i; j > 0 && compare(&run[j], &run[j-1]) < 0; j-- {
			run[j], run[j-1] = run[j-1], run[j]
		}
	}
}

// tier orders accounts for ranking: healthy normal accounts (strong, then
// unknown, then thin) before any reserve account, and any account above the
// threshold before low ones.
func (e *Engine) tier(a *Account, now time.Time) int {
	r, known := a.remaining(now)
	health := 0
	switch {
	case known && r >= e.settings.SwitchThresholdPercent+e.settings.SwitchBackMarginPercent:
		health = 0
	case !known:
		health = 1
	case r >= e.settings.SwitchThresholdPercent:
		health = 2
	default:
		return 8 + a.roleRank()
	}
	return health + 3*a.roleRank()
}

// clearlyBetter guards provisional re-ranking against flapping: a better
// tier, or a clear win on the user's ranking.
func (e *Engine) clearlyBetter(b, c *Account, now time.Time) bool {
	if tb, tc := e.tier(b, now), e.tier(c, now); tb != tc {
		return tb < tc
	}
	ok, _ := e.preferredOver(b, c, now)
	return ok
}

func (a *Account) describe(now time.Time) string {
	r, ok := a.remaining(now)
	if !ok {
		return a.label() + " (quota not yet observed)"
	}
	return fmt.Sprintf("%s (%.0f%% left)", a.label(), r)
}

// quotaSummary renders "62% left" or "quota not yet observed".
func (a *Account) quotaSummary(now time.Time) string {
	if r, ok := a.remaining(now); ok {
		return fmt.Sprintf("%.0f%% left", r)
	}
	return "quota not yet observed"
}

func (e *Engine) cacheWarm() time.Duration {
	return time.Duration(e.settings.CacheWarmMinutes) * time.Minute
}

// ---------------------------------------------------------------------------
// Observations
// ---------------------------------------------------------------------------

// ObserveAccounts refreshes the roster from host.auth.list.
func (e *Engine) ObserveAccounts(list []HostAccount) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.listening {
		e.listening = true
		e.listeningSince = e.now()
	}
	present := make(map[string]bool, len(list))
	for _, h := range list {
		if !strings.EqualFold(h.Provider, e.provider) || h.ID == "" {
			continue
		}
		present[h.ID] = true
		a := e.account(h.ID)
		a.inRoster = true
		if !a.EverInRoster {
			a.EverInRoster = true
			e.dirty = true
		}
		if h.Unavailable {
			if a.unavailSince.IsZero() {
				a.unavailSince = e.now()
			}
		} else {
			a.unavailSince = time.Time{}
		}
		a.authIndex = h.AuthIndex
		a.hostDisabled = h.Disabled
		a.hostUnavailable = h.Unavailable
		a.hostNextRetry = h.NextRetry
		a.hostStatus = h.Status
		if label := firstNonEmpty(h.Email, h.Label); label != "" && a.Label != label {
			a.Label = label
			e.dirty = true
		}
		if email := strings.TrimSpace(h.Email); email != "" && a.Email != email {
			a.Email = email
			e.dirty = true
		}
		if h.Plan != "" && a.Plan == "" {
			a.Plan = h.Plan
		}
	}
	for id, a := range e.st.Accounts {
		if !present[id] {
			a.inRoster = false
		}
	}
}

// observedAt is when a response's quota headers were true: the moment the response
// started, which can be well before an (async) usage record arrives.
func observedAt(at, now time.Time) time.Time {
	if at.IsZero() || at.After(now) || now.Sub(at) > 6*time.Hour {
		return now
	}
	return at
}

// ObserveUsage ingests a completed request: quota headers, quota failures and
// auth failures. Called asynchronously by the proxy's usage queue. It returns the
// account's latest quota, or false if none is known.
func (e *Engine) ObserveUsage(o UsageObservation) (Quota, bool) {
	if o.AuthID == "" {
		return Quota{}, false
	}
	if o.Provider != "" && !strings.EqualFold(o.Provider, e.provider) {
		return Quota{}, false
	}
	at := observedAt(o.At, e.now())
	q, hasQuota := e.parseHeaders(o.Headers, at)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	a := e.account(o.AuthID)
	if !o.Failed && at.After(a.LastUsed) {
		a.LastUsed = at
	}
	if hasQuota {
		if o.LimitRejected {
			q.LimitReached = true
		}
		e.mergeQuota(a, q, now)
		// A request just succeeded, so the 5-hour window is running.
		if !o.Failed && q.Short != nil && q.Short.ResetAt.After(a.WindowUntil) {
			a.WindowUntil = q.Short.ResetAt
		}
	}
	if o.Failed {
		if qe, ok := e.parseFailure(o.Status, o.Body, now); ok {
			until := qe.ResetAt
			if until.IsZero() && a.Quota != nil {
				until = a.Quota.NextReset(now, e.settings.SwitchThresholdPercent)
			}
			if !until.After(now) {
				until = now.Add(defaultBlock)
			}
			model := normalizeModel(o.Model)
			if e.settings.ModelLevelLimits && model != "" {
				// Mirrors the proxy's codex model-level-cooling: the limit
				// applies to this model only; other models keep the account.
				if a.ModelBlocks == nil {
					a.ModelBlocks = map[string]time.Time{}
				}
				if a.ModelBlocks[model].Before(until) {
					a.ModelBlocks[model] = until
					e.addHistory("exhausted", a.ID, "", fmt.Sprintf("%s reached the %s usage limit until %s; other models keep using it",
						e.label(a.ID), model, until.Local().Format("Mon 3:04 PM")))
				}
				e.dirty = true
			} else {
				e.block(a, until, "quota exhausted", now)
			}
		}
		// Other failures (401 refresh, 5xx, timeouts) are the proxy's to
		// handle: it cools the credential down and stops offering it, which
		// the router treats as a transient detour.
	}
	e.noteHealth(a, now)
	e.evaluateActive(now)
	return a.latest()
}

// ObserveHeaders ingests rate-limit headers as soon as an upstream response
// begins (TTFT) or a websocket quota event arrives, without waiting for the
// full stream to complete. It only updates quota state so concurrent requests
// can switch accounts before hitting 429; LastUsed, WindowUntil and request
// failures remain owned by ObserveUsage. It returns the account's latest quota,
// or false if none is known.
func (e *Engine) ObserveHeaders(id string, headers map[string][]string, at time.Time) (Quota, bool) {
	if id == "" {
		return Quota{}, false
	}
	q, ok := e.parseHeaders(headers, observedAt(at, e.now()))
	if !ok {
		return e.QuotaOf(id)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	a := e.account(id)
	e.mergeQuota(a, q, now)
	e.noteHealth(a, now)
	e.evaluateActive(now)
	return a.latest()
}

// ApplyPolledQuota stores a snapshot fetched from the provider's usage endpoint.
func (e *Engine) ApplyPolledQuota(id string, q Quota, pollErr error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	a := e.account(id)
	a.LastPolled = now
	a.forcePoll = false
	e.lastPoll = now
	if pollErr != nil {
		a.PollError = pollErr.Error()
		e.dirty = true
		return
	}
	a.PollError = ""
	e.mergeQuota(a, q, now)
	e.noteHealth(a, now)
	e.evaluateActive(now)
}

func (e *Engine) mergeQuota(a *Account, q Quota, now time.Time) {
	if a.Quota == nil {
		a.Quota = &Quota{}
	}
	// Usage records can arrive out of order (a long stream finishes after a
	// later short request), so never let older numbers replace newer ones.
	if q.Short != nil && (a.Quota.Short == nil || !q.Short.ObservedAt.Before(a.Quota.Short.ObservedAt)) {
		a.Quota.Short = q.Short
	}
	if q.Long != nil && (a.Quota.Long == nil || !q.Long.ObservedAt.Before(a.Quota.Long.ObservedAt)) {
		a.Quota.Long = q.Long
	}
	if q.ObservedAt.Before(a.Quota.ObservedAt) {
		e.dirty = true
		return
	}
	a.Quota.LimitReached = q.LimitReached
	a.Quota.ObservedAt = q.ObservedAt
	a.Quota.Source = q.Source
	if q.Plan != "" {
		a.Quota.Plan = q.Plan
		a.Plan = q.Plan
	}
	e.dirty = true
	switch {
	case q.LimitReached:
		until := a.Quota.NextReset(now, 0.5)
		if until.IsZero() {
			until = a.Quota.NextReset(now, e.settings.SwitchThresholdPercent)
		}
		if !until.After(now) {
			until = now.Add(defaultBlock)
		}
		e.block(a, until, "quota exhausted", now)
	case a.BlockReason == "quota exhausted" && a.BlockedUntil.After(now):
		// Fresh data proving the account has quota again ends the block early
		// (e.g. a reset happened sooner than predicted).
		if r, ok := a.Quota.MinRemaining(now); ok && r >= e.settings.SwitchThresholdPercent {
			a.BlockedUntil = time.Time{}
			a.BlockReason = ""
		}
	}
}

func (e *Engine) block(a *Account, until time.Time, reason string, now time.Time) {
	if a.BlockedUntil.After(now) && a.BlockReason == reason && !until.After(a.BlockedUntil) {
		return
	}
	a.BlockedUntil = until
	a.BlockReason = reason
	e.dirty = true
}

// noteHealth logs one history entry per down/up transition of an account.
func (e *Engine) noteHealth(a *Account, now time.Time) {
	down := a.BlockedUntil.After(now) || e.low(a, now)
	if down == a.Down {
		return
	}
	a.Down = down
	e.dirty = true
	if down {
		detail := "below threshold"
		if a.BlockedUntil.After(now) {
			detail = fmt.Sprintf("%s until %s", a.BlockReason, a.BlockedUntil.Local().Format("Mon 3:04 PM"))
		} else if r, ok := a.Quota.MinRemaining(now); ok {
			detail = fmt.Sprintf("%.0f%% remaining", r)
		}
		e.addHistory("exhausted", a.ID, "", fmt.Sprintf("%s is down: %s", a.label(), detail))
	} else {
		e.addHistory("recovered", "", a.ID, fmt.Sprintf("%s recovered: %s", a.label(), a.quotaSummary(now)))
	}
}

// Tick runs periodic maintenance: recoveries, switch-back evaluation, and
// bounded cleanup of idle sessions.
func (e *Engine) Tick() {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	e.expirePause(now)
	for _, a := range e.accounts {
		if !a.BlockedUntil.IsZero() && !a.BlockedUntil.After(now) {
			a.BlockedUntil = time.Time{}
			a.BlockReason = ""
			e.dirty = true
		}
		for m, until := range a.ModelBlocks {
			if !until.After(now) {
				delete(a.ModelBlocks, m)
				e.dirty = true
			}
		}
		e.noteHealth(a, now)
	}
	e.evaluateActive(now)
	// Paused sessions are not idle; forgetting them would cost their cache.
	// The size caps below still apply.
	if e.st.Pause == nil {
		for k, b := range e.st.Families {
			if now.Sub(b.LastSeen) > familyTTL {
				delete(e.st.Families, k)
				e.dirty = true
			}
		}
		step := 0
		for k, l := range e.st.Links {
			e.letRequestsIn(step)
			step++
			if now.Sub(l.Seen) > familyTTL {
				delete(e.st.Links, k)
				e.dirty = true
			}
		}
	}
	if len(e.st.Links) > maxLinks {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(e.st.Links))
		for k, l := range e.st.Links {
			all = append(all, kv{k, l.Seen})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
		for _, item := range all[:len(all)-maxLinks] {
			delete(e.st.Links, item.k)
		}
		e.dirty = true
	}
	if len(e.st.Families) > maxFamilies {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(e.st.Families))
		for k, b := range e.st.Families {
			all = append(all, kv{k, b.LastSeen})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
		for _, item := range all[:len(all)-maxFamilies] {
			delete(e.st.Families, item.k)
		}
		e.dirty = true
	}
}

// PollTarget is an account whose quota should be refreshed actively.
type PollTarget struct {
	ID        string
	AuthIndex string
}

// PollTargets returns accounts whose quota data is missing or older than the
// poll interval (or whose window reset has passed since the last observation).
func (e *Engine) PollTargets() []PollTarget {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	interval := time.Duration(e.settings.QuotaPollMinutes) * time.Minute
	var out []PollTarget
	for _, a := range e.known(now) {
		if a.authIndex == "" || !a.inRoster || a.hostDisabled {
			continue
		}
		// With periodic polling off, only an explicit refresh polls.
		if e.settings.QuotaPollMinutes <= 0 && !a.forcePoll {
			continue
		}
		if !a.forcePoll && !a.LastPolled.IsZero() && now.Sub(a.LastPolled) < interval/2 {
			continue // includes back-off after errors
		}
		due := a.forcePoll || a.Quota == nil || now.Sub(a.Quota.ObservedAt) >= interval
		if !due && a.Quota != nil {
			for _, w := range []*Window{a.Quota.Short, a.Quota.Long} {
				if w != nil && !w.ResetAt.IsZero() && !now.Before(w.ResetAt) && w.ObservedAt.Before(w.ResetAt) {
					due = true
				}
			}
		}
		if due {
			out = append(out, PollTarget{ID: a.ID, AuthIndex: a.authIndex})
		}
	}
	return out
}

// ForcePollAll makes every account due for polling on the next poll cycle.
func (e *Engine) ForcePollAll() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, a := range e.st.Accounts {
		a.forcePoll = true
	}
}

// ---------------------------------------------------------------------------
// Manual control
// ---------------------------------------------------------------------------

var ErrUnknownAccount = errors.New("unknown account")

// SetAuto returns to automatic routing.
func (e *Engine) SetAuto() {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	if e.st.Mode == ModeAuto {
		return
	}
	pinned := e.st.Pinned
	e.st.Mode = ModeAuto
	e.st.Pinned = ""
	e.dirty = true
	e.addHistory("manual", pinned, "", "Automatic routing resumed")
	// Keep the previously pinned account as the current account (no forced
	// switch, so its warm sessions keep their cache) unless it needs to change.
	if a := e.st.Accounts[pinned]; pinned != "" && e.usableAuto(a, now) {
		e.st.Active = pinned
		e.st.ActiveManual = false
		e.st.ActiveReason = "Kept after leaving manual mode: " + a.describe(now)
		e.st.ActiveSince = now
		e.st.LastSwitch = now
	}
	e.evaluateActive(now)
}

// Pin switches to manual mode, routing every request to id.
func (e *Engine) Pin(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.st.Accounts[id]; !ok {
		return ErrUnknownAccount
	}
	if e.st.Mode == ModeManual && e.st.Pinned == id {
		return nil
	}
	from := e.st.Pinned
	if from == "" {
		from = e.st.Active
	}
	e.st.Mode = ModeManual
	e.st.Pinned = id
	e.st.Active = id
	e.st.ProvisionalUntil = time.Time{}
	e.st.ActiveSince = e.now()
	e.st.ActiveReason = "Pinned manually"
	e.dirty = true
	e.addHistory("manual", from, id, "Pinned "+e.label(id)+"; manual mode")
	return nil
}

// Select makes id the current account while staying in automatic mode. The
// choice is sticky: switch-back will not move away from it, only the
// threshold/exhaustion rules can.
func (e *Engine) Select(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.st.Accounts[id]; !ok {
		return ErrUnknownAccount
	}
	now := e.now()
	if e.st.Mode == ModeManual {
		e.st.Mode = ModeAuto
		e.st.Pinned = ""
	}
	from := e.st.Active
	e.st.Active = id
	e.st.ActiveManual = true
	e.st.ProvisionalUntil = time.Time{}
	e.st.ActiveReason = "Selected manually"
	e.st.ActiveSince = now
	e.st.LastSwitch = now
	e.dirty = true
	e.addHistory("manual", from, id, "Switched to "+e.label(id)+" by hand; automatic routing continues from here")
	return nil
}

// ---------------------------------------------------------------------------
// History
// ---------------------------------------------------------------------------

func (e *Engine) addHistory(kind, from, to, reason string) {
	now := e.now()
	if n := len(e.st.History); n > 0 {
		last := &e.st.History[n-1]
		if last.Kind == kind && last.From == from && last.To == to && last.Reason == reason && now.Sub(last.At) < historyCoalesce {
			if last.Count == 0 {
				last.Count = 1
			}
			last.Count++
			last.At = now
			e.dirty = true
			return
		}
	}
	entry := HistoryEntry{At: now, Kind: kind, From: from, To: to, Reason: reason}
	e.st.History = append(e.st.History, entry)
	e.trimHistory()
	if len(e.pending) < 100 {
		e.pending = append(e.pending, entry)
	}
	e.dirty = true
}

// DrainEvents returns history entries added since the last call (for logging).
func (e *Engine) DrainEvents() []HistoryEntry {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.pending
	e.pending = nil
	return out
}

func (e *Engine) trimHistory() {
	limit := e.settings.HistoryLimit
	if limit <= 0 {
		limit = DefaultSettings().HistoryLimit
	}
	if over := len(e.st.History) - limit; over > 0 {
		e.st.History = append([]HistoryEntry(nil), e.st.History[over:]...)
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// labelFromID turns "codex-0898cc86-name@example.com-plus.json" into
// "name@example.com" for display when the host has not supplied an email.
func labelFromID(id string) string {
	s := strings.TrimSuffix(id, ".json")
	parts := strings.Split(s, "-")
	for _, p := range parts {
		if strings.Contains(p, "@") {
			return p
		}
	}
	return s
}

func settingsEqual(a, b Settings) bool {
	return fmt.Sprintf("%+v", a) == fmt.Sprintf("%+v", b)
}

// poolName is the provider's display name for user-facing text.
func (e *Engine) poolName() string {
	if e.provider == ProviderClaude {
		return "Claude"
	}
	return "Codex"
}

// parseHeaders reads this provider's rate-limit response headers.
func (e *Engine) parseHeaders(headers map[string][]string, at time.Time) (Quota, bool) {
	if e.provider == ProviderClaude {
		return ParseClaudeQuotaHeaders(headers, at)
	}
	return ParseQuotaHeaders(headers, at)
}

// parseFailure recognizes this provider's usage-limit failure bodies.
func (e *Engine) parseFailure(status int, body string, now time.Time) (QuotaError, bool) {
	if e.provider == ProviderClaude {
		return ParseClaudeQuotaError(status, body, now)
	}
	return ParseQuotaError(status, body, now)
}

// QuotaOf returns an account's latest quota, or false if none is known.
func (e *Engine) QuotaOf(id string) (Quota, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.st.Accounts[id].latest()
}

// latest is the account's quota for use outside the lock. New readings replace a
// quota's windows and never change them, so sharing them is safe.
func (a *Account) latest() (Quota, bool) {
	if a == nil || a.Quota == nil {
		return Quota{}, false
	}
	return *a.Quota, true
}

// QuotaAvailable reports whether the account's latest quota shows room left
// and the router holds no usage-limit block on it, account-wide or per model.
func (e *Engine) QuotaAvailable(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	a := e.st.Accounts[id]
	if a == nil || a.Quota == nil || a.Quota.LimitReached || a.BlockedUntil.After(now) {
		return false
	}
	for _, until := range a.ModelBlocks {
		if until.After(now) {
			return false
		}
	}
	r, ok := a.Quota.MinRemaining(now)
	return ok && r > 0
}

// AccountIDs lists the accounts that still exist.
func (e *Engine) AccountIDs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	known := e.known(e.now())
	ids := make([]string, len(known))
	for i, a := range known {
		ids[i] = a.ID
	}
	return ids
}
