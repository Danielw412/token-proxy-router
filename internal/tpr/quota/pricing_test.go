package quota

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/store"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// Every want is worked out by hand from the price pages, in millionths of a dollar.
func TestRequestPrices(t *testing.T) {
	n := usage.Int64Ptr
	for name, c := range map[string]struct {
		provider, model string
		rec             usage.Record
		want            int64
		split           [5]int64 // input, cache read, cache write, output, total
	}{
		// 1000*4 + 9000*.2 + 200*5 + 100*8 + 500*20
		"claude cache is outside input": {"claude", "claude-opus-5-6", usage.Record{Detail: usage.Detail{
			InputTokens: 1000, CacheReadTokens: 9000, CacheCreationTokens: 300, OutputTokens: 500,
			CacheCreation5mTokens: n(200), CacheCreation1hTokens: n(100),
		}}, 17_600, [5]int64{1000, 9000, 300, 500, 10_800}},
		// 700*2 + 9000*.1 + 200*2.5 + 100*5 + 500*10, reasoning inside output
		"openai cache is inside input": {"codex", "gpt-6.2-sol", usage.Record{Detail: usage.Detail{
			InputTokens: 10_000, CacheReadTokens: 9000, CachedTokens: 9000, CacheCreationTokens: 300, OutputTokens: 500, ReasoningTokens: 400,
			CacheCreation30mTokens: n(200), CacheCreation12hTokens: n(100), TotalTokens: 10_500,
		}}, 8300, [5]int64{700, 9000, 300, 500, 10_500}},
		// 300*5 + 500*20
		"a missing lifetime is the shorter one": {"claude", "claude-opus-5-6", usage.Record{Detail: usage.Detail{
			CacheCreationTokens: 300, CachedTokens: 300, OutputTokens: 500,
		}}, 11_500, [5]int64{0, 0, 300, 500, 800}},
		// 2 * (1000*4 + 500*20)
		"claude fast mode": {"claude", "claude-opus-5-6", usage.Record{Detail: usage.Detail{
			InputTokens: 1000, OutputTokens: 500, Speed: "fast",
		}}, 28_000, [5]int64{1000, 0, 0, 500, 1500}},
		// Asked for fast, served at standard speed: 1000*4 + 500*20
		"claude served at standard": {"claude", "claude-opus-5-6", usage.Record{EffectiveServiceTier: "fast", Detail: usage.Detail{
			InputTokens: 1000, OutputTokens: 500, Speed: "standard",
		}}, 14_000, [5]int64{1000, 0, 0, 500, 1500}},
		// 100000 tokens is not over: 100000*.1 + 100*.5
		"haiku at the limit": {"claude", "claude-haiku-5-5", usage.Record{Detail: usage.Detail{
			InputTokens: 100_000, OutputTokens: 100,
		}}, 10_050, [5]int64{100_000, 0, 0, 100, 100_100}},
		// 5 * (1*.1 + 100000*.01 + 100*.5)
		"haiku over the limit through its cache": {"claude", "claude-haiku-5-5", usage.Record{Detail: usage.Detail{
			InputTokens: 1, CacheReadTokens: 100_000, OutputTokens: 100,
		}}, 5251, [5]int64{1, 100_000, 0, 100, 100_101}},
		// 2 * (100000*2 + 200000*.1) + 1.5 * 1000*10
		"openai long context": {"codex", "gpt-6.2-sol", usage.Record{Detail: usage.Detail{
			InputTokens: 300_000, CacheReadTokens: 200_000, OutputTokens: 1000,
		}}, 455_000, [5]int64{100_000, 200_000, 0, 1000, 301_000}},
		// Twice that on the priority tier
		"openai long context, priority": {"codex", "gpt-6.2-sol", usage.Record{ResponseServiceTier: "priority", Detail: usage.Detail{
			InputTokens: 300_000, CacheReadTokens: 200_000, OutputTokens: 1000,
		}}, 910_000, [5]int64{100_000, 200_000, 0, 1000, 301_000}},
		// 2.5 * (300000*5 + 1000*30), no long-context rate on this tier
		"gpt-5.5 fast": {"codex", "gpt-5.5", usage.Record{EffectiveServiceTier: "fast", Detail: usage.Detail{
			InputTokens: 300_000, OutputTokens: 1000,
		}}, 3_825_000, [5]int64{300_000, 0, 0, 1000, 301_000}},
		// The total does not add up; the parts stay: 40*2 + 60*.1 + 10*10
		"codex total that does not add up": {"codex", "gpt-6.2-sol", usage.Record{Detail: usage.Detail{
			InputTokens: 100, CachedTokens: 60, CacheReadTokens: 60, OutputTokens: 10, ReasoningTokens: 4, TotalTokens: 999,
		}}, 186, [5]int64{40, 60, 0, 10, 110}},
		// 100*4 + 60*.2 + 10*20
		"claude total that does not add up": {"claude", "claude-opus-5-6", usage.Record{Detail: usage.Detail{
			InputTokens: 100, CacheReadTokens: 60, OutputTokens: 10, ReasoningTokens: 4, TotalTokens: 999,
		}}, 612, [5]int64{100, 60, 0, 10, 170}},
	} {
		c.rec.Latency = 1500 * time.Millisecond
		got := countTokens(c.provider, servedTier(c.provider, c.rec), c.model, c.rec)
		split := [5]int64{got.Input, got.CacheRead, got.CacheCreation, got.Output, got.Total}
		if got.CostMicros != c.want || split != c.split || got.Unpriced.Total() != 0 || got.DurationMS != 1500 {
			t.Errorf("%s: %+v, want %d %v", name, got, c.want, c.split)
		}
		if got.Input+got.CacheRead+got.CacheCreation+got.Output != got.Total || got.Reasoning > got.Output {
			t.Errorf("%s: the parts do not add up: %+v", name, got)
		}
	}
}

func TestModelNames(t *testing.T) {
	for model, input := range map[string]float64{
		"claude-opus-5-6[1m]": 4, "claude-haiku-4-5-20251001": 1, "gpt-5.4-2026-03-05": 2.5, "GPT-6.1-Sol": 2,
		"claude-opus-4-20250514": 15, "claude-sonnet-4-5-20250929[1m]": 3,
		"claude-opus-5-7": 0, "gpt-6.3-sol": 0, "gpt-6-luna-decisions": 0, "claude-opus": 0, "": 0,
	} {
		if p, ok := priceOf(model); p.input != input || ok != (input > 0) {
			t.Errorf("%q: %+v %v, want %v", model, p, ok, input)
		}
	}
	got := countTokens("codex", "", "gpt-7", usage.Record{Detail: usage.Detail{InputTokens: 100, CacheReadTokens: 60, OutputTokens: 5}})
	if got.CostMicros != 0 || got.Unpriced != (store.TokenSplit{Input: 40, CacheRead: 60, Output: 5}) {
		t.Fatalf("unknown model: %+v", got)
	}
}

func TestPlanPrices(t *testing.T) {
	for _, c := range []struct {
		provider, plan string
		want           float64
	}{
		{"claude", "pro", 20}, {"claude", "max", 100}, {"claude", "plan_max5", 100}, {"claude", "max20", 200},
		{"codex", "plus", 20}, {"codex", "pro-lite", 100}, {"codex", "pro", 200},
		{"claude", "team", 0}, {"claude", "plus", 0}, {"codex", "go", 0}, {"codex", "business", 0}, {"codex", "", 0},
	} {
		if got := planPrice(c.provider, c.plan); (got == nil) != (c.want == 0) || got != nil && *got != c.want {
			t.Errorf("%s %q: %v, want %v", c.provider, c.plan, got, c.want)
		}
	}
}
