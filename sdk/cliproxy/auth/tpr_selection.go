package auth

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// TPR: this file lets the native router choose an account from borrowed data.
//
// For a scheduler plugin, upstream copies every candidate, all headers and the
// metadata of each request. The native router only reads them, so tprPick lends it
// the request as it is and copies only the account that was chosen. A request the
// router passes on takes upstream's path, with every copy it makes.

// SchedulerBorrower is an optional interface of a SchedulerFront.
type SchedulerBorrower interface {
	// Borrows reports whether PickBorrowed wants the requests whose candidates all
	// belong to this provider.
	Borrows(provider string) bool
	// PickBorrowed decides like PickAuth, but a rejection always carries a code and a
	// reason. It must not change or keep anything in the request, whose candidates have
	// only an ID, a provider and a status. If it does not handle the request, next is
	// the scheduler to ask instead, or nil for upstream selection.
	PickBorrowed(ctx context.Context, req pluginapi.SchedulerPickRequest) (resp pluginapi.SchedulerPickResponse, handled bool, next PluginScheduler)
}

// tprPick asks a borrowing scheduler to choose among candidates. If it chose or
// rejected, done is true and the caller returns auth and err. Otherwise the caller
// goes on with next as the scheduler.
//
// The caller holds m.mu for reading. It is still held when done is false, and
// released when done is true and while the scheduler decides, which takes as long as
// the user has paused requests.
func (m *Manager) tprPick(ctx context.Context, scheduler PluginScheduler, provider string, providers []string, model string, opts cliproxyexecutor.Options, tried map[string]struct{}, candidates []*Auth) (auth *Auth, done bool, next PluginScheduler, err error) {
	borrower, ok := scheduler.(SchedulerBorrower)
	if !ok || len(candidates) == 0 {
		return nil, false, scheduler, nil
	}
	owner := strings.ToLower(strings.TrimSpace(candidates[0].Provider))
	for _, candidate := range candidates[1:] {
		if candidate.Provider != candidates[0].Provider && strings.ToLower(strings.TrimSpace(candidate.Provider)) != owner {
			return nil, false, scheduler, nil
		}
	}
	if !borrower.Borrows(owner) {
		return nil, false, scheduler, nil
	}
	if UnwrapWeightedRoundRobinSelector(m.selector) != nil {
		candidates = positiveWeightAuths(candidates)
	}
	available, errAvailable := m.availableAuthsForRouteModelForRequest(ctx, candidates, provider, model, time.Now(), true, opts.Headers)
	if errAvailable != nil {
		return nil, false, scheduler, nil // the caller finds and reports the same
	}
	req := pluginapi.SchedulerPickRequest{
		Model:      model,
		Stream:     opts.Stream,
		Options:    pluginapi.SchedulerOptions{Headers: opts.Headers, Metadata: opts.Metadata},
		Candidates: make([]pluginapi.SchedulerAuthCandidate, len(available)),
	}
	for i, candidate := range available {
		req.Candidates[i] = pluginapi.SchedulerAuthCandidate{ID: candidate.ID, Provider: owner, Status: string(candidate.Status)}
	}
	m.mu.RUnlock()
	resp, handled, next := borrower.PickBorrowed(ctx, req)
	if ctx != nil {
		err = ctx.Err()
	}
	if err == nil && handled && resp.Reject {
		err = wrapSchedulerRejectError(newSchedulerRejectionError(resp.RejectCode, resp.RejectReason, resp.RejectHTTPStatus, resp.RejectRetryAfterSeconds, resp.RejectBody))
	}
	if err != nil {
		m.warnLogAuthUnavailable(ctx, providers, model, opts, tried, err)
		return nil, true, nil, err
	}
	m.mu.RLock()
	if !handled {
		return nil, false, next, nil
	}
	selected := pickSchedulerAuthByID(available, resp.AuthID)
	if selected == nil {
		return nil, false, nil, nil
	}
	if current := m.auths[selected.ID]; current != nil {
		selected = current // replaced while the scheduler decided, such as by a token refresh
	}
	auth = selected.Clone()
	indexed := selected.indexAssigned
	m.mu.RUnlock()
	if !indexed {
		m.mu.Lock()
		if current := m.auths[auth.ID]; current != nil && !current.indexAssigned {
			current.EnsureIndex()
			auth = current.Clone()
		}
		m.mu.Unlock()
	}
	opts.Metadata[cliproxyexecutor.SelectionIDMetadataKey] = uuid.NewString()
	return auth, true, nil, nil
}

// tprMixedResult adds what pickNextMixedLegacy returns besides the account.
func (m *Manager) tprMixedResult(auth *Auth, err error) (*Auth, ProviderExecutor, string, error) {
	if err != nil {
		return nil, nil, "", err
	}
	providerKey := canonicalSchedulingProvider(executorKeyFromAuth(auth))
	executor, ok := m.Executor(providerKey)
	if !ok {
		return nil, nil, "", &Error{Code: "executor_not_found", Message: "executor not registered"}
	}
	return auth, executor, providerKey, nil
}
