package logging

import "time"

// TPRHeldRequestLimit is the largest body RecordHeldRequestRenderer is for. Bodies up
// to this size cannot reach MaxDeferredAPIRequestBodyBytes in one request, so none of
// them would have been cut off.
const TPRHeldRequestLimit = MaxDeferredAPIRequestBodyBytes / MaxDeferredAPIResponseAttempts

// RecordHeldRequestRenderer is RecordRequestRenderer for a body that the renderer
// holds without a copy of its own. It does not count towards the memory limit.
func (c *DeferredAPICapture) RecordHeldRequestRenderer(build func(index int, capturedAt time.Time) DeferredAPIRequestRenderer) (DeferredAPIRequest, int, bool) {
	item, bytesUsed, _, ok := c.recordRequestItemWithReplace(nil, false, func(index int, capturedAt time.Time, _ []byte, _, _ bool) deferredAPIRequestItem {
		return deferredAPIRequestItem{renderer: build(index, capturedAt)}
	})
	return item.asCallback(), bytesUsed, ok
}
