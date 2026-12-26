package util

// TPR: in-place byte writes in TPR files, reviewed for TestInPlaceByteWritesAreReviewed.
// Kept out of upstream's map so that upstream's additions merge cleanly.
func init() {
	reviewedInPlaceByteWrites["internal/runtime/executor/helps/tpr_ojson_body.go"] = reviewedInPlaceByteWrite{1, "Read copies serialized document chunks into the caller's buffer; no JSON result aliases it"}
	reviewedInPlaceByteWrites["internal/runtime/executor/tpr_claude_request.go"] = reviewedInPlaceByteWrite{2, "writes the cch digits into a bytes.Clone of the body made just above; no JSON result aliases the clone"}
}
