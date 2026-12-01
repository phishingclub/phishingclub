package service

import (
	"testing"

	"github.com/phishingclub/phishingclub/database"
)

// TestAssetRemovalOrder checks that an asset is deleted before the lists of
// the same package, so a failed asset delete leaves its lists in place.
func TestAssetRemovalOrder(t *testing.T) {
	rows := []*database.InstalledResource{
		{ResourceType: "asset", SourceName: "a.js"},
		{ResourceType: "allowdeny", SourceName: "Office"},
	}
	got := removalOrder(rows)
	if got[0].ResourceType != "asset" || got[1].ResourceType != "allowdeny" {
		t.Fatalf("order = %s, %s", got[0].ResourceType, got[1].ResourceType)
	}
}
