package model

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/validate"
)

// PortalBrandingBuiltinTitle is the portal title when no level sets one
const PortalBrandingBuiltinTitle = "Phishing and awareness portal"

// largest portal title in characters
const portalBrandingTitleMax = 64

// portal branding field names, as in the JSON and the sources map. The
// image slots and their display use the slot names.
const (
	PortalBrandingFieldTitle                = "title"
	PortalBrandingFieldAccentColor          = "accentColor"
	PortalBrandingFieldPortalColor          = "portalColor"
	PortalBrandingFieldLoginSideImageHidden = "loginSideImageHidden"
	// PortalBrandingDisplayPrefix prefixes a slot name for the source of
	// its display settings
	PortalBrandingDisplayPrefix = "display."
)

var portalAccentColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// BrandingDisplay is how an image is fitted within its area on screen
type BrandingDisplay struct {
	Fit        string `json:"fit"`
	Scale      int    `json:"scale"`
	Background string `json:"background"`
	PositionX  string `json:"positionX"`
	PositionY  string `json:"positionY"`
}

// IsValid reports whether every field holds an allowed value
func (d *BrandingDisplay) IsValid() bool {
	return data.BrandingFits[d.Fit] &&
		data.BrandingBackgrounds[d.Background] &&
		data.BrandingPositionsX[d.PositionX] &&
		data.BrandingPositionsY[d.PositionY] &&
		d.Scale >= data.BrandingScaleMin && d.Scale <= data.BrandingScaleMax
}

// PortalBranding is a stored portal branding row: the global row when
// CompanyID is nil, else the override of one company. A nil field is not
// set on this level and is taken from the level above.
type PortalBranding struct {
	ID        *uuid.UUID `json:"id"`
	CreatedAt *time.Time `json:"createdAt"`
	UpdatedAt *time.Time `json:"updatedAt"`
	CompanyID *uuid.UUID `json:"companyID"`

	Title *string
	// AccentColor is the login color: the sign in page
	AccentColor *string
	// PortalColor is the color inside the portal after sign in, nil uses
	// the login color
	PortalColor          *string
	Display              map[string]*BrandingDisplay
	LoginSideImageHidden *bool
}

// portalBrandingDisplayColumns maps a slot to its display column
var portalBrandingDisplayColumns = map[string]string{
	data.BrandingSlotHeaderLogo:     "header_logo_display",
	data.BrandingSlotLoginLogo:      "login_logo_display",
	data.BrandingSlotLoginSideImage: "login_side_image_display",
}

// PortalBrandingDisplayColumn returns the display column of a slot
func PortalBrandingDisplayColumn(slot string) (string, bool) {
	c, ok := portalBrandingDisplayColumns[slot]
	return c, ok
}

// NormalizePortalTitle trims a title and checks it: 1 to 64 characters of
// plain text, no control characters and no angle brackets
func NormalizePortalTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	n := utf8.RuneCountInString(title)
	if !utf8.ValidString(title) || n < 1 || n > portalBrandingTitleMax {
		return "", validate.WrapErrorWithField(
			errors.New("must be 1 to 64 characters"),
			PortalBrandingFieldTitle,
		)
	}
	for _, r := range title {
		if unicode.IsControl(r) || r == '<' || r == '>' {
			return "", validate.WrapErrorWithField(
				errors.New("must be plain text"),
				PortalBrandingFieldTitle,
			)
		}
	}
	return title, nil
}

// NormalizePortalColor checks a colour is #rrggbb and lowercases it, field
// names the colour in the error
func NormalizePortalColor(color string, field string) (string, error) {
	if !portalAccentColorRe.MatchString(color) {
		return "", validate.WrapErrorWithField(
			errors.New("must be a color like #445ecc"),
			field,
		)
	}
	return strings.ToLower(color), nil
}

// Validate checks the fields that are set
func (p *PortalBranding) Validate() error {
	if p.Title != nil {
		t, err := NormalizePortalTitle(*p.Title)
		if err != nil {
			return err
		}
		p.Title = &t
	}
	if p.AccentColor != nil {
		c, err := NormalizePortalColor(*p.AccentColor, PortalBrandingFieldAccentColor)
		if err != nil {
			return err
		}
		p.AccentColor = &c
	}
	if p.PortalColor != nil {
		c, err := NormalizePortalColor(*p.PortalColor, PortalBrandingFieldPortalColor)
		if err != nil {
			return err
		}
		p.PortalColor = &c
	}
	for slot, d := range p.Display {
		if _, ok := portalBrandingDisplayColumns[slot]; !ok {
			return validate.WrapErrorWithField(errors.New("unknown branding slot"), "slot")
		}
		if d != nil && !d.IsValid() {
			return validate.WrapErrorWithField(errors.New("has a value that is not allowed"), "display")
		}
	}
	return nil
}

// TextDBMap returns the title and colour columns, nil is NULL
func (p *PortalBranding) TextDBMap() map[string]any {
	return map[string]any{
		"title":        p.Title,
		"accent_color": p.AccentColor,
		"portal_color": p.PortalColor,
	}
}

// PortalBrandingDisplayDBMap returns the display column of a slot, a nil display is NULL
func PortalBrandingDisplayDBMap(slot string, d *BrandingDisplay) (map[string]any, error) {
	column, ok := portalBrandingDisplayColumns[slot]
	if !ok {
		return nil, validate.WrapErrorWithField(errors.New("unknown branding slot"), "slot")
	}
	if d == nil {
		return map[string]any{column: nil}, nil
	}
	if !d.IsValid() {
		return nil, validate.WrapErrorWithField(errors.New("has a value that is not allowed"), "display")
	}
	blob, err := json.Marshal(d)
	if err != nil {
		return nil, errors.New(err)
	}
	return map[string]any{column: string(blob)}, nil
}

// ParsePortalBrandingDisplay reads a stored display value. A value that is
// not valid counts as not set.
func ParsePortalBrandingDisplay(raw *string) *BrandingDisplay {
	if raw == nil || *raw == "" {
		return nil
	}
	var d BrandingDisplay
	if err := json.Unmarshal([]byte(*raw), &d); err != nil || !d.IsValid() {
		return nil
	}
	return &d
}

// PortalBrandingLevel is what one level stores. An image slot is custom
// when this level has its own image. A nil field inherits.
type PortalBrandingLevel struct {
	Title                *string                     `json:"title"`
	AccentColor          *string                     `json:"accentColor"`
	PortalColor          *string                     `json:"portalColor"`
	HeaderLogo           string                      `json:"headerLogo"`
	LoginLogo            string                      `json:"loginLogo"`
	LoginSideImage       string                      `json:"loginSideImage"`
	LoginSideImageHidden *bool                       `json:"loginSideImageHidden"`
	Display              map[string]*BrandingDisplay `json:"display"`
}

// ResolvedPortalBranding is the branding a portal shows, every field
// filled. Sources names the level of each field, slot and slot display.
// AccentColor is the login color, PortalColor the color after sign in; nil
// is the built in blue.
type ResolvedPortalBranding struct {
	Title                string                     `json:"title"`
	AccentColor          *string                    `json:"accentColor"`
	PortalColor          *string                    `json:"portalColor"`
	HeaderLogo           string                     `json:"headerLogo"`
	LoginLogo            string                     `json:"loginLogo"`
	LoginSideImage       string                     `json:"loginSideImage"`
	LoginSideImageHidden bool                       `json:"loginSideImageHidden"`
	Display              map[string]BrandingDisplay `json:"display"`
	Version              string                     `json:"version"`
	Sources              map[string]string          `json:"sources"`
}

// SetSlotMode sets the mode of a slot
func (r *ResolvedPortalBranding) SetSlotMode(slot string, mode string) {
	switch slot {
	case data.BrandingSlotHeaderLogo:
		r.HeaderLogo = mode
	case data.BrandingSlotLoginLogo:
		r.LoginLogo = mode
	case data.BrandingSlotLoginSideImage:
		r.LoginSideImage = mode
	}
}

// SetSlotMode sets the mode of a slot
func (l *PortalBrandingLevel) SetSlotMode(slot string, mode string) {
	switch slot {
	case data.BrandingSlotHeaderLogo:
		l.HeaderLogo = mode
	case data.BrandingSlotLoginLogo:
		l.LoginLogo = mode
	case data.BrandingSlotLoginSideImage:
		l.LoginSideImage = mode
	}
}

// PortalBrandingView is the admin answer for one level: what it stores and
// what the portal of that level shows
type PortalBrandingView struct {
	Branding *PortalBrandingLevel    `json:"branding"`
	Resolved *ResolvedPortalBranding `json:"resolved"`
}

// ResolvePortalBrandingFields resolves title, colours, side image hidden and
// the display of every slot from the company row, then the global row, then
// the built in values. defaults gives the built in display of a slot. The
// images are resolved by the caller.
func ResolvePortalBrandingFields(
	company, global *PortalBranding,
	defaults func(slot string) BrandingDisplay,
) *ResolvedPortalBranding {
	out := &ResolvedPortalBranding{
		Title:          PortalBrandingBuiltinTitle,
		HeaderLogo:     data.BrandingModeDefault,
		LoginLogo:      data.BrandingModeDefault,
		LoginSideImage: data.BrandingModeDefault,
		Display:        map[string]BrandingDisplay{},
		Sources:        map[string]string{},
	}
	levels := []struct {
		row    *PortalBranding
		source string
	}{{company, PortalPolicySourceCompany}, {global, PortalPolicySourceGlobal}}
	pick := func(field string, has func(*PortalBranding) bool, apply func(*PortalBranding)) {
		for _, l := range levels {
			if l.row != nil && has(l.row) {
				apply(l.row)
				out.Sources[field] = l.source
				return
			}
		}
		out.Sources[field] = PortalPolicySourceBuiltin
	}
	pick(PortalBrandingFieldTitle,
		func(r *PortalBranding) bool { return r.Title != nil },
		func(r *PortalBranding) { out.Title = *r.Title })
	pick(PortalBrandingFieldAccentColor,
		func(r *PortalBranding) bool { return r.AccentColor != nil },
		func(r *PortalBranding) { c := *r.AccentColor; out.AccentColor = &c })
	// a portal color no level sets is the resolved login color, its source
	// stays built in
	pick(PortalBrandingFieldPortalColor,
		func(r *PortalBranding) bool { return r.PortalColor != nil },
		func(r *PortalBranding) { c := *r.PortalColor; out.PortalColor = &c })
	if out.PortalColor == nil && out.AccentColor != nil {
		c := *out.AccentColor
		out.PortalColor = &c
	}
	pick(PortalBrandingFieldLoginSideImageHidden,
		func(r *PortalBranding) bool { return r.LoginSideImageHidden != nil },
		func(r *PortalBranding) { out.LoginSideImageHidden = *r.LoginSideImageHidden })
	for slot := range portalBrandingDisplayColumns {
		out.Display[slot] = defaults(slot)
		pick(PortalBrandingDisplayPrefix+slot,
			func(r *PortalBranding) bool { return r.Display[slot] != nil },
			func(r *PortalBranding) { out.Display[slot] = *r.Display[slot] })
	}
	return out
}
