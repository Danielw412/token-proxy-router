package quota

import (
	"math"
	"regexp"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/store"
)

// API list prices in USD per million tokens, read on 2026-12-26 from
//
//	https://platform.claude.com/docs/en/about-claude/pricing
//	https://developers.openai.com/api/docs/pricing
//
// A subscription is not billed at these prices. They compare the work of
// different models, and show what the same work costs on the API.
const pricesAsOf = "2026-12-26"

type modelPrice struct {
	// write is the shorter cache lifetime (Claude 5 minutes, OpenAI 30 minutes)
	// and writeLong the longer one (1 hour, 12 hours).
	input, read, write, writeLong, output float64
	// fast multiplies everything on the fast tier. Zero: the model has none.
	fast float64
	long longContext
}

// longContext applies to a whole request whose prompt, cached tokens included,
// is larger than over.
type longContext struct {
	over          int64
	input, output float64
	notFast       bool // the fast tier has no long-context rate
}

var (
	noLong    = longContext{}
	gptLong   = longContext{over: 272_000, input: 2, output: 1.5}
	gpt5Long  = longContext{over: 272_000, input: 2, output: 1.5, notFast: true}
	haikuLong = longContext{over: 100_000, input: 5, output: 5}
)

// Models before gpt-5.6 have no separate cache write price: a write is input.
var modelPrices = map[string]modelPrice{
	"claude-fable-5-2":  {8, .2, 10, 16, 40, 2, noLong},
	"claude-mythos-5-2": {8, .2, 10, 16, 40, 2, noLong},
	"claude-fable-5-1":  {10, .25, 12.5, 20, 50, 0, noLong},
	"claude-mythos-5-1": {10, .25, 12.5, 20, 50, 0, noLong},
	"claude-fable-5":    {10, 1, 12.5, 20, 50, 0, noLong},
	"claude-mythos-5":   {10, 1, 12.5, 20, 50, 0, noLong},
	"claude-opus-5-6":   {4, .2, 5, 8, 20, 2, noLong},
	"claude-opus-5-5":   {4, .2, 5, 8, 20, 2, noLong},
	"claude-opus-5":     {5, .5, 6.25, 10, 25, 2, noLong},
	"claude-opus-4-8":   {5, .5, 6.25, 10, 25, 0, noLong},
	"claude-opus-4-7":   {5, .5, 6.25, 10, 25, 0, noLong},
	"claude-opus-4-6":   {5, .5, 6.25, 10, 25, 0, noLong},
	"claude-opus-4-5":   {5, .5, 6.25, 10, 25, 0, noLong},
	"claude-opus-4-1":   {15, 1.5, 18.75, 30, 75, 0, noLong},
	"claude-opus-4":     {15, 1.5, 18.75, 30, 75, 0, noLong},
	"claude-sonnet-5-6": {2, .1, 2.5, 4, 10, 0, noLong},
	"claude-sonnet-5-5": {2, .1, 2.5, 4, 10, 0, noLong},
	"claude-sonnet-5":   {2, .2, 2.5, 4, 10, 0, noLong},
	"claude-sonnet-4-6": {3, .3, 3.75, 6, 15, 0, noLong},
	"claude-sonnet-4-5": {3, .3, 3.75, 6, 15, 0, noLong},
	"claude-sonnet-4":   {3, .3, 3.75, 6, 15, 0, noLong},
	"claude-haiku-5-5":  {.1, .01, .125, .2, .5, 0, haikuLong},
	"claude-haiku-4-5":  {1, .1, 1.25, 2, 5, 0, noLong},

	"gpt-6.3-astra": {8, .4, 10, 20, 40, 2, gptLong},
	"gpt-6.2-astra": {8, .4, 10, 20, 40, 2, gptLong},
	"gpt-6-astra":   {10, 1, 12.5, 25, 50, 2, gptLong},
	"gpt-6.2-sol":   {2, .1, 2.5, 5, 10, 2, gptLong},
	"gpt-6.1-sol":   {2, .1, 2.5, 5, 10, 2, gptLong},
	"gpt-6-sol":     {2, .2, 2.5, 5, 10, 2, gptLong},
	"gpt-6.1-terra": {1, .05, 1.25, 2.5, 5, 2, gptLong},
	"gpt-6-luna":    {.1, .01, .125, .25, .5, 2, gptLong},
	"gpt-5.6-sol":   {5, .5, 6.25, 12.5, 30, 2, gptLong},
	"gpt-5.6-terra": {2, .2, 2.5, 5, 12, 2, gptLong},
	"gpt-5.6-luna":  {.2, .02, .25, .5, 1.2, 2, gptLong},
	"gpt-5.5":       {5, .5, 5, 5, 30, 2.5, gpt5Long},
	"gpt-5.4":       {2.5, .25, 2.5, 2.5, 15, 2, gpt5Long},
	"gpt-5.4-mini":  {.75, .075, .75, .75, 4.5, 2, noLong},
	"gpt-5.4-nano":  {.2, .02, .2, .2, 1.25, 0, noLong},
	"gpt-5.3-codex": {1.75, .175, 1.75, 1.75, 14, 2, noLong},
	"gpt-5.2":       {1.75, .175, 1.75, 1.75, 14, 2, noLong},
	"gpt-5.1":       {1.25, .125, 1.25, 1.25, 10, 2, noLong},
}

var modelDate = regexp.MustCompile(`-(\d{8}|\d{4}-\d{2}-\d{2})$`)

// priceOf never guesses: only a date or [1m] suffix is ignored.
func priceOf(model string) (modelPrice, bool) {
	model = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(model)), "[1m]")
	p, ok := modelPrices[modelDate.ReplaceAllString(model, "")]
	return p, ok
}

// costMicros is the price in millionths of a dollar. Without a known prompt size,
// as for several requests added up, pass 0 to get the short-context rate.
func (p modelPrice) costMicros(provider, tier string, t store.TokenSplit, prompt int64) int64 {
	in, out := 1.0, 1.0
	// Claude's fast mode and OpenAI's priority tier. Claude also has a priority
	// tier, which is a commitment and not a price per token.
	fast := p.fast > 0 && (tier == "fast" || tier == "priority" && provider == engine.ProviderCodex)
	if fast {
		in, out = p.fast, p.fast
	}
	if p.long.over > 0 && prompt > p.long.over && !(fast && p.long.notFast) {
		in *= p.long.input
		out *= p.long.output
	}
	cost := in*(float64(t.Input)*p.input+float64(t.CacheRead)*p.read+
		float64(t.CacheWrite)*p.write+float64(t.CacheWriteLong)*p.writeLong) +
		out*float64(t.Output)*p.output
	return int64(math.Round(cost))
}

// planKey gives the spellings of one plan one name, so its accounts are measured
// together. Plans that only have the same size stay apart.
func planKey(plan string) string {
	plan = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(plan)), "plan_")
	switch plan {
	case "max":
		return "max5"
	case "pro-lite", "pro_lite":
		return "prolite"
	}
	return plan
}

// planPrice is the plan's list price in USD per month, or nil when it has none.
func planPrice(provider, plan string) *float64 {
	prices := map[string]float64{"plus": 20, "prolite": 100, "pro": 200}
	if provider == engine.ProviderClaude {
		prices = map[string]float64{"pro": 20, "max5": 100, "max20": 200}
	}
	if price, ok := prices[planKey(plan)]; ok {
		return &price
	}
	return nil
}
