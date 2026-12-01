package model

import (
	"testing"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
)

func langRow(code string, email bool, before, landing, after bool) *CampaignTemplateLanguage {
	l := &CampaignTemplateLanguage{Language: code}
	set := func(on bool) nullable.Nullable[uuid.UUID] {
		if on {
			return nullable.NewNullableWithValue(uuid.New())
		}
		return nullable.Nullable[uuid.UUID]{}
	}
	l.EmailID = set(email)
	l.BeforeLandingPageID = set(before)
	l.LandingPageID = set(landing)
	l.AfterLandingPageID = set(after)
	return l
}

func TestValidateTemplateLanguages(t *testing.T) {
	stages := TemplateStages{LandingPage: true, AfterLandingPage: true}
	if err := ValidateTemplateLanguages("en", stages, []*CampaignTemplateLanguage{
		langRow("de", true, false, true, true),
		langRow(" DA ", true, false, true, true),
	}); err != nil {
		t.Fatalf("valid rows refused: %v", err)
	}
	bad := map[string][]*CampaignTemplateLanguage{
		"unknown code":          {langRow("xx", true, false, true, true)},
		"region code":           {langRow("pt-br", true, false, true, true)},
		"template language":     {langRow("en", true, false, true, true)},
		"no email":              {langRow("de", false, false, true, true)},
		"missing page stage":    {langRow("de", true, false, true, false)},
		"page on a proxy stage": {langRow("de", true, true, true, true)},
		"duplicate":             {langRow("de", true, false, true, true), langRow("DE", true, false, true, true)},
	}
	for name, rows := range bad {
		if err := ValidateTemplateLanguages("en", stages, rows); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := ValidateTemplateLanguages("", stages, []*CampaignTemplateLanguage{langRow("de", true, false, true, true)}); err == nil {
		t.Error("rows without a template language accepted")
	}
	if err := ValidateTemplateLanguages("", stages, nil); err != nil {
		t.Errorf("no rows and no template language refused: %v", err)
	}
	// usability follows the stages of the template
	row := langRow("de", true, false, true, false)
	if stages.Usable(row) {
		t.Error("row without the after page is usable")
	}
	if !(TemplateStages{LandingPage: true}).Usable(row) {
		t.Error("row with every page stage is not usable")
	}
}
