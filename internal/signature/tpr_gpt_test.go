package signature

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MoeForge/moego/base64"
)

// inspectGPTUpstream is InspectGPTReasoningSignature without TPR's shortcut, from
// the point where the shortcut stands.
func inspectGPTUpstream(native, routerSuffix string) (*GPTReasoningSignatureInfo, error) {
	if index, r, ok := firstInvalidGPTReasoningSignatureChar(native); ok {
		return nil, fmt.Errorf("invalid GPT reasoning signature: contains non-base64url character U+%04X at byte %d", r, index)
	}
	decoded, err := decodeGPTReasoningSignature(native)
	if err != nil {
		return nil, err
	}
	if len(decoded) < 73 {
		return nil, fmt.Errorf("invalid GPT reasoning signature: decoded payload too short")
	}
	if decoded[0] != 0x80 {
		return nil, fmt.Errorf("invalid GPT reasoning signature: expected version 0x80, got 0x%02x", decoded[0])
	}
	ciphertextLen := len(decoded) - 1 - 8 - 16 - 32
	if ciphertextLen <= 0 || ciphertextLen%16 != 0 {
		return nil, fmt.Errorf("invalid GPT reasoning signature: ciphertext length %d is not a positive AES block multiple", ciphertextLen)
	}
	return &GPTReasoningSignatureInfo{DecodedLen: len(decoded), CiphertextLen: ciphertextLen, RouterSuffix: routerSuffix}, nil
}

func checkGPTEnvelope(t *testing.T, native string) bool {
	t.Helper()
	if !strings.HasPrefix(native, "gAAAA") {
		return false
	}
	got, gotErr, ok := tprInspectGPTEnvelope(native, "sfx")
	if !ok {
		return false
	}
	want, wantErr := inspectGPTUpstream(native, "sfx")
	if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || (got == nil) != (want == nil) || got != nil && *got != *want {
		t.Fatalf("%q: got %+v, %v, want %+v, %v", native, got, gotErr, want, wantErr)
	}
	return true
}

func TestTPRInspectGPTEnvelope(t *testing.T) {
	envelope := func(n int) string {
		raw := make([]byte, n)
		raw[0] = 0x80
		for i := 9; i < n; i++ {
			raw[i] = byte(i * 7)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	for n := 9; n < 400; n++ {
		native := envelope(n)
		if used := checkGPTEnvelope(t, native); used != (n >= 73) {
			t.Fatalf("%d bytes: shortcut used = %v", n, used)
		}
		if n < 20 {
			continue
		}
		for _, broken := range []string{native + "=", native + "==", native + "A", native + "\n", native[:20] + "\n" + native[20:], native[:20] + "\r\n" + native[22:], native[:8] + "+" + native[9:], native[:8] + "é" + native[10:]} {
			checkGPTEnvelope(t, broken)
		}
	}
	if !checkGPTEnvelope(t, envelope(73+16*500)) {
		t.Fatal("a long signature takes the original path")
	}
}

func FuzzTPRInspectGPTEnvelope(f *testing.F) {
	f.Add(strings.Repeat("A", 95))
	f.Add(strings.Repeat("-_9z", 40) + "=")
	f.Fuzz(func(t *testing.T, tail string) { checkGPTEnvelope(t, "gAAAA"+tail) })
}
