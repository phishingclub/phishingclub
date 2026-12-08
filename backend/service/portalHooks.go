package service

import (
	"context"
	"sync"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/vo"
)

// PortalSessionStore is what the services that change company admins, portal
// policies and portal domains need from the portal sessions. The portal sets
// it with PortalHooks.SetSessionStore. Until it is set no portal session can
// exist, so expiring does nothing and listing returns none.
type PortalSessionStore interface {
	// ExpireByUserID ends every portal session of the user except the one
	// with the id except, when except is not nil, and returns how many ended
	ExpireByUserID(ctx context.Context, userID *uuid.UUID, except *uuid.UUID) (int64, error)
	// ExpireByCompanyID ends every portal session of the company
	ExpireByCompanyID(ctx context.Context, companyID *uuid.UUID) (int64, error)
	// ListByUserID lists the active portal sessions of the user, paged
	ListByUserID(ctx context.Context, userID *uuid.UUID, queryArgs *vo.QueryArgs) (*model.Result[model.PortalUserSession], error)
}

// portal change kinds, see PortalChange
const (
	// a portal policy row was saved or removed
	PortalChangePolicy = "policy"
	// a domain was made a portal domain, stopped being one, or a portal
	// domain was changed or removed
	PortalChangeDomain = "domain"
	// a company was marked as being deleted
	PortalChangeCompany = "company"
)

// PortalChange tells a listener what changed. CompanyID is nil when the
// change is global or not tied to one company.
type PortalChange struct {
	Kind      string
	CompanyID *uuid.UUID
	DomainID  *uuid.UUID
}

// PortalHooks connects the admin side services to the portal: listeners
// that rebuild what depends on portal settings, such as the set of portal
// hosts, and the store of portal sessions. All methods are safe on a nil
// receiver, so a service without hooks works as if no portal runs.
type PortalHooks struct {
	mu        sync.RWMutex
	listeners []func(ctx context.Context, change PortalChange)
	sessions  PortalSessionStore
}

// NewPortalHooks returns empty hooks
func NewPortalHooks() *PortalHooks {
	return &PortalHooks{}
}

// OnChange adds a listener called after every portal change. Listeners run
// in the goroutine of the change, one after the other, and must be quick.
func (h *PortalHooks) OnChange(fn func(ctx context.Context, change PortalChange)) {
	if h == nil || fn == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.listeners = append(h.listeners, fn)
}

// Changed calls every listener
func (h *PortalHooks) Changed(ctx context.Context, change PortalChange) {
	if h == nil {
		return
	}
	h.mu.RLock()
	listeners := append([]func(context.Context, PortalChange){}, h.listeners...)
	h.mu.RUnlock()
	for _, fn := range listeners {
		fn(ctx, change)
	}
}

// SetSessionStore sets the store of portal sessions
func (h *PortalHooks) SetSessionStore(store PortalSessionStore) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions = store
}

func (h *PortalHooks) sessionStore() PortalSessionStore {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.sessions
}

// ExpireUserSessions ends every portal session of a user, except the one
// with the id except when it is not nil
func (h *PortalHooks) ExpireUserSessions(ctx context.Context, userID *uuid.UUID, except *uuid.UUID) (int64, error) {
	store := h.sessionStore()
	if store == nil || userID == nil {
		return 0, nil
	}
	return store.ExpireByUserID(ctx, userID, except)
}

// ExpireCompanySessions ends every portal session of a company
func (h *PortalHooks) ExpireCompanySessions(ctx context.Context, companyID *uuid.UUID) (int64, error) {
	store := h.sessionStore()
	if store == nil || companyID == nil {
		return 0, nil
	}
	return store.ExpireByCompanyID(ctx, companyID)
}

// ListUserSessions lists the active portal sessions of a user
func (h *PortalHooks) ListUserSessions(ctx context.Context, userID *uuid.UUID, queryArgs *vo.QueryArgs) (*model.Result[model.PortalUserSession], error) {
	store := h.sessionStore()
	if store == nil || userID == nil {
		return model.NewEmptyResult[model.PortalUserSession](), nil
	}
	return store.ListByUserID(ctx, userID, queryArgs)
}
