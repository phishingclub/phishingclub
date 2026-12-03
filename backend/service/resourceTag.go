package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"gorm.io/gorm"
)

// The most entities one tag lookup covers, a page of a list, and the most tag
// names one list filter offers.
const (
	maxResourceTagLookup = 100
	maxResourceTagNames  = 500
	// the most tag colors read at once
	maxTagColors = 1000
)

// tagColorNames are the named colors a tag can have, the same ones a Bait Box
// offers.
var tagColorNames = map[string]bool{
	"slate": true, "red": true, "orange": true, "amber": true, "green": true,
	"teal": true, "sky": true, "blue": true, "violet": true, "pink": true,
}

// tagColorHex matches a custom color, a six digit hex like #1a2b3c. It is
// strict because the browser writes the value into a style.
var tagColorHex = regexp.MustCompile(`^#[0-9a-f]{6}$`)

// IsTagColor reports whether color is a named tag color or a custom hex color
func IsTagColor(color string) bool {
	return tagColorNames[color] || tagColorHex.MatchString(color)
}

// ResourceTag is the service of the tags admins give campaign templates,
// emails and pages. The tags of a Bait Box package are separate and are not
// changed here.
type ResourceTag struct {
	Common
	ResourceTagRepository *repository.ResourceTag
}

// authorize reports whether the session may manage content
func (s *ResourceTag) authorize(session *model.Session) (bool, error) {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		s.LogAuthError(err)
		return false, errs.Wrap(err)
	}
	return isAuthorized, nil
}

// errNoTags refuses a resource type that cannot be tagged
var errNoTags = errs.NewValidationError(errors.New("this kind of resource has no tags"))

// cleanResourceTags trims and lowercases the tags and drops empty and repeated
// ones, the way a Bait Box keeps its tags, so one tag never exists in two
// spellings. A tag that is too long or not plain text is refused, as are too
// many tags.
func cleanResourceTags(tags []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range tags {
		tag := strings.ToLower(strings.TrimSpace(t))
		if tag == "" || seen[tag] {
			continue
		}
		if !cleanTagText(tag, maxPackageTagLen) {
			return nil, errs.NewValidationError(fmt.Errorf(
				"a tag is plain text of at most %d characters", maxPackageTagLen,
			))
		}
		seen[tag] = true
		out = append(out, tag)
	}
	if len(out) > maxPackageTags {
		return nil, errs.NewValidationError(fmt.Errorf("at most %d tags", maxPackageTags))
	}
	return out, nil
}

// Get returns the tags of the given entities of one type, by entity id.
func (s *ResourceTag) Get(
	ctx context.Context, session *model.Session, resourceType string, ids []*uuid.UUID,
) (map[string][]string, error) {
	ae := NewAuditEvent("ResourceTag.Get", session)
	isAuthorized, err := s.authorize(session)
	if err != nil {
		return nil, err
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	if !repository.IsTagResource(resourceType) {
		return nil, errNoTags
	}
	if len(ids) > maxResourceTagLookup {
		return nil, errs.NewValidationError(fmt.Errorf("at most %d ids", maxResourceTagLookup))
	}
	rows, err := s.ResourceTagRepository.GetByResources(ctx, resourceType, ids)
	if err != nil {
		s.Logger.Errorw("failed to get resource tags", "error", err)
		return nil, errs.Wrap(err)
	}
	out := map[string][]string{}
	for _, r := range rows {
		if r.ResourceID == nil {
			continue
		}
		out[r.ResourceID.String()] = append(out[r.ResourceID.String()], r.Tag)
	}
	// no audit log on read
	return out, nil
}

// Names returns the tags in use on the entities of one type that the company
// context lists, for the filter of that list.
func (s *ResourceTag) Names(
	ctx context.Context, session *model.Session, resourceType string, companyID *uuid.UUID,
) ([]string, error) {
	ae := NewAuditEvent("ResourceTag.Names", session)
	isAuthorized, err := s.authorize(session)
	if err != nil {
		return nil, err
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	if !repository.IsTagResource(resourceType) {
		return nil, errNoTags
	}
	names, err := s.ResourceTagRepository.Names(ctx, resourceType, companyID, maxResourceTagNames)
	if err != nil {
		s.Logger.Errorw("failed to get resource tag names", "error", err)
		return nil, errs.Wrap(err)
	}
	// no audit log on read
	return names, nil
}

// Set replaces the tags of one entity and returns the tags as stored.
func (s *ResourceTag) Set(
	ctx context.Context, session *model.Session, resourceType string, id *uuid.UUID, tags []string,
) (_ []string, err error) {
	ae := NewAuditEvent("ResourceTag.Set", session)
	defer s.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	isAuthorized, err := s.authorize(session)
	if err != nil {
		return nil, err
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	if !repository.IsTagResource(resourceType) {
		return nil, errNoTags
	}
	ae.Details["resourceType"] = resourceType
	clean, err := cleanResourceTags(tags)
	if err != nil {
		return nil, err
	}
	exists, err := s.ResourceTagRepository.Exists(ctx, resourceType, id)
	if err != nil {
		s.Logger.Errorw("failed to look up the tagged resource", "error", err)
		return nil, errs.Wrap(err)
	}
	if !exists {
		return nil, gorm.ErrRecordNotFound
	}
	if err := s.ResourceTagRepository.Replace(ctx, resourceType, id, clean); err != nil {
		s.Logger.Errorw("failed to set resource tags", "error", err)
		return nil, errs.Wrap(err)
	}
	// at most maxPackageTags short tags
	ae.Details["tags"] = strings.Join(clean, ", ")
	s.AuditLogAuthorized(ae)
	return clean, nil
}

// Colors returns the colors admins picked for tags, by tag.
func (s *ResourceTag) Colors(ctx context.Context, session *model.Session) (map[string]string, error) {
	ae := NewAuditEvent("ResourceTag.Colors", session)
	isAuthorized, err := s.authorize(session)
	if err != nil {
		return nil, err
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	rows, err := s.ResourceTagRepository.GetColors(ctx, maxTagColors)
	if err != nil {
		s.Logger.Errorw("failed to get tag colors", "error", err)
		return nil, errs.Wrap(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Tag] = r.Color
	}
	// no audit log on read
	return out, nil
}

// SetColor stores the color of a tag. An empty color removes it.
func (s *ResourceTag) SetColor(ctx context.Context, session *model.Session, tag, color string) (err error) {
	ae := NewAuditEvent("ResourceTag.SetColor", session)
	defer s.auditDone(ae, &err)
	isAuthorized, err := s.authorize(session)
	if err != nil {
		return err
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	clean, err := cleanResourceTags([]string{tag})
	if err != nil {
		return err
	}
	if len(clean) != 1 {
		return errs.NewValidationError(errors.New("a tag is required"))
	}
	color = strings.ToLower(strings.TrimSpace(color))
	if color != "" && !IsTagColor(color) {
		return errs.NewValidationError(errors.New("the color is a named color or a hex value like #1a2b3c"))
	}
	ae.Details["tag"] = clean[0]
	ae.Details["color"] = color
	if err := s.ResourceTagRepository.SetColor(ctx, clean[0], color); err != nil {
		s.Logger.Errorw("failed to set tag color", "error", err)
		return errs.Wrap(err)
	}
	s.AuditLogAuthorized(ae)
	return nil
}
