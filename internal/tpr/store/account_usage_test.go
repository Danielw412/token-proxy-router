package store

import (
	"testing"
	"time"
)

func TestAccountUsageRollup(t *testing.T) {
	s := openTemp(t)
	base := testNow.Add(-FullDetailFor - time.Hour)
	key := AccountMinute{Provider: "codex", Account: "a", At: base, Workload: Workload{Model: "m", Tier: "fast", Effort: "high"}}
	delta := UsageCounts{
		TokenCounts: TokenCounts{Requests: 1, Failures: 1, Input: 4, Output: 2, CacheRead: 6, CacheCreation: 5, Reasoning: 1, Total: 17, DurationMS: 1501},
		CostMicros:  333_333,
		Unpriced:    TokenSplit{Input: 4, CacheRead: 6, CacheWrite: 2, CacheWriteLong: 3, Output: 2},
	}
	addRow := func(k AccountMinute) {
		t.Helper()
		if err := s.AddAccountUsage(map[AccountMinute]UsageCounts{k: delta}); err != nil {
			t.Fatal(err)
		}
	}
	addRow(key)
	addRow(key)
	other := key
	other.At = base.Add(time.Minute)
	addRow(other)
	other.Tier = "default"
	addRow(other)
	other.At = testNow
	addRow(other)
	for i := 0; i < 3; i++ {
		if i == 1 {
			addRow(key)
		}
		if err := s.ApplyRetention(testNow); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.AccountUsage(base, testNow)
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	var sum UsageCounts
	for _, r := range rows {
		sum.Add(r.UsageCounts)
		if r.Tier == "fast" && (r.Requests != 4 || !r.At.Equal(base)) {
			t.Fatalf("fast: %+v", r)
		}
	}
	var want UsageCounts
	for range 6 {
		want.Add(delta)
	}
	if sum != want || sum.CostMicros != 1_999_998 || sum.DurationMS != 9006 || sum.Unpriced.Total() != 6*17 {
		t.Fatalf("sum: %+v", sum)
	}
}
