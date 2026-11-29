package service

import (
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/testdb"
)

// TestTemplateUpdatesConcurrent saves the languages of one template from
// several connections at once, many times: every save succeeds and the
// stored rows are the set of one save, never a mix and never a duplicate
// language. On postgres the stored page read of an update locks the template
// row, so an update reads what the one before it stored.
func TestTemplateUpdatesConcurrent(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	f := newTemplateLanguageFixture(t)
	id := f.createTemplate(f.languageTemplate(&f.c1, f.row("de", &f.c1)))
	sets := [][]string{{"de", "fr"}, {"de", "it"}, {"da", "fr"}, {"nl"}}
	rows := make([][]*model.CampaignTemplateLanguage, len(sets))
	for i, set := range sets {
		for _, code := range set {
			rows[i] = append(rows[i], f.row(code, &f.c1))
		}
	}
	for round := 0; round < 10; round++ {
		var wg sync.WaitGroup
		errs := make([]error, len(sets))
		for i := range sets {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				errs[i] = f.repo.UpdateByID(f.ctx, &id, &model.CampaignTemplate{
					Languages: nullable.NewNullableWithValue(rows[i]),
				})
			}(i)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d save %d: %v", round, i, err)
			}
		}
		got := codes(f.storedLanguages(id))
		ok := false
		for _, set := range sets {
			sorted := append([]string(nil), set...)
			if got == joinSorted(sorted) {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("round %d stored %q, not one of the saves", round, got)
		}
	}
}

func joinSorted(codes []string) string {
	sort.Strings(codes)
	return strings.Join(codes, ",")
}
