package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/validate"
	"gorm.io/gorm"
)

type portalVisitorKey struct{}

// WithPortalVisitor returns a context that carries what the network filters
// of a portal match the request on. The host dispatch builds it from the
// request with the trusted proxy rules of the phishing server.
func WithPortalVisitor(ctx context.Context, v model.FilterVisitor) context.Context {
	return context.WithValue(ctx, portalVisitorKey{}, v)
}

// portalVisitorFromContext returns the visitor of the request, false when
// the context has none
func portalVisitorFromContext(ctx context.Context) (model.FilterVisitor, bool) {
	v, ok := ctx.Value(portalVisitorKey{}).(model.FilterVisitor)
	return v, ok
}

// PortalVisitorIP returns the client IP the network filters of the request
// match on, false when the context has no visitor
func PortalVisitorIP(ctx context.Context) (string, bool) {
	v, ok := portalVisitorFromContext(ctx)
	return v.IP, ok
}

// networkAllows reports whether the visitor of the request passes the
// network filters of the policy. A policy without filters lets everyone in.
// A request without a visitor, filters that can not all be read and an
// evaluation error are refused.
func (s *PortalPolicy) networkAllows(ctx context.Context, policy *model.ResolvedPortalPolicy) bool {
	if policy == nil {
		return false
	}
	if len(policy.AllowDenyIDs) == 0 {
		return true
	}
	visitor, ok := portalVisitorFromContext(ctx)
	if !ok {
		s.Logger.Warnw("portal request without a visitor, refused by the network filters")
		return false
	}
	if s.AllowDenyRepository == nil {
		s.Logger.Errorw("portal network filters are set but the filter repository is not")
		return false
	}
	filters, err := s.AllowDenyRepository.GetByIDs(ctx, policy.AllowDenyIDs)
	if err != nil {
		s.Logger.Errorw("failed to read the portal network filters, refusing the visitor", "error", err)
		return false
	}
	if len(filters) != len(policy.AllowDenyIDs) {
		s.Logger.Errorw("a portal network filter is missing, refusing the visitor")
		return false
	}
	allowed, _, err := model.EvaluateFilters(filters, visitor)
	if err != nil {
		s.Logger.Errorw("failed to evaluate the portal network filters, refusing the visitor", "error", err)
		return false
	}
	return allowed
}

// validateAllowDenies checks the network filters of a row: each exists and
// is usable in the scope, a company row takes the filters of its company
// and global ones, the global row only global ones; all are allow lists or
// all deny lists. A filter of another company answers the same as a missing
// one. It drops repeated ids and returns the ids as stored.
func (s *PortalPolicy) validateAllowDenies(ctx context.Context, companyID *uuid.UUID, row *model.CompanyPortalPolicy) ([]string, error) {
	if row.AllowDenyIDs == nil {
		return nil, nil
	}
	field := model.PortalPolicyFieldAllowDenyIDs
	ids := []uuid.UUID{}
	seen := map[uuid.UUID]bool{}
	for _, id := range *row.AllowDenyIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	row.AllowDenyIDs = &ids
	out := make([]string, 0, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	if s.AllowDenyRepository == nil {
		return nil, errs.Wrap(errors.New("allow deny repository is not set"))
	}
	lists, err := s.AllowDenyRepository.GetByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]*model.AllowDeny{}
	for _, l := range lists {
		if id, err := l.ID.Get(); err == nil {
			byID[id] = l
		}
	}
	ordered := make([]*model.AllowDeny, 0, len(ids))
	for _, id := range ids {
		l, ok := byID[id]
		if !ok || !model.AllowDenyUsableInCompany(l, companyID) {
			return nil, validate.WrapErrorWithField(errors.New("filter not found"), field)
		}
		ordered = append(ordered, l)
		out = append(out, id.String())
	}
	if err := model.ValidateAllowDenySameType(ordered); err != nil {
		return nil, err
	}
	return out, nil
}

// HostNetworkAllows reports whether the visitor in the context may use the
// portal of the company on its own login host. Any error refuses.
func (s *PortalAuth) HostNetworkAllows(ctx context.Context, companyID uuid.UUID) bool {
	policy, err := s.PolicyService.Resolve(ctx, &companyID)
	if err != nil {
		s.Logger.Errorw("failed to read the portal policy for the network filters", "error", err)
		return false
	}
	return s.PolicyService.networkAllows(ctx, policy)
}

// EndBlockedSession ends the portal session or login step of the token
// when it was made on the host, for a visitor the network filters refuse
func (s *PortalAuth) EndBlockedSession(ctx context.Context, host PortalHost, token string, ip string) {
	if token == "" || !host.valid() {
		return
	}
	row, err := s.SessionRepository.GetActiveByTokenHash(ctx, HashPortalToken(token))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return
	}
	if err != nil {
		s.Logger.Errorw("failed to read a portal session refused by the network filters", "error", err)
		return
	}
	if row.Host != host.Host {
		return
	}
	s.endNetworkRefused(ctx, row, ip)
}

// endNetworkRefused removes a session the network filters refuse and logs
// it
func (s *PortalAuth) endNetworkRefused(ctx context.Context, row *model.PortalSessionRow, ip string) {
	if err := s.SessionRepository.DeleteByID(ctx, row.ID); err != nil {
		s.Logger.Errorw("failed to remove a portal session refused by the network filters", "error", err)
	}
	ae := newPortalEvent("PortalAuth.Session", ip, &row.UserID, row.CompanyID)
	ae.Details["reason"] = "network"
	s.AuditLogNotAuthorized(ae)
}

// portalAllowDenyNamesShown is how many policies the refusal of a list
// delete names
const portalAllowDenyNamesShown = 3

// lockAllowDenyUnused takes the lock of the policy saves and checks no
// policy uses the list as a network filter. When none does it returns with
// the lock held and the function that releases it, so the list can be
// deleted before a save links it. When a policy uses it, it answers a
// validation error that names the policies and inUse true.
func (s *PortalPolicy) lockAllowDenyUnused(ctx context.Context, allowDenyID *uuid.UUID) (unlock func(), inUse bool, err error) {
	s.hostMu.Lock()
	users, err := s.PortalPolicyRepository.GetUsingAllowDeny(ctx, allowDenyID)
	if err != nil {
		s.hostMu.Unlock()
		s.Logger.Errorw("failed to check portal policies using the allow / deny list", "error", err)
		return nil, false, err
	}
	if len(users) == 0 {
		return s.hostMu.Unlock, false, nil
	}
	s.hostMu.Unlock()
	names := []string{}
	for i, u := range users {
		if i == portalAllowDenyNamesShown {
			break
		}
		if u.CompanyID == nil {
			names = append(names, "global")
			continue
		}
		names = append(names, u.CompanyName)
	}
	list := strings.Join(names, ", ")
	if more := len(users) - len(names); more > 0 {
		list = fmt.Sprintf("%s and %d more", list, more)
	}
	return nil, true, errs.NewValidationError(fmt.Errorf(
		"the list is used by the portal policy of %s. Remove it there first",
		list,
	))
}
