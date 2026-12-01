package service

import (
	"testing"

	"github.com/phishingclub/phishingclub/database"
)

// res builds an installed resource provenance row with a recorded baseline hash,
// the only field reconcileConflicts reads.
func res(baseline string) *database.InstalledResource {
	return &database.InstalledResource{InstalledContentHash: baseline}
}

// TestReconcileConflicts walks every combination of the three way inputs and
// asserts a conflict is raised ONLY when the upstream content changed AND the
// local entity drifted from the recorded baseline. An item without content, an
// added (unmatched) item and a dropped resource must never be flagged.
func TestReconcileConflicts(t *testing.T) {
	const (
		baseline = "base"
		upNew    = "upstream-new"
		curEdit  = "local-edited"
	)
	cases := []struct {
		name string
		// the single package item under test
		match      string
		hasContent bool
		upstreamFP string
		// the installed resource, nil when the item is unmatched (added)
		matched   bool
		currentFP string
		// whether this item (match) should be present in currents under a different
		// key, to model a dropped resource (a current with no item of its own)
		droppedOnly  bool
		wantConflict bool
	}{
		{
			name:  "upstream unchanged, local unchanged -> no conflict",
			match: "A", hasContent: true, upstreamFP: baseline,
			matched: true, currentFP: baseline, wantConflict: false,
		},
		{
			name:  "upstream changed only -> no conflict (applied silently)",
			match: "A", hasContent: true, upstreamFP: upNew,
			matched: true, currentFP: baseline, wantConflict: false,
		},
		{
			name:  "local edited only -> no conflict (kept)",
			match: "A", hasContent: true, upstreamFP: baseline,
			matched: true, currentFP: curEdit, wantConflict: false,
		},
		{
			name:  "both changed -> conflict",
			match: "A", hasContent: true, upstreamFP: upNew,
			matched: true, currentFP: curEdit, wantConflict: true,
		},
		{
			name:  "both changed but no content -> no conflict (skipped)",
			match: "A", hasContent: false, upstreamFP: upNew,
			matched: true, currentFP: curEdit, wantConflict: false,
		},
		{
			name:  "both changed but unmatched (added) -> no conflict",
			match: "A", hasContent: true, upstreamFP: upNew,
			matched: false, currentFP: curEdit, wantConflict: false,
		},
		{
			name:  "dropped resource (current with no item) -> no conflict",
			match: "A", hasContent: true, upstreamFP: upNew,
			droppedOnly: true, currentFP: curEdit, wantConflict: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := []reconcileItem{{
				match:      tc.match,
				hasContent: tc.hasContent,
				upstreamFP: tc.upstreamFP,
			}}
			currents := map[string]reconcileCurrent{}
			if tc.droppedOnly {
				// a resource the new version no longer declares: it lives in currents
				// under its own key but no item names it, so reconcileConflicts (which
				// iterates items) must never consider it.
				currents["dropped-key"] = reconcileCurrent{
					res: res(baseline), currentFP: tc.currentFP, currentName: "Dropped",
				}
			} else if tc.matched {
				currents[tc.match] = reconcileCurrent{
					res: res(baseline), currentFP: tc.currentFP, currentName: tc.match,
				}
			}
			got := reconcileConflicts("page", items, currents)
			if tc.wantConflict && len(got) != 1 {
				t.Fatalf("expected exactly 1 conflict, got %d (%+v)", len(got), got)
			}
			if !tc.wantConflict && len(got) != 0 {
				t.Fatalf("expected no conflict, got %d (%+v)", len(got), got)
			}
			if tc.wantConflict {
				if got[0].ResourceType != "page" || got[0].SourceName != tc.match {
					t.Fatalf("conflict carries wrong identity: %+v", got[0])
				}
			}
		})
	}
}

// TestReconcileConflictsMultiple proves the conflict pass collects a conflict per
// resource both edited and changed across a set, leaving untouched ones out.
func TestReconcileConflictsMultiple(t *testing.T) {
	const baseline = "base"
	items := []reconcileItem{
		{match: "clean", hasContent: true, upstreamFP: baseline},        // neither side changed
		{match: "upstreamOnly", hasContent: true, upstreamFP: "up-new"}, // upstream only
		{match: "localOnly", hasContent: true, upstreamFP: baseline},    // local only
		{match: "conflict1", hasContent: true, upstreamFP: "up-new"},    // both
		{match: "conflict2", hasContent: true, upstreamFP: "up-new"},    // both
	}
	currents := map[string]reconcileCurrent{
		"clean":        {res: res(baseline), currentFP: baseline},
		"upstreamOnly": {res: res(baseline), currentFP: baseline},
		"localOnly":    {res: res(baseline), currentFP: "edited"},
		"conflict1":    {res: res(baseline), currentFP: "edited"},
		"conflict2":    {res: res(baseline), currentFP: "edited"},
	}
	got := reconcileConflicts("page", items, currents)
	if len(got) != 2 {
		t.Fatalf("expected 2 conflicts, got %d (%+v)", len(got), got)
	}
	seen := map[string]bool{}
	for _, c := range got {
		seen[c.SourceName] = true
	}
	if !seen["conflict1"] || !seen["conflict2"] {
		t.Fatalf("expected conflict1 and conflict2, got %+v", got)
	}
}

// TestUnresolvedConflicts checks that only conflicts without a resolution key
// remain, so the conflict pass stops the update with nothing changed when any are
// left unanswered.
func TestUnresolvedConflicts(t *testing.T) {
	conflicts := []UpdateConflict{
		{ResourceType: "page", SourceName: "Login"},
		{ResourceType: "email", SourceName: "Welcome"},
	}
	// nothing resolved -> both unresolved
	if got := unresolvedConflicts(conflicts, nil); len(got) != 2 {
		t.Fatalf("expected 2 unresolved, got %d", len(got))
	}
	// one resolved -> one unresolved
	got := unresolvedConflicts(conflicts, map[string]string{"page:Login": resolveKeep})
	if len(got) != 1 || got[0].SourceName != "Welcome" {
		t.Fatalf("expected only email Welcome unresolved, got %+v", got)
	}
	// all resolved -> none
	all := map[string]string{"page:Login": resolveKeep, "email:Welcome": resolveOverwrite}
	if got := unresolvedConflicts(conflicts, all); len(got) != 0 {
		t.Fatalf("expected 0 unresolved, got %d", len(got))
	}
}
