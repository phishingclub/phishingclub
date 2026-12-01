package model

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/vo"
)

func newTestCampaign(start, end, anonymize time.Time) *Campaign {
	group := uuid.New()
	return &Campaign{
		Name:              nullable.NewNullableWithValue(*vo.NewString64Must("c")),
		SortField:         nullable.NewNullableWithValue(*vo.NewCampaignSortFieldMust("email")),
		SortOrder:         nullable.NewNullableWithValue(*vo.NewCampaignSendingOrderMust("asc")),
		SendStartAt:       nullable.NewNullableWithValue(start),
		SendEndAt:         nullable.NewNullableWithValue(end),
		AnonymizeAt:       nullable.NewNullableWithValue(anonymize),
		TemplateID:        nullable.NewNullableWithValue(uuid.New()),
		RecipientGroupIDs: nullable.NewNullableWithValue([]*uuid.UUID{&group}),
	}
}

func TestCampaignAnonymizeAfterEnd(t *testing.T) {
	start := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(48 * time.Hour)
	before := start.Add(24 * time.Hour)
	after := end.Add(time.Hour)

	// create always enforces the rule
	if err := newTestCampaign(start, end, before).Validate(); err == nil {
		t.Fatal("anonymize before end accepted on create")
	}
	if err := newTestCampaign(start, end, after).Validate(); err != nil {
		t.Fatalf("valid campaign rejected: %v", err)
	}

	// a stored campaign with anonymize before end stays editable when the
	// update leaves the dates as they are
	c := newTestCampaign(start, end, before)
	stored := c.AnonymizeDates()
	c.Name.Set(*vo.NewString64Must("renamed"))
	if err := c.ValidateUpdate(stored); err != nil {
		t.Fatalf("unrelated edit blocked: %v", err)
	}
	// the client resends the same dates with seconds dropped
	c = newTestCampaign(start, end, before.Add(30*time.Second))
	stored = c.AnonymizeDates()
	c.AnonymizeAt.Set(before)
	if err := c.ValidateUpdate(stored); err != nil {
		t.Fatalf("same minute counted as a change: %v", err)
	}

	// changing anonymize at or the end date runs the rule
	c = newTestCampaign(start, end, before)
	stored = c.AnonymizeDates()
	c.AnonymizeAt.Set(before.Add(time.Hour))
	if err := c.ValidateUpdate(stored); err == nil {
		t.Fatal("changed anonymize at before end accepted")
	}
	c = newTestCampaign(start, end, before)
	stored = c.AnonymizeDates()
	c.SendEndAt.Set(end.Add(time.Hour))
	if err := c.ValidateUpdate(stored); err == nil {
		t.Fatal("changed end date after anonymize at accepted")
	}
	// fixing the dates is accepted
	c = newTestCampaign(start, end, before)
	stored = c.AnonymizeDates()
	c.AnonymizeAt.Set(after)
	if err := c.ValidateUpdate(stored); err != nil {
		t.Fatalf("fixed dates rejected: %v", err)
	}
}

// TestAnonymousSelfManagedLanguageCount checks the routed language count
func TestAnonymousSelfManagedLanguageCount(t *testing.T) {
	if n := RoutedLanguageCount("en", map[string]string{"a": "en", "b": "en"}); n != 1 {
		t.Fatalf("want 1, got %d", n)
	}
	if n := RoutedLanguageCount("en", map[string]string{"a": "de"}); n != 2 {
		t.Fatalf("want 2, got %d", n)
	}
	if err := AnonymousSelfManagedLanguagesError("", "en", map[string]string{"a": "de"}); err != nil {
		t.Fatalf("routing off refused: %v", err)
	}
}

func TestNormalizeTemplatePool(t *testing.T) {
	a, b := uuid.New(), uuid.New()

	// only templateID gives a pool of one
	c := &Campaign{TemplateID: nullable.NewNullableWithValue(a)}
	c.NormalizeTemplatePool()
	if pool := c.TemplatePool(); len(pool) != 1 || pool[0] != a {
		t.Fatalf("pool from templateID: got %v", pool)
	}

	// only templateIDs sets templateID to its first entry
	c = &Campaign{TemplateIDs: nullable.NewNullableWithValue([]*uuid.UUID{&b, &a})}
	c.NormalizeTemplatePool()
	if v := c.TemplateID.MustGet(); v != b {
		t.Fatalf("templateID: got %s, want %s", v, b)
	}
	if err := c.ValidateTemplatePool(); err != nil {
		t.Fatalf("valid pool refused: %v", err)
	}

	// a templateID that is not the first template is refused, not rewritten
	c = &Campaign{
		TemplateID:  nullable.NewNullableWithValue(a),
		TemplateIDs: nullable.NewNullableWithValue([]*uuid.UUID{&b, &a}),
	}
	c.NormalizeTemplatePool()
	if v := c.TemplateID.MustGet(); v != a {
		t.Fatalf("templateID rewritten: got %s, want %s", v, a)
	}
	if err := c.ValidateTemplatePool(); err == nil {
		t.Fatal("mismatched templateID accepted")
	}
}

func TestValidateTemplatePool(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	pool := func(ids ...uuid.UUID) *Campaign {
		refs := make([]*uuid.UUID, len(ids))
		for i := range ids {
			refs[i] = &ids[i]
		}
		c := &Campaign{TemplateIDs: nullable.NewNullableWithValue(refs)}
		c.NormalizeTemplatePool()
		return c
	}
	if err := pool(a, b, a).ValidateTemplatePool(); err == nil {
		t.Fatal("duplicate template accepted")
	}
	empty := &Campaign{TemplateIDs: nullable.NewNullableWithValue([]*uuid.UUID{})}
	if err := empty.ValidateTemplatePool(); err == nil {
		t.Fatal("empty pool accepted")
	}
	big := make([]uuid.UUID, MaxCampaignTemplates+1)
	for i := range big {
		big[i] = uuid.New()
	}
	if err := pool(big...).ValidateTemplatePool(); err == nil {
		t.Fatal("pool over the limit accepted")
	}
	if err := pool(big[:MaxCampaignTemplates]...).ValidateTemplatePool(); err != nil {
		t.Fatalf("pool at the limit refused: %v", err)
	}
	// templateID must be the first entry
	c := pool(a, b)
	c.TemplateID.Set(b)
	if err := c.ValidateTemplatePool(); err == nil {
		t.Fatal("templateID not first accepted")
	}
}

// TestCampaignCloseNow checks CloseNow brings a later close time forward, keeps
// an earlier one and refuses a closed campaign
func TestCampaignCloseNow(t *testing.T) {
	later := &Campaign{}
	later.CloseAt.Set(time.Now().Add(72 * time.Hour))
	if err := later.CloseNow(); err != nil || later.CloseAt.MustGet().After(time.Now()) {
		t.Fatalf("a later close time was not brought forward: %v", err)
	}
	earlier := &Campaign{}
	past := time.Now().Add(-time.Hour).UTC()
	earlier.CloseAt.Set(past)
	if err := earlier.CloseNow(); err != nil || !earlier.CloseAt.MustGet().Equal(past) {
		t.Fatalf("an earlier close time was changed: %v", err)
	}
	closed := &Campaign{}
	closed.ClosedAt.Set(time.Now())
	if err := closed.CloseNow(); err == nil {
		t.Fatal("a closed campaign was not refused")
	}
}
