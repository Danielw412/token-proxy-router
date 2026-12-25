package executor

import (
	"bytes"
	"fmt"
	"sort"

	"github.com/MoeForge/moego/ojson"
	xxHash64 "github.com/pierrec/xxHash/xxHash64"
	sigcompat "github.com/router-for-me/CLIProxyAPI/v8/internal/signature"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody"
)

// tprSignaturesSettled reports that restoring commentary markers and sanitizing
// signatures would both leave doc as it is: no block carries a marker, no tool call
// carries another provider's fields, and every thinking block keeps its signature.
// False means yes or unknown.
func tprSignaturesSettled(doc *ojson.Doc, targetModel string, preserveEmpty bool) bool {
	return reqbody.SignaturesSettled(doc, func(signature string) bool {
		if sigcompat.IsCodexCommentarySignatureMarker(signature) {
			return false
		}
		if preserveEmpty {
			return true
		}
		decision := sigcompat.DecideSignatureCompatibilityForModel(sigcompat.SignatureProviderClaude, targetModel, signature, sigcompat.SignatureBlockKindClaudeThinking)
		return decision.Action == sigcompat.SignatureActionPreserve &&
			(decision.NormalizedSignature == "" || decision.NormalizedSignature == signature)
	})
}

// tprMessagesCheckingDuplicate returns doc's messages and whether the key repeats.
func tprMessagesCheckingDuplicate(doc *ojson.Doc) (ojson.Result, bool) {
	if reqbody.UniqueMessages(doc) {
		return doc.Get("messages"), false
	}
	return sigcompat.ExtractObjectFieldCheckingDuplicate(doc.Get("@this"), "messages")
}

// tprMayHoldCommentary reports whether RestoreCodexCommentaryMarkersDoc may find a
// marker in doc.
func tprMayHoldCommentary(doc *ojson.Doc) bool {
	return reqbody.AnySignature(doc, sigcompat.IsCodexCommentarySignatureMarker)
}

// tprSignAnthropicMessagesBody is signAnthropicMessagesBody for body, the text of
// doc. When doc is known to be valid, body is not validated again, and the hash
// reads the parts of the normalized text where they are instead of from a copy.
func tprSignAnthropicMessagesBody(doc *ojson.Doc, body []byte) ([]byte, error) {
	digits, ok := claudeBillingCCHDigitsOffset(body)
	if !ok {
		return body, nil
	}
	if !reqbody.Sound(doc) {
		return signAnthropicMessagesBody(body)
	}
	signed := bytes.Clone(body)
	copy(signed[digits:digits+claudeCCHLength], claudeCCHZero)
	sum, ok := tprHashClaudeCCHInput(signed)
	if !ok {
		return signAnthropicMessagesBody(body)
	}
	copy(signed[digits:digits+claudeCCHLength], fmt.Sprintf("%05x", sum&0xFFFFF))
	return signed, nil
}

// tprHashClaudeCCHInput hashes what normalizeClaudeCCHInput returns for body, which
// must be valid JSON.
func tprHashClaudeCCHInput(body []byte) (uint64, bool) {
	scanner := claudeCCHJSONScanner{body: body}
	if scanner.parseValue(true) != nil {
		return 0, false
	}
	scanner.skipWhitespace()
	if scanner.pos != len(body) {
		return 0, false
	}
	sort.Slice(scanner.edits, func(i, j int) bool { return scanner.edits[i].start < scanner.edits[j].start })
	hasher := xxHash64.New(claudeCCHSeed)
	last := 0
	for _, edit := range scanner.edits {
		if edit.start < last || edit.end > len(body) {
			return 0, false
		}
		_, _ = hasher.Write(body[last:edit.start])
		last = edit.end
	}
	_, _ = hasher.Write(body[last:])
	return hasher.Sum64(), true
}
