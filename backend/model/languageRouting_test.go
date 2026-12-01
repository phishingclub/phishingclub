package model

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/errs"
)

// TestNormalizeLanguageRoutesRefusesLongRawInput checks a key or code far over
// the limit is refused before it is normalized, and a key at the limit with
// spaces around it is still taken
func TestNormalizeLanguageRoutesRefusesLongRawInput(t *testing.T) {
	if _, err := NormalizeLanguageRoutes(map[string]string{strings.Repeat("a", 1<<20): "de"}); err == nil {
		t.Fatal("a very long key was taken")
	}
	if _, err := NormalizeLanguageRoutes(map[string]string{"Germany": strings.Repeat("d", 1<<20)}); err == nil {
		t.Fatal("a very long code was taken")
	}
	key := "  " + strings.Repeat("ä", MaxLanguageRouteKeyLength) + "  "
	got, err := NormalizeLanguageRoutes(map[string]string{key: "de"})
	if err != nil || len(got) != 1 {
		t.Fatalf("a key at the limit was refused: %v", err)
	}
	if _, err := NormalizeLanguageRoutes(map[string]string{strings.Repeat("a", MaxLanguageRouteKeyLength+1): "de"}); err == nil {
		t.Fatal("a key one over the limit was taken")
	}
}

func routingCampaign(routeBy, def string, routes map[string]string) *Campaign {
	c := &Campaign{}
	if routeBy != "-" {
		c.LanguageRouteBy = nullable.NewNullableWithValue(routeBy)
	}
	if def != "-" {
		c.LanguageDefault = nullable.NewNullableWithValue(def)
	}
	if routes != nil {
		c.LanguageRoutes = nullable.NewNullableWithValue(routes)
	}
	return c
}

func TestLanguageRoutingValidate(t *testing.T) {
	ok := []*Campaign{
		routingCampaign("-", "-", nil),
		routingCampaign("", "", nil),
		routingCampaign("country", "en", nil),
		routingCampaign("city", "de", map[string]string{"Berlin": "de"}),
		routingCampaign("department", "en", map[string]string{}),
		routingCampaign("position", "en", map[string]string{"cto": "en"}),
		routingCampaign("misc", "en", map[string]string{"x": "da"}),
		routingCampaign("country", " DE ", map[string]string{"Austria": "DE"}),
	}
	for i, c := range ok {
		if err := c.ValidateLanguageRouting(); err != nil {
			t.Errorf("case %d: %v", i, err)
		}
	}
	bad := map[string]*Campaign{
		"unknown field":         routingCampaign("email", "en", nil),
		"field from mix list":   routingCampaign("none", "en", nil),
		"no default":            routingCampaign("country", "", nil),
		"default not set":       routingCampaign("country", "-", nil),
		"unknown default":       routingCampaign("country", "xx", nil),
		"region default":        routingCampaign("country", "pt-br", nil),
		"unknown route code":    routingCampaign("country", "en", map[string]string{"Denmark": "dk"}),
		"empty key":             routingCampaign("country", "en", map[string]string{"  ": "da"}),
		"duplicate after norm":  routingCampaign("country", "en", map[string]string{"Denmark": "da", " denmark ": "da"}),
		"duplicate nfd":         routingCampaign("country", "en", map[string]string{"Dänemark": "da", "Da\u0308nemark": "da"}),
		"key too long":          routingCampaign("country", "en", map[string]string{strings.Repeat("a", 128): "da"}),
		"default without field": routingCampaign("-", "en", nil),
		"routes without field":  routingCampaign("-", "-", map[string]string{"a": "en"}),
	}
	for name, c := range bad {
		if err := c.ValidateLanguageRouting(); !errors.As(err, new(errs.ValidationError)) {
			t.Errorf("%s: want validation error, got %v", name, err)
		}
	}
	// at most 500 values
	many := map[string]string{}
	for i := 0; i < MaxLanguageRoutes; i++ {
		many[fmt.Sprintf("v%d", i)] = "en"
	}
	if err := routingCampaign("country", "en", many).ValidateLanguageRouting(); err != nil {
		t.Errorf("500 routes refused: %v", err)
	}
	many["one more"] = "en"
	if err := routingCampaign("country", "en", many).ValidateLanguageRouting(); err == nil {
		t.Error("501 routes accepted")
	}
	// a key of 127 characters, counted as characters not bytes
	if err := routingCampaign("country", "en", map[string]string{strings.Repeat("ä", 127): "de"}).ValidateLanguageRouting(); err != nil {
		t.Errorf("127 character key refused: %v", err)
	}
}

func TestLanguageRoutingNormalizesAndClears(t *testing.T) {
	c := routingCampaign("country", "DA", map[string]string{"  DENMARK ": "DA", "Germany": "de"})
	if err := c.ValidateLanguageRouting(); err != nil {
		t.Fatal(err)
	}
	routes := c.LanguageRoutes.MustGet()
	if len(routes) != 2 || routes["denmark"] != "da" || routes["germany"] != "de" {
		t.Fatalf("routes not normalized: %v", routes)
	}
	if c.LanguageDefault.MustGet() != "da" {
		t.Fatalf("default not normalized: %q", c.LanguageDefault.MustGet())
	}
	// off clears the default and the routes
	off := routingCampaign("", "de", map[string]string{"Germany": "de"})
	if err := off.ValidateLanguageRouting(); err != nil {
		t.Fatal(err)
	}
	if off.LanguageDefault.MustGet() != "" || len(off.LanguageRoutes.MustGet()) != 0 {
		t.Fatalf("off kept routing: %q %v", off.LanguageDefault.MustGet(), off.LanguageRoutes.MustGet())
	}
	m := off.ToDBMap()
	if m["language_route_by"] != "" || m["language_default"] != "" {
		t.Fatalf("db map: %v %v", m["language_route_by"], m["language_default"])
	}
}
