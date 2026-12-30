package openai

import "io"

// tprWriteDeltas writes count whole plain deltas, the last of type last. They cannot
// change any of the framer's state except the frame count and the last event's name.
// Once the framer has dropped a numbered event it renumbers the rest, deltas too.
// TPR: see internal/tpr/stream.
func (f *responsesSSEFramer) tprWriteDeltas(w io.Writer, frames []byte, count int, last string) {
	if len(f.pending) > 0 || len(f.nextFramePrefix) > 0 || len(f.nextFieldSuffix) > 0 || len(f.syntheticBreaks) > 0 || f.terminalEvent != "" || f.writeErr != nil || f.droppedSeq > 0 {
		f.WriteChunk(w, frames)
		return
	}
	f.dataFrames += count
	f.lastEvent = last
	f.writeErr = writeResponsesSSEChunk(w, frames)
}
