package controller

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
)

// TestAttachmentSortColumns checks that every sort the attachments page can
// ask for is a column the repository allows, and that the two flag columns
// sort by their value
func TestAttachmentSortColumns(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "attachments.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.Attachment{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rows := []struct {
		name     string
		embedded bool
		calendar bool
	}{
		{"a", true, false},
		{"b", false, true},
	}
	for _, r := range rows {
		id := uuid.New()
		if err := db.Create(&database.Attachment{
			ID: &id, CreatedAt: &now, UpdatedAt: &now,
			Name: r.name, Filename: r.name + ".txt",
			EmbeddedContent: r.embedded, SendAsCalendar: r.calendar,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	repo := &repository.Attachment{DB: db}
	list := func(sortBy string, desc bool) []string {
		q := &vo.QueryArgs{OrderBy: sortBy, Desc: desc}
		q.RemapOrderBy(AttachmentColumnsMap)
		if q.OrderBy == "" {
			t.Fatalf("%q is not in the sort map", sortBy)
		}
		res, err := repo.GetAllByContext(context.Background(), nil, q)
		if err != nil {
			t.Fatalf("sort by %q: %v", sortBy, err)
		}
		names := []string{}
		for _, a := range res.Rows {
			names = append(names, a.Name.MustGet().String())
		}
		return names
	}
	// the names the attachments page sends, its column titles in lower case
	for key := range AttachmentColumnsMap {
		list(key, false)
	}
	if got := list("embedded content", true); len(got) != 2 || got[0] != "a" {
		t.Fatalf("embedded content desc %v, want a first", got)
	}
	if got := list("send as calendar", true); len(got) != 2 || got[0] != "b" {
		t.Fatalf("send as calendar desc %v, want b first", got)
	}
}
