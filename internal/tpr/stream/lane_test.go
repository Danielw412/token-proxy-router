package stream

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

// chunk is what the executor sends on the normal path.
type chunk struct {
	payload []byte
	mark    uint64
}

// pipeline is the server's streaming path in miniature: an executor that scans
// lines, the auth manager's stage, the API handler's stage and the client loop.
type pipeline struct {
	format  Format
	body    io.Reader
	perLine bool // send every line on its own, as the Codex executor does
	pause   func()
	ready   func() bool
	stopAt  int // end the reply after this many writes, as a lost client does

	out     bytes.Buffer
	log     bytes.Buffer
	direct  atomic.Int64 // direct writes
	normal  int          // events on the normal path
	attempt func(ctx context.Context, lane *Lane)
}

func (p *pipeline) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, lane := WithLane(ctx)
	first, second, data := make(chan chunk, 1), make(chan chunk), make(chan []byte)
	pause := p.pause
	if pause == nil {
		pause = func() {}
	}
	lane.Carries(data)
	if p.attempt != nil {
		p.attempt(ctx, lane)
	}

	go func() { // the executor
		defer close(first)
		reader := NewReader(ctx, p.body, p.format)
		reader.Start(p.ready, func(line []byte) { p.logLine(line) })
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(nil, 1<<20)
		var event []byte
		emit := func(payload []byte) bool {
			select {
			case first <- chunk{payload, lane.Mark(payload)}:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for scanner.Scan() {
			line := append(bytes.Clone(scanner.Bytes()), '\n')
			p.logLine(line)
			event = append(event, line...)
			if p.perLine || len(line) == 1 {
				if !emit(event) {
					return
				}
				event = nil
			}
		}
		if len(event) > 0 {
			emit(event)
		}
	}()
	go func() { // the auth manager
		defer close(second)
		for c := range first {
			pause()
			select {
			case second <- c:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { // the API handler
		defer close(data)
		defer lane.Off()
		var mark uint64
		for {
			lane.Handled(mark, false)
			c, ok := <-second
			if !ok {
				return
			}
			mark = c.mark
			pause()
			lane.Passing(c.payload)
			select {
			case data <- c.payload:
			case <-ctx.Done():
				return
			}
		}
	}()

	writes := 0
	write := func(b []byte) (stop bool) {
		p.out.Write(b)
		writes++
		if p.stopAt > 0 && writes >= p.stopAt {
			cancel()
			return true
		}
		return false
	}
	attached := lane.Attach(data, func(frames []byte, count int, last string) bool {
		p.direct.Add(1)
		if got := bytes.Count(frames, frameEnd); got != count {
			t.Errorf("%d events counted as %d", got, count)
		}
		if !strings.Contains(string(frames), "event: "+last+"\n") {
			t.Errorf("last event %q is not in %q", last, frames)
		}
		return write(frames)
	})
	defer attached.Detach()
	for {
		attached.Release()
		select {
		case <-attached.Gone():
			return
		case b, ok := <-data:
			attached.Hold()
			pause()
			if !ok {
				return
			}
			p.normal++
			if write(b) {
				return
			}
			attached.Wrote(b)
		}
	}
}

func (p *pipeline) logLine(line []byte) {
	if line = bytes.TrimSpace(line); len(line) > 0 {
		p.log.Write(line)
		p.log.WriteByte('\n')
	}
}

func randomStream(rng *rand.Rand, format Format, events int) string {
	var b strings.Builder
	for i := range events {
		delta := responsesDelta(text, fmt.Sprintf(`,"sequence_number":%d,"delta":"token %d \n é"`, i, i))
		if format == Messages {
			delta = messagesDelta(fmt.Sprintf(`{"type":"text_delta","text":"token %d \u00e9"}`, i))
		}
		switch rng.IntN(12) {
		case 0:
			fmt.Fprintf(&b, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"n\":%d}\n\n", i)
		case 1:
			fmt.Fprintf(&b, ": comment %d\n\n", i)
		case 2:
			fmt.Fprintf(&b, "data: {\"n\":%d}\n\n", i)
		case 3:
			b.WriteString(strings.Replace(delta, "\n\n", "\nid: 7\n\n", 1))
		case 4:
			b.WriteString("\n")
		default:
			b.WriteString(delta)
		}
	}
	return b.String()
}

// TestOrderAndBytes sends random streams, cut into random reads, through the whole
// path. What the client gets must be exactly what the upstream sent.
func TestOrderAndBytes(t *testing.T) {
	var direct int64
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 1))
		format := Format(seed % 2)
		want := randomStream(rng, format, 5+rng.IntN(120))
		body := io.Reader(strings.NewReader(want))
		switch seed % 5 {
		case 1:
			body = iotest.OneByteReader(body)
		case 2:
			body = iotest.HalfReader(body)
		case 3:
			body = &randomReader{rng: rand.New(rand.NewPCG(seed, 2)), data: []byte(want)}
		case 4:
			body = iotest.DataErrReader(body)
		}
		p := &pipeline{format: format, body: body, perLine: seed%3 == 0}
		if seed%4 == 0 {
			p.pause = func() {
				if rand.IntN(8) == 0 {
					time.Sleep(time.Duration(rand.IntN(200)) * time.Microsecond)
				}
			}
		}
		p.run(t)
		if got := p.out.String(); got != want {
			t.Fatalf("seed %d: the client got\n%q\nwant\n%q", seed, got, want)
		}
		wantLog := strings.Join(strings.FieldsFunc(want, func(r rune) bool { return r == '\n' }), "\n") + "\n"
		if got := strings.ReplaceAll(p.log.String(), "\n\n", "\n"); got != wantLog {
			t.Fatalf("seed %d: the log has\n%q\nwant\n%q", seed, got, wantLog)
		}
		direct += p.direct.Load()
	}
	if direct < 1000 {
		t.Fatalf("only %d direct writes in all streams: the lane is hardly used", direct)
	}
}

type randomReader struct {
	rng  *rand.Rand
	data []byte
}

func (r *randomReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), len(r.data), 1+r.rng.IntN(300))
	copy(p, r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

func deltas(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(responsesDelta(text, fmt.Sprintf(`,"delta":"%d"`, i)))
	}
	return b.String()
}

func TestFirstDeltaTakesTheNormalPath(t *testing.T) {
	p := &pipeline{body: strings.NewReader(deltas(1))}
	p.run(t)
	if p.normal != 1 || p.direct.Load() != 0 {
		t.Fatalf("normal %d, direct %d", p.normal, p.direct.Load())
	}
}

func TestNotReadyKeepsTheNormalPath(t *testing.T) {
	want := deltas(20)
	p := &pipeline{body: strings.NewReader(want), ready: func() bool { return false }}
	p.run(t)
	if p.direct.Load() != 0 || p.out.String() != want {
		t.Fatalf("direct %d, got %q", p.direct.Load(), p.out.String())
	}
}

func TestOffKeepsTheNormalPath(t *testing.T) {
	want := deltas(20)
	p := &pipeline{body: strings.NewReader(want), attempt: func(_ context.Context, l *Lane) { l.OffIf(false); l.OffIf(true) }}
	p.run(t)
	if p.direct.Load() != 0 || p.out.String() != want {
		t.Fatalf("direct %d, got %q", p.direct.Load(), p.out.String())
	}
}

// A lost client ends the reply from inside a direct write.
func TestStopFromADirectWrite(t *testing.T) {
	for stopAt := 1; stopAt < 12; stopAt++ {
		p := &pipeline{body: iotest.OneByteReader(strings.NewReader(deltas(50))), stopAt: stopAt}
		done := make(chan struct{})
		go func() { defer close(done); p.run(t) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("stopping after write %d hung", stopAt)
		}
	}
}

// What is left of an abandoned attempt must not reach the client.
func TestOnlyTheCurrentAttemptWrites(t *testing.T) {
	ctx, lane := WithLane(context.Background())
	data := make(chan []byte)
	lane.Carries(data)
	old := NewReader(ctx, strings.NewReader(""), Responses)
	current := NewReader(ctx, strings.NewReader(""), Responses)
	var got []byte
	client := lane.Attach(data, func(frames []byte, _ int, _ string) bool { got = append(got, frames...); return false })
	first := []byte("x")
	lane.passed = &first[0]
	client.Wrote(first)
	client.Release()
	if lane.send(ctx, old.owner, []byte("old"), 1, "") || !lane.send(ctx, current.owner, []byte("new"), 1, "") {
		t.Fatal("the wrong attempt could write")
	}
	client.Detach()
	if lane.send(ctx, current.owner, []byte("late"), 1, "") || string(got) != "new" {
		t.Fatalf("got %q", got)
	}
}

func TestAttachNeedsTheSameChannel(t *testing.T) {
	_, lane := WithLane(context.Background())
	lane.Carries(make(chan []byte))
	if lane.Attach(make(chan []byte), nil) != nil {
		t.Fatal("attached to another reply's channel")
	}
}

func TestNilLane(t *testing.T) {
	var l *Lane
	l.Off()
	l.OffIf(true)
	l.Carries(nil)
	l.Passing([]byte("x"))
	l.Handled(1, true)
	l.Release()
	l.Hold()
	l.Wrote([]byte("x"))
	l.Detach()
	if l.Mark([]byte("x")) != 0 || l.Gone() != nil || l.Attach(nil, nil) != nil || l.usable(0) {
		t.Fatal("a nil lane did something")
	}
	want := deltas(3)
	r := NewReader(context.Background(), strings.NewReader(want), Responses)
	r.Start(nil, nil)
	if got, err := io.ReadAll(r); err != nil || string(got) != want {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestReadErrorIsKept(t *testing.T) {
	boom := errors.New("boom")
	ctx, lane := WithLane(context.Background())
	data := make(chan []byte)
	lane.Carries(data)
	client := lane.Attach(data, func([]byte, int, string) bool { return false })
	client.Release()
	defer client.Detach()
	half := deltas(2)[:150]
	r := NewReader(ctx, io.MultiReader(strings.NewReader(half), iotest.ErrReader(boom)), Responses)
	r.Start(nil, nil)
	got, err := io.ReadAll(r)
	if !errors.Is(err, boom) || string(got) != half {
		t.Fatalf("got %q, %v", got, err)
	}
}
