package quota

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/store"
)

// TestSampleCacheMatchesTheDatabase asks for random spans while samples arrive, out
// of order too, and old ones are compacted. The cache must always answer what the
// database would.
func TestSampleCacheMatchesTheDatabase(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "tpr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := New(st, nil, nil)
	r := rand.New(rand.NewPCG(1, 1))
	at := now.Add(-33 * 24 * time.Hour)
	sample := func(id string, at time.Time) store.SampleRecord {
		return store.SampleRecord{Provider: "codex", Account: id, Sample: store.Sample{At: at, Source: "response",
			Short: &store.WindowSample{Remaining: float64(r.IntN(100)), ResetAt: at.Add(time.Hour)}}}
	}
	extended := 0
	for step := range 400 {
		at = at.Add(time.Duration(r.IntN(3600)) * time.Second)
		var batch []store.SampleRecord
		for i := range r.IntN(4) {
			batch = append(batch, sample(fmt.Sprint("a", i), at.Add(time.Duration(r.IntN(1000))*time.Microsecond)))
		}
		if r.IntN(40) == 0 { // an old reading, or a known one again
			batch = append(batch, sample("a0", at.Add(-time.Duration(r.IntN(3))*time.Hour)))
		}
		if err = st.AppendSamples(batch); err != nil {
			t.Fatal(err)
		}
		if r.IntN(60) == 0 {
			if err = st.ApplyRetention(at); err != nil {
				t.Fatal(err)
			}
		}
		ids := []string{"a0", "a1", "a2", "missing"}[:1+r.IntN(4)]
		if r.IntN(3) > 0 {
			ids = []string{"a0", "a1", "a2", "missing"}
		}
		from := at.Add(-[]time.Duration{27 * time.Hour, 27 * time.Hour, time.Hour, 7 * 24 * time.Hour, 32 * 24 * time.Hour}[r.IntN(5)])
		if entry, ok := s.sampleCache["codex"]; ok && entry.gen != st.SamplesGeneration() && entry.rewrite == st.SamplesRewritten() && !from.Before(entry.from) {
			extended++
		}
		got, gotFirst, errGot := s.poolSamples("codex", ids, from, at)
		want, wantFirst, errWant := st.PoolSamples("codex", ids, from, at)
		if errGot != nil || errWant != nil {
			t.Fatal(errGot, errWant)
		}
		for _, id := range ids {
			if len(got[id]) != len(want[id]) || len(want[id]) > 0 && !reflect.DeepEqual(got[id], want[id]) {
				t.Fatalf("step %d, %s since %v:\n got %+v\nwant %+v", step, id, from, got[id], want[id])
			}
			if !gotFirst[id].Equal(wantFirst[id]) {
				t.Fatalf("step %d, %s: first sample %v, want %v", step, id, gotFirst[id], wantFirst[id])
			}
		}
	}
	if extended < 30 {
		t.Fatalf("only %d answers came from an extended entry", extended)
	}
}

// BenchmarkAlertPass is the forecast the alerts ask for every minute, right after a
// busy account got a new sample.
func BenchmarkAlertPass(b *testing.B) {
	st, err := store.Open(filepath.Join(b.TempDir(), "tpr.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	s := New(st, nil, nil)
	ids := []string{"a0", "a1", "a2", "a3", "a4", "a5"}
	at := now
	var batch []store.SampleRecord
	add := func(id string, at time.Time) {
		batch = append(batch, store.SampleRecord{Provider: "codex", Account: id, Sample: store.Sample{At: at, Source: "response", Plan: "plus",
			Short: &store.WindowSample{Remaining: 80, ResetAt: at.Add(time.Hour)}, Long: &store.WindowSample{Remaining: 60, ResetAt: at.Add(48 * time.Hour)}}})
	}
	for _, id := range ids {
		for m := 27 * 60; m > 0; m-- {
			add(id, at.Add(-time.Duration(m)*time.Minute))
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		at = at.Add(time.Minute)
		add("a0", at)
		if err = st.AppendSamples(batch); err != nil {
			b.Fatal(err)
		}
		batch = nil
		b.StartTimer()
		if _, _, err = s.poolSamples("codex", ids, at.Add(-27*time.Hour), at); err != nil {
			b.Fatal(err)
		}
	}
}
