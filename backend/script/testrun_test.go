package script

import "testing"

// TestRunTestCapture proves RunTest records log/info/emitEvent instead of
// applying them, and captures an uncaught error.
func TestRunTestCapture(t *testing.T) {
	r := newTestRunner()
	res := r.RunTest(`
		log('a log', { x: 1 });
		info('an info');
		emitEvent('campaign_recipient_submitted_data', { token: hmac.sha256('k', 'm') });
	`, EventContext{Event: "campaign_recipient_submitted_data", CampaignName: "Demo"})

	if !res.OK {
		t.Fatalf("expected ok, got error %q", res.Error)
	}
	// ordered run log: log, info, event(emitEvent), done
	types := []string{}
	for _, e := range res.Entries {
		types = append(types, e.Type)
	}
	if len(res.Entries) != 4 ||
		res.Entries[0].Type != "log" || res.Entries[0].Message != "a log" ||
		res.Entries[1].Type != "info" ||
		res.Entries[2].Type != "event" || res.Entries[2].Key != "campaign_recipient_submitted_data" ||
		res.Entries[3].Type != "done" {
		t.Fatalf("entries = %+v (types %v)", res.Entries, types)
	}
	if v, _ := res.Entries[2].Value.(map[string]interface{}); v["token"] == "" || v["token"] == nil {
		t.Fatalf("emitEvent data not captured: %+v", res.Entries[2].Value)
	}

	// an uncaught throw is captured, not panicked
	bad := r.RunTest(`throw new Error('nope');`, EventContext{})
	if bad.OK || bad.ErrorPhase != "exception" || bad.Error == "" {
		t.Fatalf("expected captured exception, got %+v", bad)
	}
}

// TestTestCaptureCapped proves a looping test script cannot grow the run log
// without bound.
func TestTestCaptureCapped(t *testing.T) {
	r := newTestRunner()
	res := r.RunTest(`for (var i = 0; i < 100000; i++) { log('x'); }`, EventContext{})
	if len(res.Entries) > maxTestEntries+2 {
		t.Fatalf("captured %d entries, want <= %d", len(res.Entries), maxTestEntries+2)
	}
}
