package router

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	log "github.com/sirupsen/logrus"
)

// Banked-reset loop timing. Variables so tests can shorten them.
var (
	// ResetCheckEvery is how often each account's banked resets are re-read.
	ResetCheckEvery = 30 * time.Minute
	// resetIdleWait bounds the loop's sleep, so a settings change is noticed.
	resetIdleWait = 5 * time.Minute
	// resetBlockedRecheck re-reads a due reset that cannot be spent yet, since
	// a cooldown can end or the account can reach its limit before it expires.
	resetBlockedRecheck = 5 * time.Minute
	// resetErrorRetry follows a failed read.
	resetErrorRetry = 15 * time.Minute
	// resetUnknownHold follows a spend with no answer: a reset may have been used.
	resetUnknownHold = time.Hour
	// resetRefusedHold follows a spend the provider refused.
	resetRefusedHold = 15 * time.Minute
)

const maxResetReadsPerPass = 4

// resetTrack is what the reset loop remembers about one account. Only the reset
// loop touches it.
type resetTrack struct {
	checkAt   time.Time
	holdUntil time.Time
	// noted holds the IDs of due resets already reported as blocked.
	noted map[string]bool
}

// WakeResets re-evaluates banked resets now, after a settings change.
func (p *Pool) WakeResets() {
	select {
	case p.resetWake <- struct{}{}:
	default:
	}
}

// resetLoop spends banked resets shortly before they expire unused.
func (p *Pool) resetLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	rh, ok := p.host.(ResetHost)
	if !ok {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(InitialLoopDelay):
	}
	tracks := map[string]*resetTrack{}
	for {
		wait := p.runResets(ctx, rh, tracks, time.Now())
		wait = max(wait, time.Second)
		timer := time.NewTimer(min(wait, resetIdleWait))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.resetWake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// runResets makes one pass over the pool's accounts and returns how long to wait
// before the next. A panic is contained to this pass.
func (p *Pool) runResets(ctx context.Context, rh ResetHost, tracks map[string]*resetTrack, now time.Time) (wait time.Duration) {
	wait = resetIdleWait
	defer func() {
		if r := recover(); r != nil {
			p.setErr(fmt.Sprintf("banked reset check recovered from panic: %v", r))
			wait = resetIdleWait
		}
	}()
	settings, _ := p.Engine.Settings()
	if !settings.AutoUseExpiringResets {
		clear(tracks)
		return resetIdleWait
	}
	lead := time.Duration(settings.ExpiringResetLeadMinutes) * time.Minute
	next := now.Add(resetIdleWait)
	reads := 0
	seen := map[string]bool{}
	for _, a := range p.host.Accounts() {
		if ctx.Err() != nil {
			return resetIdleWait
		}
		if !strings.EqualFold(a.Provider, p.provider) || a.AuthIndex == "" || a.Disabled {
			continue
		}
		seen[a.ID] = true
		if !p.resetReady(a.ID) {
			// Wait for a quota read to succeed first, which shows the credential works.
			next = earliest(next, now.Add(TickEvery))
			continue
		}
		t := tracks[a.ID]
		if t == nil {
			t = &resetTrack{noted: map[string]bool{}}
			tracks[a.ID] = t
		}
		if now.Before(t.checkAt) {
			next = earliest(next, t.checkAt)
			continue
		}
		if reads >= maxResetReadsPerPass {
			next = earliest(next, now.Add(30*time.Second))
			continue
		}
		reads++
		p.checkResets(ctx, rh, a.ID, t, now, lead)
		next = earliest(next, t.checkAt)
	}
	for id := range tracks {
		if !seen[id] {
			delete(tracks, id)
		}
	}
	p.logEvents()
	p.Flush()
	if len(seen) == 0 {
		// The auth manager may not have loaded its credentials yet.
		return TickEvery
	}
	return next.Sub(now)
}

// resetReady reports whether the pool knows the account and has read its quota.
func (p *Pool) resetReady(id string) bool {
	if _, ok := p.Engine.StartTarget(id); !ok {
		return false
	}
	short, long := p.Engine.UsedPercents(id)
	return short != nil || long != nil
}

// checkResets reads one account's banked resets and spends one if it is due.
func (p *Pool) checkResets(ctx context.Context, rh ResetHost, id string, t *resetTrack, now time.Time, lead time.Duration) {
	resets, err := rh.ListResets(ctx, p.provider, id)
	if err != nil {
		log.WithField("provider", p.provider).Debugf("router: banked resets could not be read for %s: %s", id, shortError(err))
		t.checkAt = now.Add(resetErrorRetry)
		return
	}
	d := engine.DecideResets(resets, now, lead)
	t.checkAt = now.Add(ResetCheckEvery)
	if !d.NextDue.IsZero() {
		t.checkAt = earliest(t.checkAt, d.NextDue)
	}
	switch {
	case d.Spend != nil && now.Before(t.holdUntil):
		// One reset per account per lead: a second one at once clears nothing.
		if t.holdUntil.Before(d.Spend.ExpiresAt) {
			t.checkAt = earliest(t.checkAt, t.holdUntil)
		}
	case d.Spend != nil:
		p.spendReset(ctx, rh, id, *d.Spend, t, now, lead)
	case d.Blocked != nil:
		if !t.noted[d.Blocked.ID] {
			t.noted[d.Blocked.ID] = true
			p.Engine.RecordReset(id, "a banked reset is about to expire but cannot be used yet ("+blockerText(d.Blocked.Blocker)+")", d.Blocked.ExpiresAt)
		}
		t.checkAt = earliest(t.checkAt, now.Add(resetBlockedRecheck))
	}
}

func (p *Pool) spendReset(ctx context.Context, rh ResetHost, id string, r engine.BankedReset, t *resetTrack, now time.Time, lead time.Duration) {
	out, err := rh.UseReset(ctx, p.provider, id, r)
	switch {
	case err != nil && errors.Is(err, ErrResetOutcomeUnknown):
		t.holdUntil = now.Add(resetUnknownHold)
		p.Engine.RecordReset(id, "tried to use an expiring banked reset, but the provider did not confirm the outcome; not retrying for an hour", r.ExpiresAt)
	case err != nil:
		t.holdUntil = now.Add(resetRefusedHold)
		p.Engine.RecordReset(id, "could not use an expiring banked reset: "+shortError(err), r.ExpiresAt)
	case out.Spent:
		t.holdUntil = now.Add(lead)
		p.Engine.RecordReset(id, "used a banked reset before it expired", r.ExpiresAt)
		if authIndex, ok := p.Engine.StartTarget(id); ok {
			p.refreshQuota(ctx, id, authIndex)
		}
	default:
		t.holdUntil = now.Add(resetRefusedHold)
		p.Engine.RecordReset(id, "the provider declined an expiring banked reset ("+blockerText(out.Code)+")", r.ExpiresAt)
	}
	t.checkAt = earliest(t.checkAt, t.holdUntil)
}

func blockerText(code string) string {
	switch code {
	case "not_limited":
		return "it needs the account to be at its limit"
	case "cooldown":
		return "a reset cooldown is running"
	case "paused":
		return "the grant is paused"
	case "not_started":
		return "the grant has not started"
	case "ineligible":
		return "the account is not eligible"
	case "not_usable", "unavailable":
		return "resets are unavailable right now"
	case "rate_limited":
		return "rate limited"
	case "auth_error":
		return "authorization refused"
	case "":
		return "no reason given"
	}
	return code
}
