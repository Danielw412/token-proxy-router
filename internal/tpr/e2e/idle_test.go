package e2e

import (
	"fmt"
	"os"
	"runtime/pprof"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/store"
)

// TestIdleCost measures what a server costs with no requests, after a busy day: it
// has as many sessions and subagents as the router keeps, and a day of quota
// history. It only runs when asked, for a time such as 60s:
//
//	TPR_E2E_IDLE=60s go test ./internal/tpr/e2e/ -run TestIdleCost -v
//
// TPR_E2E_IDLE_PROFILE names a file for a CPU profile of the idle time alone.
// TPR_E2E_IDLE_EMPTY=1 leaves the state empty.
func TestIdleCost(t *testing.T) {
	d, err := time.ParseDuration(os.Getenv("TPR_E2E_IDLE"))
	if err != nil {
		t.Skip("set TPR_E2E_IDLE to a duration to run it")
	}
	bootTick = router.TickEvery // as in production
	s := boot(t)
	if os.Getenv("TPR_E2E_IDLE_EMPTY") == "" {
		fillState(t, s)
	}
	time.Sleep(20 * time.Second) // let the start-up work and the first save finish
	if path := os.Getenv("TPR_E2E_IDLE_PROFILE"); path != "" {
		f, errCreate := os.Create(path)
		if errCreate != nil {
			t.Fatal(errCreate)
		}
		defer func() { _ = f.Close() }()
		if err = pprof.StartCPUProfile(f); err != nil {
			t.Fatal(err)
		}
		defer pprof.StopCPUProfile()
	}
	cpu := processCPU()
	time.Sleep(d)
	cpu = processCPU() - cpu
	t.Logf("idle for %v: %v CPU, %.3f%% of a core", d, cpu, 100*cpu.Seconds()/d.Seconds())
}

func fillState(t *testing.T, s *server) {
	for provider, accounts := range map[string][]*account{"codex": {s.alice, s.bob, s.frank}, "claude": {s.carol, s.dave, s.erin}} {
		var cands []engine.Candidate
		var samples []store.SampleRecord
		now := time.Now()
		for _, a := range accounts {
			cands = append(cands, engine.Candidate{ID: a.file, Provider: provider})
			for at := now.Add(-26 * time.Hour); at.Before(now); at = at.Add(time.Minute) {
				samples = append(samples, store.SampleRecord{Provider: provider, Account: a.file, Sample: store.Sample{At: at, Source: "response", Plan: "plus",
					Short: &store.WindowSample{Remaining: 80, ResetAt: now.Add(time.Hour)}, Long: &store.WindowSample{Remaining: 60, ResetAt: now.Add(48 * time.Hour)}}})
			}
		}
		if err := store.Current().AppendSamples(samples); err != nil {
			t.Fatal(err)
		}
		for i := range 20000 {
			res := s.router.Pool(provider).Engine.Pick(engine.PickRequest{Candidates: cands, Headers: map[string][]string{
				"Session_id": {fmt.Sprintf("0199a2c4-0000-7000-8000-%012d", i/5)}, "Thread_id": {fmt.Sprintf("0199a2c4-1111-7000-8000-%012d", i)}}})
			if res.Reject {
				t.Fatalf("pick %d: %+v", i, res)
			}
		}
	}
}
