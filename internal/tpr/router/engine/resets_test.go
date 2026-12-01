package engine

import (
	"testing"
	"time"
)

func TestDecideResetsSpendsSoonestDue(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	lead := 30 * time.Minute
	resets := []BankedReset{
		{ID: "later", ExpiresAt: now.Add(20 * time.Minute)},
		{ID: "soon", ExpiresAt: now.Add(10 * time.Minute)},
		{ID: "gone", ExpiresAt: now.Add(-time.Minute)},
		{ID: "future", ExpiresAt: now.Add(3 * time.Hour)},
		{ID: "no-expiry"},
	}
	d := DecideResets(resets, now, lead)
	if d.Spend == nil || d.Spend.ID != "soon" {
		t.Fatalf("spend = %+v, want soon", d.Spend)
	}
	if want := now.Add(3*time.Hour - lead); !d.NextDue.Equal(want) {
		t.Fatalf("next due = %v, want %v", d.NextDue, want)
	}
}

func TestDecideResetsNothingDue(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d := DecideResets([]BankedReset{{ID: "a", ExpiresAt: now.Add(31 * time.Minute)}}, now, 30*time.Minute)
	if d.Spend != nil || d.Blocked != nil {
		t.Fatalf("nothing should be due: %+v", d)
	}
	if want := now.Add(time.Minute); !d.NextDue.Equal(want) {
		t.Fatalf("next due = %v, want %v", d.NextDue, want)
	}
}

func TestDecideResetsBlockedIsNotSpent(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d := DecideResets([]BankedReset{{ID: "a", ExpiresAt: now.Add(5 * time.Minute), Blocker: "not_limited"}}, now, 30*time.Minute)
	if d.Spend != nil {
		t.Fatalf("a blocked reset must not be spent: %+v", d.Spend)
	}
	if d.Blocked == nil || d.Blocked.ID != "a" {
		t.Fatalf("blocked = %+v, want a", d.Blocked)
	}
}

func TestExpiringResetSettings(t *testing.T) {
	d, _ := DefaultSettings().Normalize(nil)
	if !d.AutoUseExpiringResets || d.ExpiringResetLeadMinutes != DefaultExpiringResetLeadMinutes {
		t.Fatalf("defaults = %v, %d", d.AutoUseExpiringResets, d.ExpiringResetLeadMinutes)
	}
	s := DefaultSettings()
	s.ExpiringResetLeadMinutes = 1
	s, warnings := s.Normalize(nil)
	if s.ExpiringResetLeadMinutes != MinExpiringResetLeadMinutes || len(warnings) == 0 {
		t.Fatalf("lead = %d, warnings %v", s.ExpiringResetLeadMinutes, warnings)
	}
	s, _ = ParseSettings([]byte("auto_use_expiring_resets: false\n"))
	if s.AutoUseExpiringResets || s.ExpiringResetLeadMinutes != DefaultExpiringResetLeadMinutes {
		t.Fatalf("parsed = %v, %d", s.AutoUseExpiringResets, s.ExpiringResetLeadMinutes)
	}
}
