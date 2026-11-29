package dbengine

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// TestIsEventInsert checks the insert lock matches the campaign events table
// however a create names it, and no other table
func TestIsEventInsert(t *testing.T) {
	cases := map[string]bool{
		"campaign_events":              true,
		"campaign_events AS e":         true,
		"campaign_events e":            true,
		`"campaign_events"`:            true,
		"`campaign_events`":            true,
		`"public"."campaign_events"`:   true,
		"public.campaign_events AS ev": true,
		" Campaign_Events ":            true,
		"campaign_events_archive":      false,
		"campaign_recipients":          false,
		"events":                       false,
		"":                             false,
	}
	for table, want := range cases {
		if got := isEventInsert(&gorm.Statement{Table: table}); got != want {
			t.Errorf("table %q: got %v, want %v", table, got, want)
		}
	}
	// a model of the table takes the lock whatever table text is set
	stmt := &gorm.Statement{Table: "other", Schema: &schema.Schema{Table: "campaign_events"}}
	if !isEventInsert(stmt) {
		t.Error("a create with the campaign events schema must take the lock")
	}
}

// rawEventInsertPatterns find code that would add campaign events without
// the gorm create callback, or name the table in a way a reader of the code
// could miss: a raw INSERT, or a Table call with a schema, an alias or a
// joined name
var rawEventInsertPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)insert\s+(?:or\s+\w+\s+)?into[^;]{0,60}?(?:campaign_events|CAMPAIGN_EVENT_TABLE)`),
	regexp.MustCompile("(?s)Table\\(\\s*(?:\"[^\"]*\\bcampaign_events\\b[^\"]*\"|`[^`]*\\bcampaign_events\\b[^`]*`)"),
	regexp.MustCompile(`(?s)Table\(\s*(?:database\.)?CAMPAIGN_EVENT_TABLE\s*\+`),
	regexp.MustCompile(`(?s)Table\([^)]*\+\s*(?:database\.)?CAMPAIGN_EVENT_TABLE`),
}

// plainEventTable is the one Table call text the second pattern allows
var plainEventTable = regexp.MustCompile("Table\\(\\s*(?:\"campaign_events\"|`campaign_events`)\\s*\\)")

// TestNoRawEventInserts scans the source of the application, tests left out,
// for campaign event inserts that would not take the event insert lock, see
// RegisterEventInsertLock
func TestNoRawEventInserts(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("backend root not found at %s: %v", root, err)
	}
	skipDirs := map[string]bool{"vendor": true, "frontend": true, "node_modules": true, ".dev": true, ".dev-air": true, ".git": true}
	scanned := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		text := string(src)
		for _, re := range rawEventInsertPatterns {
			for _, loc := range re.FindAllStringIndex(text, -1) {
				match := text[loc[0]:loc[1]]
				if plainEventTable.MatchString(text[loc[0]:min(len(text), loc[1]+2)]) {
					continue
				}
				rel, _ := filepath.Rel(root, path)
				line := strings.Count(text[:loc[0]], "\n") + 1
				t.Errorf("%s:%d: %q bypasses the campaign event insert lock or hides the table name", rel, line, match)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 {
		t.Fatalf("only %d source files scanned, the walk did not find the code", scanned)
	}
}

// TestNoRawEventInsertsPatterns checks the patterns find the forms they are
// for and pass the plain ones
func TestNoRawEventInsertsPatterns(t *testing.T) {
	bad := []string{
		`db.Exec("INSERT INTO campaign_events (id) VALUES (?)", id)`,
		"db.Exec(`insert into \"public\".\"campaign_events\" (id) values ($1)`)",
		`db.Exec("INSERT OR IGNORE INTO campaign_events (id) VALUES (?)")`,
		`db.Exec("INSERT INTO " + database.CAMPAIGN_EVENT_TABLE + " (id) VALUES (?)")`,
		`db.Table("campaign_events AS e").Create(row)`,
		`db.Table("public.campaign_events").Create(row)`,
		`db.Table(database.CAMPAIGN_EVENT_TABLE + " e").Create(row)`,
		`db.Table("public." + database.CAMPAIGN_EVENT_TABLE).Create(row)`,
	}
	for _, src := range bad {
		found := false
		for _, re := range rawEventInsertPatterns {
			if loc := re.FindStringIndex(src); loc != nil && !plainEventTable.MatchString(src[loc[0]:min(len(src), loc[1]+2)]) {
				found = true
			}
		}
		if !found {
			t.Errorf("not found: %s", src)
		}
	}
	good := []string{
		`db.Table("campaign_events").Where("id = ?", id).Find(&rows)`,
		`db.Table(database.CAMPAIGN_EVENT_TABLE).Where("id = ?", id)`,
		`db.Model(&database.CampaignEvent{}).Create(row)`,
		`db.Exec("UPDATE campaign_events SET data = ?", x)`,
	}
	for _, src := range good {
		for _, re := range rawEventInsertPatterns {
			if loc := re.FindStringIndex(src); loc != nil && !plainEventTable.MatchString(src[loc[0]:min(len(src), loc[1]+2)]) {
				t.Errorf("found in plain code: %s", src)
			}
		}
	}
}
