package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"gorm.io/gorm"
)

// portalBrandingSlots are the image slots in a fixed order
var portalBrandingSlots = []string{
	data.BrandingSlotHeaderLogo,
	data.BrandingSlotLoginLogo,
	data.BrandingSlotLoginSideImage,
}

// portalScope returns the portal scope of a company, or the global portal
// scope when companyID is nil. The company is loaded from the database and
// its stored id names the folder; an unknown company is not found.
func (b *Branding) portalScope(ctx context.Context, companyID *uuid.UUID) (brandingScope, error) {
	if companyID == nil {
		return portalGlobalScope(), nil
	}
	company, err := b.CompanyRepository.GetByID(ctx, companyID)
	if err != nil {
		return brandingScope{}, errs.Wrap(err)
	}
	id, err := company.ID.Get()
	if err != nil {
		return brandingScope{}, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return brandingScope{portal: true, companyID: &id}, nil
}

// portalAuditScope names the scope in the audit log
func portalAuditScope(ae *AuditEvent, companyID *uuid.UUID) {
	ae.Details["scope"] = portalPolicyScope(companyID)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
}

// authorizePortal checks the session may manage the portal branding
func (b *Branding) authorizePortal(session *model.Session, ae *AuditEvent) error {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		b.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		b.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	return nil
}

// portalRow returns the stored row of the scope, nil when none is stored
func (b *Branding) portalRow(ctx context.Context, scope brandingScope) (*model.PortalBranding, error) {
	row, err := b.PortalBrandingRepository.GetByCompanyID(ctx, scope.companyID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		b.Logger.Errorw("failed to get portal branding", "error", err)
		return nil, errs.Wrap(err)
	}
	return row, nil
}

// portalBrandingLevel is a scope and the source name of its values
type portalBrandingLevel struct {
	scope  brandingScope
	source string
}

// resolvePortal resolves the branding of a portal scope: the company level
// when the scope is a company, then global, then built in. The images
// resolve per slot the same way.
func (b *Branding) resolvePortal(ctx context.Context, scope brandingScope) (*model.ResolvedPortalBranding, error) {
	global, err := b.portalRow(ctx, portalGlobalScope())
	if err != nil {
		return nil, err
	}
	levels := []portalBrandingLevel{}
	var company *model.PortalBranding
	if scope.companyID != nil {
		company, err = b.portalRow(ctx, scope)
		if err != nil {
			return nil, err
		}
		levels = append(levels, portalBrandingLevel{scope, model.PortalPolicySourceCompany})
	}
	levels = append(levels, portalBrandingLevel{portalGlobalScope(), model.PortalPolicySourceGlobal})

	out := model.ResolvePortalBrandingFields(company, global, defaultDisplay)
	version := sha256.New()
	for _, slot := range portalBrandingSlots {
		out.Sources[slot] = model.PortalPolicySourceBuiltin
		for _, l := range levels {
			info := b.statImage(l.scope, slot)
			if info == nil {
				continue
			}
			out.SetSlotMode(slot, data.BrandingModeCustom)
			out.Sources[slot] = l.source
			fmt.Fprintf(version, "%s|%s|%d|%d;", slot, l.source, info.ModTime().UnixNano(), info.Size())
			break
		}
	}
	out.Version = hex.EncodeToString(version.Sum(nil))[:16]
	return out, nil
}

// level returns what the scope stores, an image slot is custom when this
// level has its own image
func (b *Branding) level(ctx context.Context, scope brandingScope) (*model.PortalBrandingLevel, error) {
	row, err := b.portalRow(ctx, scope)
	if err != nil {
		return nil, err
	}
	out := &model.PortalBrandingLevel{Display: map[string]*model.BrandingDisplay{}}
	for _, slot := range portalBrandingSlots {
		out.SetSlotMode(slot, b.scopeSlotMode(scope, slot))
		out.Display[slot] = nil
	}
	if row != nil {
		out.Title = row.Title
		out.AccentColor = row.AccentColor
		out.PortalColor = row.PortalColor
		out.LoginSideImageHidden = row.LoginSideImageHidden
		for _, slot := range portalBrandingSlots {
			out.Display[slot] = row.Display[slot]
		}
	}
	return out, nil
}

// view returns the admin answer of a scope
func (b *Branding) view(ctx context.Context, scope brandingScope) (*model.PortalBrandingView, error) {
	lvl, err := b.level(ctx, scope)
	if err != nil {
		return nil, err
	}
	resolved, err := b.resolvePortal(ctx, scope)
	if err != nil {
		return nil, err
	}
	return &model.PortalBrandingView{Branding: lvl, Resolved: resolved}, nil
}

// GetPortal returns what the global portal branding, or the branding of a
// company when companyID is set, stores and what its portal shows
func (b *Branding) GetPortal(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
) (*model.PortalBrandingView, error) {
	ae := NewAuditEvent("PortalBranding.Get", session)
	portalAuditScope(ae, companyID)
	if err := b.authorizePortal(session, ae); err != nil {
		return nil, err
	}
	scope, err := b.portalScope(ctx, companyID)
	if err != nil {
		return nil, err
	}
	// no audit on read
	return b.view(ctx, scope)
}

// GetPortalImage returns the image a slot shows on the portal of the scope,
// for the admin preview
func (b *Branding) GetPortalImage(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	slot string,
) ([]byte, bool, error) {
	ae := NewAuditEvent("PortalBranding.GetImage", session)
	portalAuditScope(ae, companyID)
	if err := b.authorizePortal(session, ae); err != nil {
		return nil, false, err
	}
	scope, err := b.portalScope(ctx, companyID)
	if err != nil {
		return nil, false, err
	}
	return b.resolvedImage(scope, slot)
}

// resolvedImage reads the image of a slot from the scope, then from the
// global portal scope
func (b *Branding) resolvedImage(scope brandingScope, slot string) ([]byte, bool, error) {
	if _, ok := data.BrandingSlotFilename[slot]; !ok {
		return nil, false, nil
	}
	if scope.companyID != nil {
		content, found, err := b.readImage(scope, slot)
		if err != nil || found {
			return content, found, err
		}
	}
	return b.readImage(portalGlobalScope(), slot)
}

// lockPortalScope loads the scope and, for a company, holds the company
// delete lock until the returned release, so a company being deleted gets
// no new branding
func (b *Branding) lockPortalScope(ctx context.Context, companyID *uuid.UUID) (brandingScope, func(), error) {
	release, err := refuseDeletingCompany(ctx, b.CompanyRepository, companyID)
	if err != nil {
		return brandingScope{}, nil, err
	}
	scope, err := b.portalScope(ctx, companyID)
	if err != nil {
		release()
		return brandingScope{}, nil, err
	}
	return scope, release, nil
}

// SetPortalText stores the title, login colour (accentColor) and portal
// colour of the scope. All are replaced, nil inherits.
func (b *Branding) SetPortalText(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	title *string,
	accentColor *string,
	portalColor *string,
) (_ *model.PortalBrandingView, err error) {
	ae := NewAuditEvent("PortalBranding.SetText", session)
	defer b.auditDone(ae, &err)
	portalAuditScope(ae, companyID)
	if err := b.authorizePortal(session, ae); err != nil {
		return nil, err
	}
	row := &model.PortalBranding{Title: title, AccentColor: accentColor, PortalColor: portalColor}
	if err := row.Validate(); err != nil {
		return nil, err
	}
	scope, release, err := b.lockPortalScope(ctx, companyID)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := b.PortalBrandingRepository.UpdateFields(ctx, scope.companyID, row.TextDBMap()); err != nil {
		return nil, errs.Wrap(err)
	}
	ae.Details["title"] = row.Title != nil
	ae.Details["accentColor"] = row.AccentColor != nil
	ae.Details["portalColor"] = row.PortalColor != nil
	b.AuditLogAuthorized(ae)
	return b.view(ctx, scope)
}

// SetPortalImage validates and stores an uploaded PNG for a slot of the
// scope. A new side image is shown at this level even when the level
// above hides it.
func (b *Branding) SetPortalImage(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	slot string,
	content []byte,
) (err error) {
	ae := NewAuditEvent("PortalBranding.SetImage", session)
	defer b.auditDone(ae, &err)
	portalAuditScope(ae, companyID)
	ae.Details["slot"] = slot
	if err := b.authorizePortal(session, ae); err != nil {
		return err
	}
	if _, ok := data.BrandingSlotFilename[slot]; !ok {
		return errs.NewValidationError(fmt.Errorf("unknown branding slot"))
	}
	if err := validatePNG(content); err != nil {
		return err
	}
	scope, release, err := b.lockPortalScope(ctx, companyID)
	if err != nil {
		return err
	}
	defer release()
	if err := b.writeImage(scope, slot, content); err != nil {
		return err
	}
	if slot == data.BrandingSlotLoginSideImage {
		shown := false
		if err := b.PortalBrandingRepository.UpdateFields(ctx, scope.companyID, map[string]any{
			"login_side_image_hidden": &shown,
		}); err != nil {
			return errs.Wrap(err)
		}
	}
	b.AuditLogAuthorized(ae)
	return nil
}

// ResetPortalImage removes the image of a slot from the scope, so the slot
// inherits. For the side image the hidden state inherits too.
func (b *Branding) ResetPortalImage(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	slot string,
) (err error) {
	ae := NewAuditEvent("PortalBranding.Reset", session)
	defer b.auditDone(ae, &err)
	portalAuditScope(ae, companyID)
	ae.Details["slot"] = slot
	if err := b.authorizePortal(session, ae); err != nil {
		return err
	}
	if _, ok := data.BrandingSlotFilename[slot]; !ok {
		return errs.NewValidationError(fmt.Errorf("unknown branding slot"))
	}
	scope, release, err := b.lockPortalScope(ctx, companyID)
	if err != nil {
		return err
	}
	defer release()
	if err := b.removeImage(scope, slot); err != nil {
		return err
	}
	if slot == data.BrandingSlotLoginSideImage {
		if err := b.PortalBrandingRepository.UpdateFields(ctx, scope.companyID, map[string]any{
			"login_side_image_hidden": nil,
		}); err != nil {
			return errs.Wrap(err)
		}
	}
	b.AuditLogAuthorized(ae)
	return nil
}

// SetPortalDisplay stores the display settings of a slot of the scope, nil
// inherits. Invalid fields take their default.
func (b *Branding) SetPortalDisplay(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	slot string,
	display *BrandingDisplay,
) (err error) {
	ae := NewAuditEvent("PortalBranding.SetDisplay", session)
	defer b.auditDone(ae, &err)
	portalAuditScope(ae, companyID)
	ae.Details["slot"] = slot
	if err := b.authorizePortal(session, ae); err != nil {
		return err
	}
	if _, ok := data.BrandingSlotFilename[slot]; !ok {
		return errs.NewValidationError(fmt.Errorf("unknown branding slot"))
	}
	if display != nil {
		d := withDisplayDefaults(slot, *display)
		display = &d
	}
	fields, err := model.PortalBrandingDisplayDBMap(slot, display)
	if err != nil {
		return err
	}
	scope, release, err := b.lockPortalScope(ctx, companyID)
	if err != nil {
		return err
	}
	defer release()
	if err := b.PortalBrandingRepository.UpdateFields(ctx, scope.companyID, fields); err != nil {
		return errs.Wrap(err)
	}
	b.AuditLogAuthorized(ae)
	return nil
}

// SetPortalSideImageHidden shows or hides the login side image of the
// scope, nil inherits
func (b *Branding) SetPortalSideImageHidden(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	hidden *bool,
) (err error) {
	ae := NewAuditEvent("PortalBranding.SetSideImageHidden", session)
	defer b.auditDone(ae, &err)
	portalAuditScope(ae, companyID)
	if hidden != nil {
		ae.Details["hidden"] = *hidden
	}
	if err := b.authorizePortal(session, ae); err != nil {
		return err
	}
	scope, release, err := b.lockPortalScope(ctx, companyID)
	if err != nil {
		return err
	}
	defer release()
	if err := b.PortalBrandingRepository.UpdateFields(ctx, scope.companyID, map[string]any{
		"login_side_image_hidden": hidden,
	}); err != nil {
		return errs.Wrap(err)
	}
	b.AuditLogAuthorized(ae)
	return nil
}

// ResolvePortal returns the branding the portal of a company shows, or the
// global portal branding when companyID is nil. It has no auth: the portal
// login page reads it for the company of the host or session.
func (b *Branding) ResolvePortal(ctx context.Context, companyID *uuid.UUID) (*model.ResolvedPortalBranding, error) {
	scope, err := b.portalScope(ctx, companyID)
	if err != nil {
		return nil, err
	}
	return b.resolvePortal(ctx, scope)
}

// PortalImage returns the image a slot shows on the portal of a company,
// its own or the global one, or the global one when companyID is nil.
// found is false when there is none. It has no auth: the portal login page
// shows it.
func (b *Branding) PortalImage(ctx context.Context, companyID *uuid.UUID, slot string) ([]byte, bool, error) {
	if _, ok := data.BrandingSlotFilename[slot]; !ok {
		return nil, false, nil
	}
	scope, err := b.portalScope(ctx, companyID)
	if err != nil {
		return nil, false, err
	}
	return b.resolvedImage(scope, slot)
}

// DeleteCompanyPortal removes the portal branding row and image folder of
// a company. The company delete calls it with the id of the company it is
// deleting.
func (b *Branding) DeleteCompanyPortal(ctx context.Context, companyID uuid.UUID) error {
	if companyID == uuid.Nil {
		return errs.Wrap(errors.New("no company"))
	}
	if err := b.PortalBrandingRepository.DeleteByCompanyID(ctx, companyID); err != nil {
		return errs.Wrap(err)
	}
	scope := brandingScope{portal: true, companyID: &companyID}
	root, found, err := b.openRoot()
	if err != nil || !found {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(scope.dir()); err != nil {
		b.Logger.Errorw("failed to remove the portal branding folder of the company", "error", err)
		return errs.Wrap(err)
	}
	return nil
}

// PortalImageETag is the entity tag of an image
func PortalImageETag(content []byte) string {
	sum := sha256.Sum256(content)
	return strconv.Quote(hex.EncodeToString(sum[:16]))
}
