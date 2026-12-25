package claude

import "io"

// tprWriteDeltas writes whole plain deltas, which cannot change any of the state that
// ObserveChunk keeps except the newline count. TPR: see internal/tpr/stream.
func (s *claudeSSEStreamState) tprWriteDeltas(w io.Writer, frames []byte) {
	if s.lineBuf.Len() > 0 || len(s.eventData) > 0 || s.currentEvent != "" {
		s.ObserveChunk(frames)
	} else {
		s.trailingNewlines = 2
	}
	_, _ = w.Write(frames)
}
