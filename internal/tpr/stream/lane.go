// Package stream forwards the bulk of a streamed reply with as little work as
// possible.
//
// A reply normally passes through several goroutines, one per stage: the executor
// that reads the upstream, the auth manager, the API handler's validation and the
// loop that writes to the client. Every stage parses each event again and hands it on
// over a channel, so one event of a few tokens costs several goroutine switches. On a
// busy machine each switch is another chance to wait for a CPU.
//
// Nearly all events are plain deltas that no stage acts on (see deltaFrame). A Lane
// lets the goroutine that reads the upstream write those straight to the client, in
// one step. It does so only while every earlier event has left the normal path, so the
// order never changes. Every other event, and every stream that some stage must see in
// full, keeps using the normal path unchanged.
package stream

import (
	"context"
	"sync"
	"time"
)

// drainWait bounds how long the reader waits for earlier events to leave the normal
// path. It is a backstop: a stream that reaches it just stops using its lane.
const drainWait = 2 * time.Second

// Lane connects the two ends of one reply. All methods accept a nil Lane, which does
// nothing.
type Lane struct {
	data <-chan []byte
	wake chan struct{} // tells a waiting reader that something moved
	gone chan struct{} // closed when a direct write ended the reply

	// held is touched only by the client loop: whether it holds mu.
	held bool

	// mu guards the fields below and everything the client loop writes with.
	mu    sync.Mutex
	off   bool
	write func(frames []byte, count int, last string) (stop bool)
	owner uint64 // the current upstream attempt
	// sent and handled number the events on the normal path: sent as the reader puts
	// them on it, handled once the last stage before the client loop is done with them.
	sent, handled uint64
	// holding: that stage keeps part of an event until more arrives.
	holding bool
	// passed is the last payload handed to the client loop, written the last one it
	// has finished with. They identify payloads by their first byte.
	passed, written *byte
}

type laneKey struct{}

// WithLane starts a lane for one reply and returns the context that carries it to the
// executor.
func WithLane(ctx context.Context) (context.Context, *Lane) {
	l := &Lane{wake: make(chan struct{}, 1), gone: make(chan struct{})}
	return context.WithValue(ctx, laneKey{}, l), l
}

// FromContext returns the context's lane, or nil.
func FromContext(ctx context.Context) *Lane {
	if ctx == nil {
		return nil
	}
	l, _ := ctx.Value(laneKey{}).(*Lane)
	return l
}

func (l *Lane) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Off makes every event of the reply take the normal path, for a stage that has to
// see them all.
func (l *Lane) Off() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.off = true
	l.mu.Unlock()
	l.signal()
}

// OffIf is Off when cond holds.
func (l *Lane) OffIf(cond bool) {
	if cond {
		l.Off()
	}
}

// ---- The reader's end, in the executor ----

// claim makes the caller the only attempt whose events may use the lane. A retry
// claims it anew, which shuts out what is left of the attempt before.
func (l *Lane) claim() uint64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.owner++
	return l.owner
}

// Mark numbers an event the reader puts on the normal path. Empty payloads are
// dropped on the way and get no number.
func (l *Lane) Mark(payload []byte) uint64 {
	if l == nil || len(payload) == 0 {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent++
	return l.sent
}

// usable reports whether a direct write could work, now or once earlier events have
// left the normal path.
func (l *Lane) usable(owner uint64) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.off && l.write != nil && l.owner == owner
}

// send writes whole plain deltas to the client, after every earlier event. It
// reports false, having written nothing, when they must take the normal path.
func (l *Lane) send(ctx context.Context, owner uint64, frames []byte, count int, last string) bool {
	var timer *time.Timer
	for {
		l.mu.Lock()
		if l.off || l.write == nil || l.owner != owner {
			l.mu.Unlock()
			return false
		}
		drained := l.handled == l.sent
		if drained && !l.holding && l.written != nil && l.written == l.passed {
			stop := l.write(frames, count, last)
			if stop {
				l.off = true
				close(l.gone)
			}
			l.mu.Unlock()
			return true
		}
		// Waiting only makes sense while a stage still has something to finish.
		if drained && (l.holding || l.written == nil) {
			l.mu.Unlock()
			return false
		}
		l.mu.Unlock()
		if timer == nil {
			timer = time.NewTimer(drainWait)
			defer timer.Stop()
		}
		select {
		case <-l.wake:
		case <-ctx.Done():
			return false
		case <-timer.C:
			l.Off()
			return false
		}
	}
}

// ---- The last stage before the client loop, in the API handler ----

// Carries names the channel that takes the normal path's payloads to the client loop.
func (l *Lane) Carries(data <-chan []byte) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.data = data
	l.mu.Unlock()
}

// Passing notes a payload about to be handed to the client loop.
func (l *Lane) Passing(payload []byte) {
	if l == nil || len(payload) == 0 {
		return
	}
	l.mu.Lock()
	l.passed = &payload[0]
	l.mu.Unlock()
}

// Handled notes that this stage is done with the event Mark numbered, and whether it
// keeps part of it until more arrives.
func (l *Lane) Handled(mark uint64, holding bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if mark > l.handled {
		l.handled = mark
	}
	l.holding = holding
	l.mu.Unlock()
	l.signal()
}

// ---- The client loop ----

// Attach opens the lane for direct writes, made by calling write with whole plain
// deltas, how many there are and the last one's event type. write reports whether the
// reply is over. The client loop holds the lane from here on, except between Release
// and Hold. Attach returns nil if the loop reads from another channel than the lane's.
func (l *Lane) Attach(data <-chan []byte, write func(frames []byte, count int, last string) (stop bool)) *Lane {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	if l.off || l.data == nil || l.data != data {
		l.mu.Unlock()
		return nil
	}
	l.write = write
	l.held = true
	return l
}

// Release lets the reader write while the client loop waits.
func (l *Lane) Release() {
	if l != nil && l.held {
		l.held = false
		l.mu.Unlock()
		l.signal()
	}
}

// Hold keeps the reader out while the client loop writes.
func (l *Lane) Hold() {
	if l != nil && !l.held {
		l.mu.Lock()
		l.held = true
	}
}

// Wrote notes that the client loop has finished with a payload. It must hold the lane.
func (l *Lane) Wrote(payload []byte) {
	if l != nil && len(payload) > 0 {
		l.written = &payload[0]
	}
}

// Gone is closed when a direct write ended the reply, so the loop must return.
func (l *Lane) Gone() <-chan struct{} {
	if l == nil {
		return nil
	}
	return l.gone
}

// Detach ends direct writes. None is running or starts once it returns, so the
// response writer is safe to give back.
func (l *Lane) Detach() {
	if l == nil {
		return
	}
	l.Hold()
	l.write = nil
	l.off = true
	l.Release()
}
