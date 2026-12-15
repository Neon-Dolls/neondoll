package permissionrequest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Neon-Dolls/neondoll/Core/ActionPolicy"
	peer "github.com/Neon-Dolls/neondoll/Core/Peer"
	"github.com/google/uuid"
)

type Clock interface{ Now() time.Time }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

type Manager struct {
	store  Store
	policy actionpolicy.Policy
	clock  Clock
	mu     sync.Mutex
}

var _ Service = (*Manager)(nil)

func New(store Store, policy actionpolicy.Policy) *Manager {
	return NewWithClock(store, policy, realClock{})
}

func NewWithClock(store Store, policy actionpolicy.Policy, clock Clock) *Manager {
	return &Manager{store: store, policy: policy, clock: clock}
}

func (m *Manager) Create(ctx context.Context, input CreateRequest) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock.Now().UTC()
	if err := m.validateCreate(input, now); err != nil {
		return nil, err
	}
	value := &Request{
		ID: ID(uuid.NewString()), DollID: strings.TrimSpace(input.DollID), RecipientPeerID: strings.TrimSpace(input.RecipientPeerID),
		Origin: input.Origin, Action: strings.TrimSpace(input.Action), Question: strings.TrimSpace(input.Question),
		Capability: strings.TrimSpace(input.Capability), Operation: strings.TrimSpace(input.Operation),
		Arguments: append(json.RawMessage(nil), input.Arguments...), Status: StatusPending,
		CreatedAt: now, ExpiresAt: input.ExpiresAt.UTC(), Correlation: input.Correlation,
	}
	if hasExecutableAction(input) {
		value.ContinuationStatus = ContinuationWaiting
	}
	if err := m.store.CreatePermissionRequest(ctx, value); err != nil {
		return nil, err
	}
	return clone(value), nil
}

func hasExecutableAction(input CreateRequest) bool {
	return strings.TrimSpace(input.Action) != "" && strings.TrimSpace(input.Capability) != "" && strings.TrimSpace(input.Operation) != ""
}

func (m *Manager) ListReadyContinuations(ctx context.Context) ([]*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	values, err := m.store.ListReadyPermissionContinuations(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]*Request, len(values))
	for index := range values {
		result[index] = clone(values[index])
	}
	return result, nil
}

// HasUnresolvedIntention reports whether an intention is waiting on a Primary
// decision, continuation execution, or durable outcome handoff. It derives the
// wait state from the permission lifecycle rather than adding another
// authoritative state to the intention.
func (m *Manager) HasUnresolvedIntention(ctx context.Context, intentionID string, exclude ID) (bool, error) {
	if strings.TrimSpace(intentionID) == "" {
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.store.HasUnresolvedPermissionForIntention(ctx, intentionID, exclude)
}

func (m *Manager) ClaimContinuation(ctx context.Context, id ID) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed, err := m.store.ClaimPermissionContinuation(ctx, id, m.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	current, loadErr := m.store.LoadPermissionRequest(ctx, id)
	if loadErr != nil {
		return nil, loadErr
	}
	if !changed {
		return clone(current), ErrContinuationClaimed
	}
	return clone(current), nil
}

// ReleaseContinuation returns an approved, claimed continuation to the ready
// state when dispatch could not begin because no eligible Body was available.
// It does not apply after an external execution attempt has produced a result.
func (m *Manager) ReleaseContinuation(ctx context.Context, id ID) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed, err := m.store.ReleasePermissionContinuation(ctx, id, m.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	current, loadErr := m.store.LoadPermissionRequest(ctx, id)
	if loadErr != nil {
		return nil, loadErr
	}
	if !changed && current.ContinuationStatus != ContinuationReady {
		return nil, ErrInvalidTransition
	}
	return clone(current), nil
}

// CommitContinuationDispatch atomically spends the persisted approval and
// crosses the point after which external execution may have occurred.
func (m *Manager) CommitContinuationDispatch(ctx context.Context, id ID) (*peer.ApprovalConsumption, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	store, ok := m.store.(DispatchStore)
	if !ok {
		return nil, ErrInvalidTransition
	}
	return store.CommitPermissionContinuationDispatch(ctx, id, m.clock.Now().UTC())
}

func (m *Manager) CommitReusableContinuationDispatch(ctx context.Context, id ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	store, ok := m.store.(DispatchStore)
	if !ok {
		return ErrInvalidTransition
	}
	return store.CommitReusablePermissionContinuationDispatch(ctx, id, m.clock.Now().UTC())
}

func (m *Manager) CompleteContinuation(ctx context.Context, id ID, outcome ContinuationOutcome) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	encoded, err := json.Marshal(outcome)
	if err != nil {
		return nil, err
	}
	target := ContinuationFailed
	if outcome.Success {
		target = ContinuationSucceeded
	}
	changed, err := m.store.CompletePermissionContinuation(ctx, id, target, encoded, m.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	current, loadErr := m.store.LoadPermissionRequest(ctx, id)
	if loadErr != nil {
		return nil, loadErr
	}
	if !changed && current.ContinuationStatus != target {
		return nil, ErrInvalidTransition
	}
	return clone(current), nil
}

// RecoverInterruptedContinuations closes the crash boundary after Core had
// durably claimed an approved action but before recording its result. Core
// cannot know whether the external side effect occurred, so it records an
// explicit ambiguous terminal outcome and never blindly executes it again.
// Denied continuations are safe to return to their ready state because they
// have no external action to repeat.
func (m *Manager) RecoverInterruptedContinuations(ctx context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	outcome, err := json.Marshal(ContinuationOutcome{
		Success:   false,
		ErrorCode: "execution_outcome_ambiguous",
		Error:     "Core restarted after action dispatch began; external execution outcome is unknown and was not replayed",
	})
	if err != nil {
		return 0, err
	}
	return m.store.RecoverInterruptedPermissionContinuations(ctx, outcome, m.clock.Now().UTC())
}

func (m *Manager) ListOutcomeNotifications(ctx context.Context) ([]*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	values, err := m.store.ListPermissionOutcomeNotifications(ctx, m.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	result := make([]*Request, len(values))
	for index := range values {
		result[index] = clone(values[index])
	}
	return result, nil
}

func (m *Manager) ClaimOutcomeNotification(ctx context.Context, id ID, lease time.Duration) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if lease <= 0 {
		return nil, ErrInvalidRequest
	}
	now := m.clock.Now().UTC()
	changed, err := m.store.ClaimPermissionOutcomeNotification(ctx, id, now, now.Add(lease))
	if err != nil {
		return nil, err
	}
	current, loadErr := m.store.LoadPermissionRequest(ctx, id)
	if loadErr != nil {
		return nil, loadErr
	}
	if !changed {
		return clone(current), ErrNotificationClaimed
	}
	return clone(current), nil
}

func (m *Manager) CompleteOutcomeNotification(ctx context.Context, id ID) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed, err := m.store.CompletePermissionOutcomeNotification(ctx, id, m.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	current, loadErr := m.store.LoadPermissionRequest(ctx, id)
	if loadErr != nil {
		return nil, loadErr
	}
	if !changed && current.NotificationStatus != NotificationDelivered {
		return nil, ErrInvalidTransition
	}
	return clone(current), nil
}

func (m *Manager) ReleaseOutcomeNotification(ctx context.Context, id ID, deliveryError string) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed, err := m.store.ReleasePermissionOutcomeNotification(ctx, id, deliveryError, m.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	current, loadErr := m.store.LoadPermissionRequest(ctx, id)
	if loadErr != nil {
		return nil, loadErr
	}
	if !changed && current.NotificationStatus != NotificationPending {
		return nil, ErrInvalidTransition
	}
	return clone(current), nil
}

func (m *Manager) Get(ctx context.Context, id ID) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(string(id)) == "" {
		return nil, ErrInvalidRequest
	}
	value, err := m.store.LoadPermissionRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	value, err = m.expireIfDue(ctx, value)
	if err != nil {
		return nil, err
	}
	return clone(value), nil
}

func (m *Manager) ListPending(ctx context.Context) ([]*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	values, err := m.store.ListPendingPermissionRequests(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]*Request, 0, len(values))
	for _, value := range values {
		value, err = m.expireIfDue(ctx, value)
		if err != nil {
			return nil, err
		}
		if value.Status == StatusPending {
			result = append(result, clone(value))
		}
	}
	return result, nil
}

func (m *Manager) Approve(ctx context.Context, id ID, authority string) (*Request, error) {
	return m.resolve(ctx, id, StatusApproved, authority)
}

func (m *Manager) Deny(ctx context.Context, id ID, authority string) (*Request, error) {
	return m.resolve(ctx, id, StatusDenied, authority)
}

func (m *Manager) Cancel(ctx context.Context, id ID) (*Request, error) {
	return m.resolve(ctx, id, StatusCancelled, "")
}

func (m *Manager) Expire(ctx context.Context, id ID) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(string(id)) == "" {
		return nil, ErrInvalidRequest
	}
	current, err := m.store.LoadPermissionRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.Status == StatusExpired {
		return clone(current), nil
	}
	if current.Status != StatusPending || m.clock.Now().UTC().Before(current.ExpiresAt) {
		return nil, ErrInvalidTransition
	}
	return m.transition(ctx, current, StatusExpired, "")
}

func (m *Manager) resolve(ctx context.Context, id ID, target Status, authority string) (*Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(string(id)) == "" || ((target == StatusApproved || target == StatusDenied) && strings.TrimSpace(authority) == "") {
		return nil, ErrInvalidRequest
	}
	current, err := m.store.LoadPermissionRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.Status == target {
		return clone(current), nil
	}
	if current.Status != StatusPending {
		return nil, ErrInvalidTransition
	}
	if !m.clock.Now().UTC().Before(current.ExpiresAt) {
		_, err := m.transition(ctx, current, StatusExpired, "")
		if err != nil && !errors.Is(err, ErrInvalidTransition) {
			return nil, err
		}
		return nil, ErrInvalidTransition
	}
	return m.transition(ctx, current, target, strings.TrimSpace(authority))
}

func (m *Manager) expireIfDue(ctx context.Context, current *Request) (*Request, error) {
	if current.Status != StatusPending || m.clock.Now().UTC().Before(current.ExpiresAt) {
		return current, nil
	}
	updated, err := m.transition(ctx, current, StatusExpired, "")
	if errors.Is(err, ErrInvalidTransition) {
		return m.store.LoadPermissionRequest(ctx, current.ID)
	}
	return updated, err
}

func (m *Manager) transition(ctx context.Context, current *Request, target Status, authority string) (*Request, error) {
	changed, err := m.store.TransitionPermissionRequest(ctx, current.ID, target, m.clock.Now().UTC(), authority)
	if err != nil {
		return nil, err
	}
	updated, err := m.store.LoadPermissionRequest(ctx, current.ID)
	if err != nil {
		return nil, err
	}
	if !changed && updated.Status != target {
		return nil, ErrInvalidTransition
	}
	return clone(updated), nil
}

func (m *Manager) validateCreate(input CreateRequest, now time.Time) error {
	if strings.TrimSpace(input.DollID) == "" || strings.TrimSpace(input.RecipientPeerID) == "" || !input.ExpiresAt.After(now) {
		return ErrInvalidRequest
	}
	if input.Origin != OriginPolicyRequired && input.Origin != OriginVoluntary {
		return ErrInvalidRequest
	}
	hasAction := strings.TrimSpace(input.Action) != ""
	if !hasAction && strings.TrimSpace(input.Question) == "" {
		return ErrInvalidRequest
	}
	if !hasAction {
		if input.Origin != OriginVoluntary || strings.TrimSpace(input.Capability) != "" || strings.TrimSpace(input.Operation) != "" {
			return ErrInvalidRequest
		}
		return nil
	}
	if m.policy == nil || strings.TrimSpace(input.Capability) == "" || strings.TrimSpace(input.Operation) == "" {
		return ErrInvalidRequest
	}
	if len(input.Arguments) > 0 && !json.Valid(input.Arguments) {
		return ErrInvalidRequest
	}
	arguments := make(map[string]any)
	if len(input.Arguments) > 0 {
		if err := json.Unmarshal(input.Arguments, &arguments); err != nil {
			return ErrInvalidRequest
		}
	}
	decision := m.policy.Evaluate(actionpolicy.Request{
		Doll: strings.TrimSpace(input.DollID), Capability: strings.TrimSpace(input.Capability),
		Operation: strings.TrimSpace(input.Operation), Arguments: arguments,
	}).Decision
	if decision == actionpolicy.DecisionDeny ||
		(input.Origin == OriginPolicyRequired && decision != actionpolicy.DecisionRequireApproval) ||
		(input.Origin == OriginVoluntary && decision != actionpolicy.DecisionAllow) {
		return ErrInvalidRequest
	}
	return nil
}

func clone(value *Request) *Request {
	if value == nil {
		return nil
	}
	copy := *value
	copy.Arguments = append(json.RawMessage(nil), value.Arguments...)
	copy.ContinuationResult = append(json.RawMessage(nil), value.ContinuationResult...)
	if value.ResolvedAt != nil {
		resolved := *value.ResolvedAt
		copy.ResolvedAt = &resolved
	}
	if value.ContinuationUpdatedAt != nil {
		updated := *value.ContinuationUpdatedAt
		copy.ContinuationUpdatedAt = &updated
	}
	if value.NotificationLeaseUntil != nil {
		lease := *value.NotificationLeaseUntil
		copy.NotificationLeaseUntil = &lease
	}
	if value.NotificationDeliveredAt != nil {
		delivered := *value.NotificationDeliveredAt
		copy.NotificationDeliveredAt = &delivered
	}
	return &copy
}
