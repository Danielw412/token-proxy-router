package router

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/home"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type benchHost struct{ Host }

const benchAccounts = 6

// benchRouter is a router with a realistic pool: several accounts with quota, and
// a day's worth of sessions and subagents.
func benchRouter(b *testing.B) (*Router, func(i int) pluginapi.SchedulerPickRequest) {
	return benchRouterAt(b, time.Now)
}

func benchRouterAt(b *testing.B, clock func() time.Time) (*Router, func(i int) pluginapi.SchedulerPickRequest) {
	b.Helper()
	b.Setenv(home.EnvHome, b.TempDir())
	r := NewWithClock(benchHost{}, clock)
	e := r.Pool(engine.ProviderCodex).Engine
	var roster []engine.HostAccount
	var cands []pluginapi.SchedulerAuthCandidate
	for i := range benchAccounts {
		id := fmt.Sprintf("codex-user%d@example.com-plus.json", i)
		roster = append(roster, engine.HostAccount{ID: id, AuthIndex: fmt.Sprint(i), Provider: "codex", Email: fmt.Sprintf("user%d@example.com", i)})
		cands = append(cands, pluginapi.SchedulerAuthCandidate{ID: id, Provider: "codex", Status: "active", Attributes: map[string]string{"plan": "plus"}})
	}
	e.ObserveAccounts(roster)
	for i, a := range roster {
		r.HandleUsage(context.Background(), benchUsage(a.ID, float64(10+i*7)))
	}
	request := func(i int) pluginapi.SchedulerPickRequest {
		id := fmt.Sprintf("0199a2c4-0000-7000-8000-%012d", i%2000)
		return pluginapi.SchedulerPickRequest{Model: "gpt-6-luna", Candidates: cands, Options: pluginapi.SchedulerOptions{
			Headers: http.Header{
				"Authorization": {"Bearer x"}, "Content-Type": {"application/json"}, "Accept": {"text/event-stream"},
				"User-Agent": {"codex_cli_rs/0.177.0"}, "Originator": {"codex_cli_rs"}, "Session_id": {id}, "Thread_id": {id},
				"X-Codex-Turn-Metadata": {`{"session_id":"` + id + `","thread_id":"` + id + `","turn_id":"0199a2c4-1111-7000-8000-000000000001","sandbox":"none"}`},
			},
			Metadata: map[string]any{"canonical_session_id": "codex:" + id},
		}}
	}
	for i := range 2000 {
		if _, handled, err := r.PickAuth(context.Background(), request(i)); !handled || err != nil {
			b.Fatal("warm-up pick was not handled", err)
		}
	}
	return r, request
}

func benchUsage(id string, used float64) usage.Record {
	return usage.Record{Provider: "codex", AuthID: id, Model: "gpt-6-luna", RequestedAt: time.Now(), ResponseHeaders: http.Header{
		"X-Codex-Primary-Used-Percent": {fmt.Sprint(used / 2)}, "X-Codex-Primary-Window-Minutes": {"300"}, "X-Codex-Primary-Reset-After-Seconds": {"3600"},
		"X-Codex-Secondary-Used-Percent": {fmt.Sprint(used)}, "X-Codex-Secondary-Window-Minutes": {"10080"}, "X-Codex-Secondary-Reset-After-Seconds": {"259200"},
		"Content-Type": {"text/event-stream"}, "Date": {"x"}, "Server": {"x"}, "X-Request-Id": {"x"},
	}}
}

// BenchmarkPick is one routing decision in a warm session.
func BenchmarkPick(b *testing.B) {
	r, request := benchRouter(b)
	reqs := make([]pluginapi.SchedulerPickRequest, 2000)
	for i := range reqs {
		reqs[i] = request(i)
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		_, _, _ = r.PickAuth(context.Background(), reqs[i%len(reqs)])
		i++
	}
}

// BenchmarkPickSettled is a pick once the minimum time between switches has passed,
// when every pick also checks whether another account has become clearly better.
func BenchmarkPickSettled(b *testing.B) {
	var later atomic.Int64
	r, request := benchRouterAt(b, func() time.Time { return time.Now().Add(time.Duration(later.Load())) })
	later.Store(int64(25 * time.Minute))
	reqs := make([]pluginapi.SchedulerPickRequest, 2000)
	for i := range reqs {
		reqs[i] = request(i)
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		_, _, _ = r.PickAuth(context.Background(), reqs[i%len(reqs)])
		i++
	}
}

func BenchmarkPickParallel(b *testing.B) {
	r, request := benchRouter(b)
	reqs := make([]pluginapi.SchedulerPickRequest, 2000)
	for i := range reqs {
		reqs[i] = request(i)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_, _, _ = r.PickAuth(context.Background(), reqs[i%len(reqs)])
			i++
		}
	})
}

// BenchmarkHandleUsage is the work after each finished request.
func BenchmarkHandleUsage(b *testing.B) {
	r, _ := benchRouter(b)
	rec := benchUsage("codex-user2@example.com-plus.json", 30)
	b.ReportAllocs()
	for b.Loop() {
		r.HandleUsage(context.Background(), rec)
	}
}

// BenchmarkFlush is one save of a changed state.
func BenchmarkFlush(b *testing.B) {
	r, _ := benchRouter(b)
	pool := r.Pool(engine.ProviderCodex)
	b.ReportAllocs()
	for b.Loop() {
		pool.Engine.MarkDirty()
		pool.Flush()
	}
}
