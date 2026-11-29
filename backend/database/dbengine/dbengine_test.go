package dbengine

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
)

// TestSetActiveRefusesOtherEngine checks that a process keeps the engine it
// opened first and that only the name is kept, not the dialector
func TestSetActiveRefusesOtherEngine(t *testing.T) {
	activeMu.Lock()
	prev := active
	active = ""
	activeMu.Unlock()
	t.Cleanup(func() {
		activeMu.Lock()
		active = prev
		activeMu.Unlock()
	})

	if Active().Name() != "sqlite" || IsPostgres() {
		t.Fatalf("the engine before any open must be sqlite")
	}
	opened := NewPostgres(postgres.Config{DSN: "host=localhost"})
	if err := SetActive(opened); err != nil {
		t.Fatalf("first engine: %v", err)
	}
	if err := SetActive(opened); err != nil {
		t.Fatalf("the same engine again: %v", err)
	}
	if err := SetActive(sqlite.Open(":memory:")); !errors.Is(err, ErrOtherEngine) {
		t.Fatalf("another engine: %v, want ErrOtherEngine", err)
	}
	if !IsPostgres() {
		t.Fatalf("the refused engine must not replace the first")
	}
	d, ok := Active().(postgres.Dialector)
	if !ok {
		t.Fatalf("active is %T, want a plain postgres dialector", Active())
	}
	if d.Conn != nil || d.DSN != "" {
		t.Fatalf("active must hold no connection and no DSN")
	}
	if got := quoted(d); got != `"t"` {
		t.Fatalf("quote %s", got)
	}
}

func quoted(d postgres.Dialector) string {
	var b strings.Builder
	d.QuoteTo(&b, "t")
	return b.String()
}
