package engine

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SessionRef identifies the conversation a request belongs to and, for
// subagents and forks, the parent conversation whose account it should share.
type SessionRef struct {
	ID       string
	ParentID string
	Subagent bool
}

// ExtractSession is a header-first port of the proxy's session.ExtractSessionInfo
// (sdk/cliproxy/session/info.go). The scheduler receives request headers and
// metadata but not the body. Body-derived identities, including Claude Code's
// metadata.user_id, reach it as the canonical and parent session metadata the
// manager computes in session.Enrich before selection. IDs use the same
// "<kind>:<id>" form as the proxy's logs; session_test.go cross-checks the two
// implementations on header input.
func ExtractSession(headers map[string][]string, metadata map[string]any) (SessionRef, bool) {
	var h [sessionHeaderCount]foundHeader
	readSessionHeaders(headers, &h)

	// 1. Claude Code headers.
	if sid := h[hClaudeSession].value; sid != "" {
		agentID := h[hClaudeAgent].value
		parentAgentID := h[hClaudeParentAgent].value
		if agentID != "" && agentID != "main" {
			ref := SessionRef{ID: "claude:" + sid + ":agent:" + agentID, ParentID: "claude:" + sid, Subagent: true}
			if parentAgentID != "" && parentAgentID != "main" && parentAgentID != agentID {
				ref.ParentID = "claude:" + sid + ":agent:" + parentAgentID
			}
			return finalize(ref)
		}
		return finalize(SessionRef{ID: "claude:" + sid})
	}

	// 3. Codex / OpenAI CLI headers, including multi-agent v2 turn metadata.
	sid := h[hSession].value
	if sid == "" {
		sid = h[hSessionUnderscore].value
	}
	tid := h[hThread].value
	if tid == "" {
		tid = h[hThreadUnderscore].value
	}
	parentThread := h[hCodexParentThread].value
	turn := parseTurnMetadata(h[hTurnMetadata].value, sid, tid, parentThread)
	if sid == "" {
		sid = turn.id("session_id")
	}
	if tid == "" {
		tid = turn.id("thread_id")
	}
	if sid != "" || tid != "" {
		if parentThread == "" {
			parentThread = turn.id("parent_thread_id")
		}
		forkedFrom := turn.id("forked_from_thread_id")
		if forkedFrom == "" {
			forkedFrom = turn.id("forked_from_id")
		}
		agentName := ""
		if raw, ok := turn["agent_name"].(string); ok {
			raw = strings.TrimPrefix(raw, "/root/")
			raw = strings.TrimPrefix(raw, "/")
			raw = normalizeID(strings.TrimSpace(raw))
			if raw != "" && raw != "root" && raw != "main" {
				agentName = raw
			}
		}
		sub := h[hSubagent].value
		subagentSignal := sub != "" && !strings.EqualFold(sub, "false") && sub != "0"
		if kind, _ := turn["subagent_kind"].(string); kind == "thread_spawn" {
			subagentSignal = true
		}

		if forkedFrom != "" {
			forkID := tid
			if forkID == "" {
				forkID = sid
			}
			if forkID == forkedFrom && sid != "" && sid != forkedFrom {
				forkID = sid
			}
			return finalize(SessionRef{ID: "codex:" + forkID, ParentID: "codex:" + forkedFrom})
		}
		if subagentSignal || (tid != "" && sid != "" && tid != sid) || (parentThread != "" && parentThread != tid && parentThread != sid) {
			child := tid
			if child == "" {
				child = sid
			}
			parent := parentThread
			if parent == "" {
				parent = sid
			}
			if agentName != "" && sid != "" {
				ref := SessionRef{ID: "codex:" + sid + ":agent:" + agentName, Subagent: true}
				if parent != "" {
					ref.ParentID = "codex:" + parent
				}
				return finalize(ref)
			}
			ref := SessionRef{ID: "codex:" + child, Subagent: true}
			if parent != "" && parent != child {
				ref.ParentID = "codex:" + parent
			}
			return finalize(ref)
		}
		id := sid
		if id == "" {
			id = tid
		}
		ref := SessionRef{ID: "codex:" + id}
		if parentThread != "" && parentThread != id {
			ref.ParentID = "codex:" + parentThread
			ref.Subagent = true
		}
		return finalize(ref)
	}

	// 4. Antigravity CLI.
	if sid := h[hHTTPSession].value; sid != "" {
		parent := h[hParentSession].value
		if parent == "" {
			parent = h[hParent].value
		}
		return finalize(withParent("agy:", sid, parent))
	}
	// 5./6. Generic session headers, in the proxy's precedence order.
	for i := range genericSessions {
		g := &genericSessions[i]
		sid := h[g.header].value
		if sid == "" {
			continue
		}
		parent := ""
		for _, p := range g.parents {
			if parent = h[p].value; parent != "" {
				break
			}
		}
		return finalize(withParent(g.prefix, sid, parent))
	}

	if metadata != nil {
		// 7-11. Body-derived identity, already resolved by session.Enrich:
		// Claude Code metadata.user_id, prompt_cache_key, conversation IDs.
		if v, ok := metadata["canonical_session_id"].(string); ok {
			if id := normalizeID(v); id != "" {
				ref := SessionRef{ID: id}
				if p, ok := metadata["parent_session_id"].(string); ok {
					if parent := normalizeID(p); parent != "" && parent != id {
						ref.ParentID = parent
						ref.Subagent = true
					}
				}
				return finalize(ref)
			}
		}
		// 12. Long-lived downstream execution session (e.g. one Responses websocket).
		if v, ok := metadata["execution_session_id"].(string); ok {
			if id := normalizeID(v); id != "" {
				return finalize(SessionRef{ID: "execution:" + id})
			}
		}
		// 13. Identity derived from the conversation itself, for clients that
		// send no session identifier at all.
		if v, ok := metadata["derived_session_id"].(string); ok {
			if id := normalizeID(v); id != "" {
				return finalize(SessionRef{ID: "derived:" + id})
			}
		}
	}
	return SessionRef{}, false
}

func withParent(prefix, sid, parent string) SessionRef {
	ref := SessionRef{ID: prefix + sid}
	if parent != "" && parent != sid {
		ref.ParentID = prefix + parent
		ref.Subagent = true
	}
	return ref
}

func finalize(ref SessionRef) (SessionRef, bool) {
	if ref.ID == "" {
		return SessionRef{}, false
	}
	if ref.ParentID == ref.ID {
		ref.ParentID = ""
	}
	return ref, true
}

// The headers that can identify a session.
const (
	hClaudeSession = iota
	hClaudeAgent
	hClaudeParentAgent
	hSession
	hSessionUnderscore
	hThread
	hThreadUnderscore
	hTurnMetadata
	hCodexParentThread
	hSubagent
	hHTTPSession
	hGenericSession
	hAffinity
	hSlot
	hTask
	hConversation
	hGenericThread
	hClientRequest
	hParent
	hParentSession
	hParentAffinity
	hParentSlot
	hParentTask
	hParentConversation
	hParentThread
	sessionHeaderCount
)

var sessionHeaders = newHeaderNames(
	strings.NewReplacer("ſ", "s", "\u212a", "k").Replace, // the only other letters that fold to ASCII ones
	[]string{
		hClaudeSession:      "X-Claude-Code-Session-Id",
		hClaudeAgent:        "X-Claude-Code-Agent-Id",
		hClaudeParentAgent:  "X-Claude-Code-Parent-Agent-Id",
		hSession:            "Session-Id",
		hSessionUnderscore:  "Session_id",
		hThread:             "Thread-Id",
		hThreadUnderscore:   "Thread_id",
		hTurnMetadata:       "X-Codex-Turn-Metadata",
		hCodexParentThread:  "X-Codex-Parent-Thread-Id",
		hSubagent:           "X-Openai-Subagent",
		hHTTPSession:        "X-Http-Session-Id",
		hGenericSession:     "X-Session-ID",
		hAffinity:           "X-Session-Affinity",
		hSlot:               "X-Slot-Session-Id",
		hTask:               "X-Task-ID",
		hConversation:       "X-Conversation-Id",
		hGenericThread:      "X-Thread-Id",
		hClientRequest:      "X-Client-Request-Id",
		hParent:             "X-Parent-ID",
		hParentSession:      "X-Parent-Session-ID",
		hParentAffinity:     "X-Parent-Session-Affinity",
		hParentSlot:         "X-Parent-Slot-Session-Id",
		hParentTask:         "X-Parent-Task-ID",
		hParentConversation: "X-Parent-Conversation-Id",
		hParentThread:       "X-Parent-Thread-Id",
	})

var genericSessions = []struct {
	header  int
	prefix  string
	parents []int
}{
	{hGenericSession, "header:", []int{hParentSession, hParent}},
	{hAffinity, "affinity:", []int{hParentAffinity, hParentSession, hParent}},
	{hSlot, "slot:", []int{hParentSlot, hParentSession, hParent}},
	{hTask, "task:", []int{hParentTask, hParent}},
	{hConversation, "conv:", []int{hParentConversation, hParent}},
	{hGenericThread, "thread:", []int{hParentThread, hParent}},
	{hClientRequest, "clientreq:", []int{hParentSession, hParent}},
}

// readSessionHeaders collects the session headers: the turn metadata as it is, and
// the first valid ID of every other one.
func readSessionHeaders(headers map[string][]string, found *[sessionHeaderCount]foundHeader) {
	for name, values := range headers {
		i := sessionHeaders.find(name)
		if i < 0 {
			continue
		}
		value := ""
		if i == hTurnMetadata {
			if len(values) > 0 {
				value = strings.TrimSpace(values[0])
			}
		} else {
			for _, v := range values {
				if value = normalizeID(v); value != "" {
					break
				}
			}
		}
		if value != "" {
			found[i].put(name, value)
		}
	}
}

type turnMetadata map[string]any

// parseTurnMetadata decodes Codex's turn metadata if it can say anything the
// headers did not. A main agent's metadata names only the session and the thread,
// which its headers carry too, so most requests skip the decoding.
func parseTurnMetadata(raw, sid, tid, parentThread string) turnMetadata {
	if raw == "" {
		return nil
	}
	has := func(name string) bool { return strings.Contains(raw, name) }
	needed := has("forked_from") || has("agent") || // agent_name, subagent_kind
		parentThread == "" && has("parent_thread_id") ||
		sid == "" && has("session_id") || tid == "" && has("thread_id") ||
		has(`\u`) // a name may be written with escapes
	if !needed {
		return nil
	}
	var turn turnMetadata
	_ = json.Unmarshal([]byte(raw), &turn)
	return turn
}

func (t turnMetadata) id(key string) string {
	v, _ := t[key].(string)
	return normalizeID(v)
}

// normalizeID mirrors the proxy's NormalizeExplicitID.
func normalizeID(raw string) string {
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c < ' ' || c == 0x7f {
			return ""
		} else if c >= utf8.RuneSelf {
			if strings.ContainsFunc(raw[i:], unicode.IsControl) {
				return ""
			}
			break
		}
	}
	raw = strings.TrimSpace(raw)
	if len(raw) > 256 {
		return ""
	}
	return raw
}
