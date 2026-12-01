package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/router/engine"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// The endpoints the panel's manual reset buttons use. Variables so tests can point
// them at a mock upstream.
var (
	CodexResetCreditsURL   = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits"
	CodexResetConsumeURL   = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits/consume"
	ClaudeResetStatusURL   = "https://api.anthropic.com/api/oauth/usage?cedar_ember=1&skip_spend=1"
	ClaudeOrganizationsURL = "https://api.anthropic.com/api/organizations"
)

const (
	// resetClaimTimeout bounds one claim, as Claude Code bounds its own.
	resetClaimTimeout  = 25 * time.Second
	claudeResetProgram = "cedar_ember"
)

var (
	claudeGrantIDRE = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)
	orgUUIDRE       = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// ResetOutcome is the provider's answer to spending a banked reset.
type ResetOutcome struct {
	// Spent is true when the provider confirmed the reset was used.
	Spent bool
	// Code is the provider's short result code, or a local one such as
	// "rate_limited" or "auth_error". It never carries upstream text.
	Code string
}

// ErrResetOutcomeUnknown means a spend was sent, or may have been, and no answer
// came back. A reset may have been used.
var ErrResetOutcomeUnknown = errors.New("the provider did not confirm the outcome")

// ResetHost is the optional part of Host that reads and spends banked resets.
type ResetHost interface {
	// ListResets reads the account's banked resets that still have uses left.
	ListResets(ctx context.Context, provider, id string) ([]engine.BankedReset, error)
	// UseReset spends one reset and, when it was spent, clears the account's
	// cooldown so routing can use it at once.
	UseReset(ctx context.Context, provider, id string, r engine.BankedReset) (ResetOutcome, error)
}

func (h *managerHost) ListResets(ctx context.Context, provider, id string) ([]engine.BankedReset, error) {
	auth, ok := h.mgr.GetByID(id)
	if !ok || auth == nil {
		return nil, errors.New("account is no longer in the proxy")
	}
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	switch provider {
	case engine.ProviderCodex:
		header := codexHeader(auth)
		header.Set("OpenAI-Beta", "codex-1")
		header.Set("Originator", "Codex Desktop")
		body, err := h.get(ctx, auth, CodexResetCreditsURL, header)
		if err != nil {
			return nil, err
		}
		return parseCodexResetCredits(body)
	case engine.ProviderClaude:
		body, err := h.get(ctx, auth, ClaudeResetStatusURL, claudeHeader())
		if err != nil {
			return nil, err
		}
		return parseClaudeResetGrants(body, time.Now())
	}
	return nil, fmt.Errorf("no banked resets for provider %q", provider)
}

func (h *managerHost) UseReset(ctx context.Context, provider, id string, r engine.BankedReset) (ResetOutcome, error) {
	auth, ok := h.mgr.GetByID(id)
	if !ok || auth == nil {
		return ResetOutcome{}, errors.New("account is no longer in the proxy")
	}
	var (
		out ResetOutcome
		err error
	)
	switch provider {
	case engine.ProviderCodex:
		out, err = h.useCodexReset(ctx, auth)
	case engine.ProviderClaude:
		out, err = h.useClaudeReset(ctx, auth, r.ID)
	default:
		return ResetOutcome{}, fmt.Errorf("no banked resets for provider %q", provider)
	}
	if err == nil && out.Spent {
		// The quota is fresh upstream; let the proxy use the account again.
		if _, _, errReset := h.mgr.ResetQuota(ctx, auth.ID); errReset != nil {
			log.WithField("provider", provider).Warnf("router: banked reset used, but the cooldown could not be cleared: %v", errReset)
		}
	}
	return out, err
}

func (h *managerHost) useCodexReset(ctx context.Context, auth *coreauth.Auth) (ResetOutcome, error) {
	payload, _ := json.Marshal(map[string]string{"redeem_request_id": randomUUID()})
	ctx, cancel := context.WithTimeout(ctx, resetClaimTimeout)
	defer cancel()
	status, body, err := h.send(ctx, auth, http.MethodPost, CodexResetConsumeURL, codexHeader(auth), payload)
	if out, settled := refusedByStatus(status); settled {
		return out, nil
	}
	if err != nil || status < 200 || status >= 300 {
		return ResetOutcome{}, ErrResetOutcomeUnknown
	}
	var resp struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &resp)
	switch resp.Code {
	case "reset", "already_redeemed":
		return ResetOutcome{Spent: true, Code: resp.Code}, nil
	}
	return ResetOutcome{}, ErrResetOutcomeUnknown
}

func (h *managerHost) useClaudeReset(ctx context.Context, auth *coreauth.Auth, grantID string) (ResetOutcome, error) {
	if !claudeGrantIDRE.MatchString(grantID) {
		return ResetOutcome{}, errors.New("the reset grant has an unexpected ID")
	}
	readCtx, cancelRead := context.WithTimeout(ctx, pollTimeout)
	raw, err := h.get(readCtx, auth, ClaudeProfileURL, claudeHeader())
	cancelRead()
	if err != nil {
		return ResetOutcome{}, fmt.Errorf("organization lookup failed: %w", err)
	}
	var profile struct {
		Organization struct {
			UUID string `json:"uuid"`
		} `json:"organization"`
	}
	if json.Unmarshal(raw, &profile) != nil || !orgUUIDRE.MatchString(profile.Organization.UUID) {
		return ResetOutcome{}, errors.New("organization lookup returned no organization")
	}
	payload, _ := json.Marshal(map[string]string{
		"program":    claudeResetProgram,
		"grant_id":   grantID,
		"request_id": randomUUID(),
	})
	url := ClaudeOrganizationsURL + "/" + strings.ToLower(profile.Organization.UUID) + "/reset_rate_limits"
	ctx, cancel := context.WithTimeout(ctx, resetClaimTimeout)
	defer cancel()
	status, body, err := h.send(ctx, auth, http.MethodPost, url, claudeHeader(), payload)
	if out, settled := refusedByStatus(status); settled {
		return out, nil
	}
	if err != nil || status < 200 || status >= 300 {
		return ResetOutcome{}, ErrResetOutcomeUnknown
	}
	var resp struct {
		Result string `json:"result"`
	}
	_ = json.Unmarshal(body, &resp)
	switch resp.Result {
	case "reset", "already_used":
		return ResetOutcome{Spent: true, Code: resp.Result}, nil
	case "not_limited", "cooldown", "ineligible", "unavailable":
		return ResetOutcome{Code: resp.Result}, nil
	}
	return ResetOutcome{}, ErrResetOutcomeUnknown
}

// refusedByStatus recognizes the HTTP refusals that prove nothing was spent.
func refusedByStatus(status int) (ResetOutcome, bool) {
	switch status {
	case http.StatusTooManyRequests:
		return ResetOutcome{Code: "rate_limited"}, true
	case http.StatusUnauthorized, http.StatusForbidden:
		return ResetOutcome{Code: "auth_error"}, true
	}
	return ResetOutcome{}, false
}

// send makes one call through the account's executor, which adds the credential.
// It returns the status and body whatever the status; the body is only parsed for
// known fields and never echoed.
func (h *managerHost) send(ctx context.Context, auth *coreauth.Auth, method, url string, header http.Header, payload []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, errors.New("could not build the request")
	}
	req.Header = header
	resp, err := h.mgr.HttpRequest(ctx, auth, req)
	if err != nil {
		return 0, nil, errors.New("request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUsageBody))
	if err != nil {
		return resp.StatusCode, nil, errors.New("could not read the response")
	}
	return resp.StatusCode, body, nil
}

func codexHeader(auth *coreauth.Auth) http.Header {
	header := http.Header{
		"Accept":       {"application/json"},
		"Content-Type": {"application/json"},
		"User-Agent":   {codexUserAgent},
	}
	if auth.Metadata != nil {
		if v, ok := auth.Metadata["account_id"].(string); ok && strings.TrimSpace(v) != "" {
			header.Set("Chatgpt-Account-Id", strings.TrimSpace(v))
		}
	}
	return header
}

func claudeHeader() http.Header {
	return http.Header{
		"Accept":         {"application/json"},
		"Content-Type":   {"application/json"},
		"User-Agent":     {claudeUserAgent},
		"Anthropic-Beta": {claudeOAuthBeta},
	}
}

// parseCodexResetCredits reads GET rate-limit-reset-credits. Only available
// credits for the Codex rate limits count.
func parseCodexResetCredits(body []byte) ([]engine.BankedReset, error) {
	var resp struct {
		Credits []struct {
			ID        string          `json:"id"`
			ResetType string          `json:"reset_type"`
			Status    string          `json:"status"`
			ExpiresAt json.RawMessage `json:"expires_at"`
		} `json:"credits"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, errors.New("reset credits response could not be read")
	}
	out := make([]engine.BankedReset, 0, len(resp.Credits))
	for _, c := range resp.Credits {
		if c.ResetType != "codex_rate_limits" || c.Status != "available" {
			continue
		}
		at, ok := parseRawInstant(c.ExpiresAt)
		if !ok {
			continue
		}
		out = append(out, engine.BankedReset{ID: c.ID, ExpiresAt: at})
	}
	return out, nil
}

// parseClaudeResetGrants reads the cedar_ember block of the usage endpoint. A
// grant that does not say it is usable is treated as not usable.
func parseClaudeResetGrants(body []byte, now time.Time) ([]engine.BankedReset, error) {
	var resp struct {
		Block *struct {
			Eligible      bool    `json:"eligible"`
			AtLimit       bool    `json:"at_limit"`
			CooldownUntil *string `json:"cooldown_until"`
			Grants        []struct {
				ID               string  `json:"id"`
				ResetsLeft       int     `json:"resets_left"`
				StartsAt         *string `json:"starts_at"`
				EndsAt           *string `json:"ends_at"`
				Paused           bool    `json:"paused"`
				UsableNow        *bool   `json:"usable_now"`
				UseRequiresLimit *bool   `json:"use_requires_limit"`
			} `json:"grants"`
		} `json:"cedar_ember"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Block == nil {
		return nil, errors.New("reset grants response could not be read")
	}
	b := resp.Block
	cooldown := time.Time{}
	if b.CooldownUntil != nil {
		cooldown, _ = parseInstant(*b.CooldownUntil)
	}
	out := make([]engine.BankedReset, 0, len(b.Grants))
	for _, g := range b.Grants {
		if g.ResetsLeft <= 0 || !claudeGrantIDRE.MatchString(g.ID) || g.EndsAt == nil {
			continue
		}
		ends, ok := parseInstant(*g.EndsAt)
		if !ok {
			continue
		}
		r := engine.BankedReset{ID: g.ID, ExpiresAt: ends}
		requiresLimit := g.UseRequiresLimit == nil || *g.UseRequiresLimit
		switch {
		case !b.Eligible:
			r.Blocker = "ineligible"
		case g.Paused:
			r.Blocker = "paused"
		case g.StartsAt != nil && startsLater(*g.StartsAt, now):
			r.Blocker = "not_started"
		case cooldown.After(now):
			r.Blocker = "cooldown"
		case requiresLimit && !b.AtLimit:
			r.Blocker = "not_limited"
		case g.UsableNow == nil || !*g.UsableNow:
			r.Blocker = "not_usable"
		}
		out = append(out, r)
	}
	return out, nil
}

func startsLater(raw string, now time.Time) bool {
	at, ok := parseInstant(raw)
	return ok && at.After(now)
}

// parseRawInstant reads an RFC 3339 string or Unix seconds.
func parseRawInstant(raw json.RawMessage) (time.Time, bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return parseInstant(text)
	}
	var secs float64
	if json.Unmarshal(raw, &secs) == nil && secs > 0 {
		if secs > 1e12 {
			secs /= 1000
		}
		return time.Unix(int64(secs), 0), true
	}
	return time.Time{}, false
}

func parseInstant(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}
