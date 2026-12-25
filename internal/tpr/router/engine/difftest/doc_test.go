// Package difftest proves that the engine still routes exactly as it did before
// it was optimized. It has no code of its own, only tests.
//
// The ref_*_test.go files are the engine of v1.0.17, copied as they were: slow but
// plain. The tests drive it and the real engine with the same long random
// sequences and compare every result, the saved state, the history and the panel's
// view. Settings are shared, because their format did not change.
//
// When a routing rule changes on purpose, make the same change in the ref files.
package difftest

import "github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"

type (
	Settings     = engine.Settings
	AccountLimit = engine.AccountLimit
)

const (
	RankAccountOrder  = engine.RankAccountOrder
	RankFiveHourReset = engine.RankFiveHourReset
	RankWeeklyReset   = engine.RankWeeklyReset
	RankMostRemaining = engine.RankMostRemaining
	FallbackStrict    = engine.FallbackStrict
	RoleOff           = engine.RoleOff
	RoleReserve       = engine.RoleReserve
)

var DefaultSettings = engine.DefaultSettings
