package router

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	log "github.com/sirupsen/logrus"
)

const (
	rosterEvery     = 30 * time.Second
	pollTimeout     = 20 * time.Second
	maxPollsPerTick = 3
	rosterGrace     = time.Minute
)

// Loop timing; variables so tests can shorten them.
var (
	InitialLoopDelay = 2 * time.Second
	TickEvery        = 15 * time.Second
)

// Pool is one provider's engine with its background work: roster refresh, quota
// polling, window starts, banked resets, persistence and holding requests.
type Pool struct {
	Engine *engine.Engine

	provider string
	host     Host
	observe  func(provider, id string, q engine.Quota, known bool)
	// persist is off in tests that have no data folder.
	persist bool

	// startedAt and rosterSeen are touched only by the maintenance loop.
	startedAt  time.Time
	rosterSeen bool

	settingsMu sync.Mutex
	mu         sync.Mutex
	cancel     context.CancelFunc
	done       chan struct{}
	pollNow    chan struct{}
	startWake  chan struct{}
	resetWake  chan struct{}
	lastErr    string
	held       *holder
}

// newPool creates a pool and restores its saved settings and state.
func newPool(provider string, host Host, observe func(provider, id string, q engine.Quota, known bool), clock func() time.Time) *Pool {
	settings, warnings := loadSettings(provider)
	p := &Pool{
		Engine:    engine.NewForProvider(provider, settings, warnings, clock),
		provider:  provider,
		host:      host,
		observe:   observe,
		persist:   true,
		pollNow:   make(chan struct{}, 1),
		startWake: make(chan struct{}, 1),
		resetWake: make(chan struct{}, 1),
		held:      newHolder(),
	}
	if st, ok, err := engine.LoadState(engineStatePath(provider)); err != nil {
		p.lastErr = err.Error()
		log.WithField("provider", provider).Warnf("router: starting with fresh state: %v", err)
	} else if ok {
		p.Engine.Restore(st)
	}
	return p
}

// addSnapshots puts the pool's live state and settings into backups, read from the
// engine rather than from disk so a backup never misses the last few seconds.
func (p *Pool) addSnapshots() {
	tpr.AddSnapshot("data/router/"+p.provider+".state.json", func(w io.Writer) error {
		st, _ := p.Engine.Export()
		p.Engine.MarkDirty()
		return json.NewEncoder(w).Encode(st)
	})
	tpr.AddSnapshot("data/router/"+p.provider+".settings.json", func(w io.Writer) error {
		s, _ := p.Engine.Settings()
		return json.NewEncoder(w).Encode(s)
	})
}

// start launches the background loops (idempotent).
func (p *Pool) start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		return
	}
	p.held.start()
	p.startedAt = time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan struct{})
	loopDone, starterDone, resetDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go p.loop(ctx, loopDone)
	go p.starterLoop(ctx, starterDone)
	go p.resetLoop(ctx, resetDone)
	go func(done chan struct{}) {
		<-loopDone
		<-starterDone
		<-resetDone
		close(done)
	}(p.done)
}

// stop lets held requests go, halts the loops and saves state.
func (p *Pool) stop() {
	p.held.stop()
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.cancel, p.done = nil, nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
		p.logEvents()
	}
	p.Flush()
}

// WakeStarter re-evaluates scheduled window starts now, after a change.
func (p *Pool) WakeStarter() {
	select {
	case p.startWake <- struct{}{}:
	default:
	}
}

// RequestPoll asks the loop to refresh every account's quota now.
func (p *Pool) RequestPoll() {
	p.Engine.ForcePollAll()
	select {
	case p.pollNow <- struct{}{}:
	default:
	}
}

// Flush saves state if it changed.
func (p *Pool) Flush() {
	if !p.persist {
		return
	}
	if _, err := p.Engine.Save(engineStatePath(p.provider)); err != nil {
		p.setErr(fmt.Sprintf("save state: %v", err))
	}
}

// LastError returns the most recent background error, for the panel.
func (p *Pool) LastError() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastErr
}

func (p *Pool) setErr(msg string) {
	p.mu.Lock()
	p.lastErr = msg
	p.mu.Unlock()
}

func (p *Pool) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	select {
	case <-ctx.Done():
		return
	case <-time.After(InitialLoopDelay):
	}
	var lastRoster time.Time
	ticker := time.NewTicker(TickEvery)
	defer ticker.Stop()
	for {
		p.iteration(ctx, &lastRoster)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-p.pollNow:
			lastRoster = time.Time{}
		}
	}
}

// iteration runs one maintenance pass. A panic is contained to this pass, so the
// loop keeps refreshing, polling and saving afterwards.
func (p *Pool) iteration(ctx context.Context, lastRoster *time.Time) {
	defer func() {
		if r := recover(); r != nil {
			p.setErr(fmt.Sprintf("background task recovered from panic: %v", r))
		}
	}()
	if time.Since(*lastRoster) >= rosterEvery {
		list := p.host.Accounts()
		if p.rosterReady(list) {
			p.Engine.ObserveAccounts(list)
			*lastRoster = time.Now()
		}
	}
	p.Engine.Tick()
	p.pollDue(ctx)
	p.logEvents()
	p.Flush()
}

// rosterReady guards the start of a run. The router starts before the auth manager
// has loaded its credentials, and an empty first list would read as every saved
// account having been deleted, costing the current account and the sessions on it.
// So an empty list only counts once a list has been seen, or after a grace period
// for a server that really has no accounts.
func (p *Pool) rosterReady(list []engine.HostAccount) bool {
	if len(list) > 0 {
		p.rosterSeen = true
	}
	return p.rosterSeen || time.Since(p.startedAt) >= rosterGrace
}

func (p *Pool) pollDue(ctx context.Context) {
	for i, t := range p.Engine.PollTargets() {
		if i >= maxPollsPerTick || ctx.Err() != nil {
			return
		}
		p.refreshQuota(ctx, t.ID, t.AuthIndex)
	}
}

// refreshQuota polls one account, if it has a usage endpoint to poll, and records
// the result. API-key credentials have none and rely on response headers.
func (p *Pool) refreshQuota(ctx context.Context, id, authIndex string) {
	if authIndex == "" {
		return
	}
	q, err := p.host.FetchQuota(ctx, p.provider, id)
	p.Engine.ApplyPolledQuota(id, q, err)
	if err != nil {
		return
	}
	p.releaseCooldown(ctx, id)
	if p.observe != nil {
		q, known := p.Engine.QuotaOf(id)
		p.observe(p.provider, id, q, known)
	}
}

// releaseCooldown ends the proxy's usage-limit cooldown on an account that a
// fresh poll shows has quota again. The proxy otherwise drops the account from
// every candidate list until the reset time in its last 429, which can be days
// away after a weekly limit even when the provider resets early, so the router
// could never pick it.
func (p *Pool) releaseCooldown(ctx context.Context, id string) {
	if !p.Engine.QuotaAvailable(id) {
		return
	}
	released, err := p.host.ReleaseQuotaCooldown(ctx, id)
	if err != nil {
		p.setErr("clear cooldown: " + SanitizeError(err.Error()))
		return
	}
	if released {
		log.WithFields(log.Fields{"provider": p.provider, "auth": id}).Info("router: cleared the proxy's usage-limit cooldown: a fresh poll shows quota left")
	}
}

// logEvents logs the routing events since the last call and returns their number.
func (p *Pool) logEvents() int {
	events := p.Engine.DrainEvents()
	for _, ev := range events {
		log.WithFields(log.Fields{"provider": p.provider, "kind": ev.Kind, "from": ev.From, "to": ev.To}).Info("router: " + ev.Reason)
	}
	return len(events)
}
