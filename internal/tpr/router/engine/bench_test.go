package engine

import (
	"fmt"
	"testing"
	"time"
)

// BenchmarkSnapshot copies as many sessions and parent links as the engine keeps.
// Without links it is the longest time a save holds the lock.
func BenchmarkSnapshot(b *testing.B) {
	b.Run("sessions", func(b *testing.B) { benchSnapshot(b, 0) })
	b.Run("sessions+links", func(b *testing.B) { benchSnapshot(b, maxLinks) })
}

func benchSnapshot(b *testing.B, links int) {
	e := New(DefaultSettings(), nil, nil)
	now := time.Now()
	for i := range maxFamilies {
		e.st.Families[fmt.Sprintf("codex:0199a2c4-0000-7000-8000-%012d", i)] = &Binding{Account: "codex-a@example.com.json", BoundAt: now, LastSeen: now, Requests: 1}
	}
	for i := range links {
		e.st.Links[fmt.Sprintf("codex:0199a2c4-1111-7000-8000-%012d", i)] = Link{Parent: "codex:0199a2c4-0000-7000-8000-000000000001", Seen: now}
	}
	b.ReportAllocs()
	for b.Loop() {
		e.snapshot(true)
	}
}
