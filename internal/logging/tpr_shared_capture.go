package logging

import "time"

// TPRRecordSharedRequest is RecordRequestRenderer for a body that nothing changes
// any more: it keeps the body itself instead of a copy.
func (c *DeferredAPICapture) TPRRecordSharedRequest(body []byte, build func(index int, capturedAt time.Time, capturedBody []byte, bodyEmpty, bodyTruncated bool) DeferredAPIRequestRenderer) (DeferredAPIRequest, int, bool) {
	if build == nil {
		return nil, 0, false
	}
	item, bytesUsed, _, ok := c.recordRequestItemFromSource(false, func(remaining int) ([]byte, bool, bool) {
		n := min(len(body), remaining)
		return body[:n:n], len(body) == 0, n < len(body)
	}, func(index int, capturedAt time.Time, capturedBody []byte, bodyEmpty, bodyTruncated bool) deferredAPIRequestItem {
		return deferredAPIRequestItem{renderer: build(index, capturedAt, capturedBody, bodyEmpty, bodyTruncated)}
	})
	return item.asCallback(), bytesUsed, ok
}
