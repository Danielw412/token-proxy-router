package signature

import (
	"fmt"
	"strings"

	"github.com/MoeForge/moego/base64"
)

// tprInspectGPTEnvelope is the rest of InspectGPTReasoningSignature for a native
// part that starts with gAAAA, which decodes to version 0x80. It reads the
// signature once and copies nothing. It reports false when the original code has to
// find out what is wrong with it, or whether it is padded.
func tprInspectGPTEnvelope(native, routerSuffix string) (*GPTReasoningSignatureInfo, error, bool) {
	// The decoder skips line breaks, which the original rejects.
	if strings.IndexByte(native, '\n') >= 0 || strings.IndexByte(native, '\r') >= 0 {
		return nil, nil, false
	}
	n, err := base64.RawURLEncoding.ValidateString(native)
	if err != nil || n < 73 {
		return nil, nil, false
	}
	ciphertextLen := n - 1 - 8 - 16 - 32
	if ciphertextLen%16 != 0 {
		return nil, fmt.Errorf("invalid GPT reasoning signature: ciphertext length %d is not a positive AES block multiple", ciphertextLen), true
	}
	return &GPTReasoningSignatureInfo{DecodedLen: n, CiphertextLen: ciphertextLen, RouterSuffix: routerSuffix}, nil, true
}
