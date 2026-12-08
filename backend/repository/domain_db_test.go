package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
)

// TestDomainSubsetPagesStable checks paging the domain subset by a sort
// value many rows share reads every domain once, ordered by name within
// the same value
func TestDomainSubsetPagesStable(t *testing.T) {
	db := newProgramTestDB(t, testdb.AutoMigrate(&database.Company{}, &database.Domain{}))
	ctx := context.Background()
	now := time.Now().UTC()
	const portals = 130
	for i := 0; i < portals+20; i++ {
		typ := "portal"
		if i >= portals {
			typ = "regular"
		}
		// names out of insert order
		name := fmt.Sprintf("d%03d.example.test", (i*37)%(portals+20))
		if err := db.Create(&database.Domain{
			ID: uuid.New(), CreatedAt: &now, UpdatedAt: &now, Name: name, Type: typ,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	repo := &Domain{DB: db}
	seen := map[string]int{}
	var last string
	for page := 0; page < 10; page++ {
		res, err := repo.GetAllSubset(ctx, nil, &DomainOption{QueryArgs: &vo.QueryArgs{
			Offset: page * 50, Limit: 50, OrderBy: "type",
		}})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range res.Rows {
			n := d.Name
			seen[n]++
			if d.Type == "portal" {
				if last != "" && n < last {
					t.Fatalf("portal domains not by name: %s after %s", n, last)
				}
				last = n
			}
		}
		if !res.HasNextPage {
			break
		}
	}
	if len(seen) != portals+20 {
		t.Fatalf("read %d domains, want %d", len(seen), portals+20)
	}
	for n, c := range seen {
		if c != 1 {
			t.Fatalf("%s read %d times", n, c)
		}
	}
}
