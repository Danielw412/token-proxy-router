package executor

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	tprstream "github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/stream"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// TestTPRClaudeLaneKeepsContinuity checks that a reply which may use the lane links
// the next turn to it, as upstream does. Without a session ID, upstream finds the
// previous turn by a hash over the whole reply, so the deltas must not bypass it.
func TestTPRClaudeLaneKeepsContinuity(t *testing.T) {
	const first = `{"role":"user","content":"Suggest a name."}`
	const second = first + `,{"role":"assistant","content":"Alpha Beta Gamma"},{"role":"user","content":"Explain it."}`
	delta := func(text string) string {
		return "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + text + "\"}}\n\n"
	}

	for _, tc := range []struct {
		name       string
		sessionID  string
		wantDirect bool
	}{
		{name: "without a session"},
		{name: "with a session", sessionID: "chat-1", wantDirect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helps.ResetClaudeDiagnosticsForTest()
			t.Cleanup(helps.ResetClaudeDiagnosticsForTest)
			auth := directClaudeOAuthAuth()
			auth.ID = "oauth-lane-" + uuid.NewString()
			auth.Attributes["base_url"] = "https://api.anthropic.com"
			client := NewClaudeExecutor(&config.Config{})

			turn := func(id, messages string) (sent []byte, direct int) {
				t.Helper()
				whole := buildClaudeIssue9452SSEResponse("msg_"+id, "Alpha", "end_turn")
				sse := strings.Replace(whole, delta("Alpha"), delta("Alpha")+delta(" Beta")+delta(" Gamma"), 1)
				if sse == whole {
					t.Fatal("the mock reply has no delta to extend")
				}
				ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", http.RoundTripper(roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					var err error
					if sent, err = io.ReadAll(r.Body); err != nil {
						return nil, err
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Request:    r,
						Body:       io.NopCloser(strings.NewReader(sse)),
						Header:     http.Header{"Content-Type": {"text/event-stream"}, "Request-Id": {"req_" + id}},
					}, nil
				})))

				// The stages after the executor, in miniature.
				var out strings.Builder
				ctx, lane := tprstream.WithLane(ctx)
				data := make(chan []byte)
				lane.Carries(data)
				lane.Attach(data, func(frames []byte, count int, _ string) bool {
					direct += count
					out.Write(frames)
					return false
				})
				lane.Release()

				payload := []byte(`{"model":"claude-opus-5-6","max_tokens":64,"messages":[` + messages + `]}`)
				headers := http.Header{"User-Agent": {"custom-client/1.0"}}
				if tc.sessionID != "" {
					headers.Set("X-Session-Id", tc.sessionID)
				}
				req, opts := cliproxysession.Enrich(
					cliproxyexecutor.Request{Model: "claude-opus-5-6", Payload: payload},
					cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatClaude, OriginalRequest: payload, Headers: headers, Stream: true},
				)
				res, err := client.ExecuteStream(ctx, auth, req, opts)
				if err != nil {
					t.Fatalf("%s: %v", id, err)
				}
				for chunk := range res.Chunks {
					if chunk.Err != nil {
						t.Fatalf("%s: %v", id, chunk.Err)
					}
					lane.Passing(chunk.Payload)
					lane.Hold()
					out.Write(chunk.Payload)
					lane.Wrote(chunk.Payload)
					lane.Release()
					lane.Handled(chunk.Mark, false)
				}
				lane.Detach()
				if out.String() != sse {
					t.Errorf("%s: the client got\n%s\nwant\n%s", id, out.String(), sse)
				}
				return sent, direct
			}

			_, direct := turn("A1", first)
			if (direct > 0) != tc.wantDirect {
				t.Errorf("%d deltas used the lane, want any: %v", direct, tc.wantDirect)
			}
			sent, _ := turn("A2", second)
			if got := ojson.GetBytes(sent, "diagnostics.previous_message_id").String(); got != "msg_A1" {
				t.Errorf("previous_message_id = %q, want %q", got, "msg_A1")
			}
			if got := extractClaudeBillingTagValue(ojson.GetBytes(sent, "system.0.text").String(), "cc_prev_req"); got != "req_A1" {
				t.Errorf("cc_prev_req = %q, want %q", got, "req_A1")
			}
		})
	}
}
