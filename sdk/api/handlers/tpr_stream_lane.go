package handlers

import (
	"context"
	"fmt"
	"runtime/debug"

	"github.com/gin-gonic/gin"
	tprstream "github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/stream"
	log "github.com/sirupsen/logrus"
)

// TPR: this file connects a streamed reply to internal/tpr/stream, which lets the
// executor write plain deltas straight to the client. See docs/upstream-sync.md.

const tprStreamLaneKey = "tpr_stream_lane"

// tprStreamLane starts a lane for a reply that a Responses or Messages client may get
// without translation. Home streams pass through a stage of their own.
func (h *BaseAPIHandler) tprStreamLane(ctx context.Context, responseProtocol string) (context.Context, *tprstream.Lane) {
	if ctx == nil || (responseProtocol != "openai-response" && responseProtocol != "claude") || h.AuthManager.HomeEnabled() {
		return ctx, nil
	}
	return tprstream.WithLane(ctx)
}

// tprPublishStreamLane lets ForwardStream find the lane by the channel it reads.
func tprPublishStreamLane(ctx context.Context, lane *tprstream.Lane, data <-chan []byte) {
	if lane == nil {
		return
	}
	if c, ok := ctx.Value("gin").(*gin.Context); ok && c != nil {
		lane.Carries(data)
		c.Set(tprStreamLaneKey, lane)
	}
}

// tprAttachStreamLane opens the reply's lane, if it has one. handleChunk writes a
// chunk as the normal path does and reports whether the reply is over.
func tprAttachStreamLane(c *gin.Context, cancel func(error), data <-chan []byte, opts StreamForwardOptions, writeChunk *func([]byte), handleChunk func(chunk []byte, ok bool) bool) *tprstream.Lane {
	value, _ := c.Get(tprStreamLaneKey)
	lane, _ := value.(*tprstream.Lane)
	return lane.Attach(data, func(frames []byte, count int, last string) (stop bool) {
		// This runs on the executor's goroutine, where Gin does not recover panics.
		defer func() {
			if r := recover(); r != nil {
				log.Errorf("stream: recovered from panic while writing to the client: %v\n%s", r, debug.Stack())
				cancel(fmt.Errorf("could not write to the client"))
				stop = true
			}
		}()
		if opts.WriteDeltas != nil {
			normal := *writeChunk
			defer func() { *writeChunk = normal }()
			*writeChunk = func(chunk []byte) { opts.WriteDeltas(chunk, count, last) }
		}
		return handleChunk(frames, true)
	})
}

// tprHolding reports whether the validator keeps part of an event until more arrives.
func (s *sseJSONValidationState) tprHolding() bool {
	return s != nil && (len(s.pending) > 0 || s.pendingErr != nil || s.prevEndsWithCR)
}
