package difftest

import (
	"fmt"
	"strings"
	"time"
)

// BankedReset is one spendable reset an account holds: a Claude reset grant or a
// Codex manual reset credit. It carries no credential material.
type BankedReset struct {
	// ID names the grant or credit upstream. Codex consumes credits without an ID.
	ID        string
	ExpiresAt time.Time
	// Blocker says why the reset cannot be spent now, or is empty when it can.
	Blocker string
}

// ResetDecision is what to do about one account's banked resets.
type ResetDecision struct {
	// Spend is the reset to use now, if any.
	Spend *BankedReset
	// Blocked is a due reset that cannot be spent; it will expire unused.
	Blocked *BankedReset
	// NextDue is when the soonest reset not yet due falls due, or zero.
	NextDue time.Time
}

// DecideResets picks the reset to spend: the soonest-expiring one that is due,
// meaning within lead of its expiry and not yet expired. Pure policy, no I/O.
func DecideResets(resets []BankedReset, now time.Time, lead time.Duration) ResetDecision {
	var d ResetDecision
	for i := range resets {
		r := resets[i]
		if r.ExpiresAt.IsZero() || !r.ExpiresAt.After(now) {
			continue
		}
		due := r.ExpiresAt.Add(-lead)
		if due.After(now) {
			if d.NextDue.IsZero() || due.Before(d.NextDue) {
				d.NextDue = due
			}
			continue
		}
		if r.Blocker != "" {
			if d.Blocked == nil || r.ExpiresAt.Before(d.Blocked.ExpiresAt) {
				d.Blocked = &r
			}
			continue
		}
		if d.Spend == nil || r.ExpiresAt.Before(d.Spend.ExpiresAt) {
			d.Spend = &r
		}
	}
	return d
}

// RecordReset adds an automatic banked-reset event to the routing history.
func (e *Engine) RecordReset(account, what string, expiresAt time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	what = strings.TrimSpace(what)
	if what == "" {
		return
	}
	e.addHistory("reset", "", account, fmt.Sprintf("%s: %s (expiring %s)", e.label(account), what, clockText(expiresAt)))
}
