package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/embedded"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/wneessen/go-mail"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// with a time zone the send start and end become the first and last delivery
// day's local hours, also when the hours cross UTC midnight and a clock change
// falls inside the range
func TestUpdateSchedulesCampaignStartAndEndDates_TimeZone(t *testing.T) {
	tz := vo.NewCampaignTimeZoneMust("America/Los_Angeles")
	loc := tz.Location()
	c := &model.Campaign{}
	// Sat 6 Mar to Sat 20 Mar 2027, clocks go forward Sun 14 Mar
	c.SendStartAt = nullable.NewNullableWithValue(time.Date(2027, 3, 6, 9, 0, 0, 0, loc))
	c.SendEndAt = nullable.NewNullableWithValue(time.Date(2027, 3, 20, 17, 0, 0, 0, loc))
	c.ConstraintWeekDays = nullable.NewNullableWithValue(*vo.NewCampaignWeekDaysMust(62))
	c.ConstraintStartTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("09:00"))
	c.ConstraintEndTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("17:00"))
	c.ConstraintTimeZone = nullable.NewNullableWithValue(*tz)
	if err := (&Campaign{}).updateSchedulesCampaignStartAndEndDates(c); err != nil {
		t.Fatal(err)
	}
	if got, want := c.SendStartAt.MustGet(), time.Date(2027, 3, 8, 9, 0, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("start: got %v want %v", got.In(loc), want)
	}
	if got, want := c.SendEndAt.MustGet(), time.Date(2027, 3, 19, 17, 0, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("end: got %v want %v", got.In(loc), want)
	}
	// no selected day in range is an error, not a zero date
	c.SendStartAt = nullable.NewNullableWithValue(time.Date(2027, 3, 6, 9, 0, 0, 0, loc))
	c.SendEndAt = nullable.NewNullableWithValue(time.Date(2027, 3, 7, 17, 0, 0, 0, loc))
	if err := (&Campaign{}).updateSchedulesCampaignStartAndEndDates(c); err == nil {
		t.Fatal("expected an error when no selected day is in range")
	}
}

// the day and hour errors are the plain ones, also with a time zone
func TestUpdateSchedulesCampaignStartAndEndDates_Errors(t *testing.T) {
	tz := vo.NewCampaignTimeZoneMust("Europe/Copenhagen")
	loc := tz.Location()
	c := &model.Campaign{}
	c.SendStartAt = nullable.NewNullableWithValue(time.Date(2026, 12, 1, 9, 0, 0, 0, loc))
	c.SendEndAt = nullable.NewNullableWithValue(time.Date(2026, 12, 4, 17, 0, 0, 0, loc))
	c.ConstraintWeekDays = nullable.NewNullableWithValue(*vo.NewCampaignWeekDaysMust(62))
	c.ConstraintStartTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("17:00"))
	c.ConstraintEndTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("09:00"))
	c.ConstraintTimeZone = nullable.NewNullableWithValue(*tz)
	err := (&Campaign{}).updateSchedulesCampaignStartAndEndDates(c)
	if err == nil || !strings.Contains(err.Error(), "end time must be after start time") {
		t.Fatalf("want the end after start error, got %v", err)
	}
}

// resume never places a send after the end of the resume window, even when the
// last delivery day's hours run past it
func TestConstrainedSendTimes_ClampsToEnd(t *testing.T) {
	tz := vo.NewCampaignTimeZoneMust("America/Los_Angeles")
	loc := tz.Location()
	start := time.Date(2026, 11, 16, 9, 0, 0, 0, loc)
	end := time.Date(2026, 11, 18, 10, 0, 0, 0, loc) // Wed 10:00, hours run to 17:00
	slots, err := model.DailySlots(start, end, []int{1, 2, 3}, *vo.NewCampaignTimeConstraintMust("09:00"), *vo.NewCampaignTimeConstraintMust("17:00"), tz)
	if err != nil {
		t.Fatal(err)
	}
	for _, ts := range constrainedSendTimes(50, start, end, slots, 30, 30) {
		if ts.After(end) || ts.Before(start) {
			t.Fatalf("send %v outside [%v, %v]", ts.In(loc), start, end)
		}
	}
}

// spreadSendTimes must place every recipient inside the window, in order, with
// the first at the start and the last at the end when there is no jitter. Resume
// relies on this to pace the remaining recipients over the new window instead of
// firing them all at once.
func TestSpreadSendTimes(t *testing.T) {
	start := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	end := time.Date(2026, 1, 1, 17, 0, 0, 0, time.UTC)

	t.Run("single recipient sends at the start", func(t *testing.T) {
		got := spreadSendTimes(1, start, end, 0, 0)
		if len(got) != 1 {
			t.Fatalf("want 1 time, got %d", len(got))
		}
		if !got[0].Equal(start) {
			t.Fatalf("want %s, got %s", start, got[0])
		}
	})

	t.Run("even spread stays in order and inside the window", func(t *testing.T) {
		const n = 5
		got := spreadSendTimes(n, start, end, 0, 0)
		if len(got) != n {
			t.Fatalf("want %d times, got %d", n, len(got))
		}
		if !got[0].Equal(start) {
			t.Fatalf("first: want %s, got %s", start, got[0])
		}
		if !got[n-1].Equal(end) {
			t.Fatalf("last: want %s, got %s", end, got[n-1])
		}
		for i := 1; i < n; i++ {
			if got[i].Before(got[i-1]) {
				t.Fatalf("time %d (%s) is before previous (%s)", i, got[i], got[i-1])
			}
			if got[i].Before(start) || got[i].After(end) {
				t.Fatalf("time %d (%s) outside window", i, got[i])
			}
		}
	})

	t.Run("jitter never escapes the window", func(t *testing.T) {
		got := spreadSendTimes(20, start, end, -30, 30)
		for i, ts := range got {
			if ts.Before(start) || ts.After(end) {
				t.Fatalf("jittered time %d (%s) outside window [%s, %s]", i, ts, start, end)
			}
		}
	})
}

// constrainedSendTimes is the Daily Slots schedule used by resume: every send
// must land on a selected week day and inside the daily time window, in order.
func TestConstrainedSendTimes(t *testing.T) {
	// a Monday
	start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 1, 9, 23, 59, 0, 0, time.UTC) // the Friday
	weekDays := vo.NewCampaignWeekDaysMust(62).AsSlice() // Mon..Fri
	dayStart := vo.NewCampaignTimeConstraintMust("09:00")
	dayEnd := vo.NewCampaignTimeConstraintMust("17:00")

	slots, err := model.DailySlots(start, end, weekDays, *dayStart, *dayEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := constrainedSendTimes(10, start, end, slots, 0, 0)
	if len(got) != 10 {
		t.Fatalf("want 10 times, got %d", len(got))
	}
	for i, ts := range got {
		wd := int(ts.Weekday())
		if wd < 1 || wd > 5 {
			t.Fatalf("time %d (%s) is not on a weekday Mon-Fri", i, ts)
		}
		mins := ts.Hour()*60 + ts.Minute()
		if mins < 9*60 || mins > 17*60 {
			t.Fatalf("time %d (%s) is outside the 09:00-17:00 daily window", i, ts)
		}
		if i > 0 && ts.Before(got[i-1]) {
			t.Fatalf("time %d (%s) is before the previous (%s)", i, ts, got[i-1])
		}
	}
}

// a degenerate window (no matching week day in range) must not divide by zero or
// loop forever; it falls back to an even spread inside the window.
func TestConstrainedSendTimes_DegenerateFallsBack(t *testing.T) {
	// a Saturday to a Sunday, but only Monday selected
	start := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 1, 4, 23, 59, 0, 0, time.UTC)
	weekDays := vo.NewCampaignWeekDaysMust(2).AsSlice() // Monday only
	dayStart := vo.NewCampaignTimeConstraintMust("09:00")
	dayEnd := vo.NewCampaignTimeConstraintMust("17:00")

	slots, err := model.DailySlots(start, end, weekDays, *dayStart, *dayEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := constrainedSendTimes(5, start, end, slots, 0, 0)
	if len(got) != 5 {
		t.Fatalf("want 5 times from the fallback, got %d", len(got))
	}
	for i, ts := range got {
		if ts.Before(start) || ts.After(end) {
			t.Fatalf("fallback time %d (%s) outside [%s, %s]", i, ts, start, end)
		}
	}
}

// a mid day start can shorten the first day so the window does not fit everyone;
// the shortfall must still land inside the daily window, never at end of day.
func TestConstrainedSendTimes_MidDayStartStaysInWindow(t *testing.T) {
	start := time.Date(2026, 1, 5, 15, 0, 0, 0, time.UTC) // Monday 15:00
	end := time.Date(2026, 1, 5, 23, 59, 0, 0, time.UTC)  // same Monday, end of day
	weekDays := vo.NewCampaignWeekDaysMust(2).AsSlice()   // Monday only
	dayStart := vo.NewCampaignTimeConstraintMust("09:00")
	dayEnd := vo.NewCampaignTimeConstraintMust("17:00")

	slots, err := model.DailySlots(start, end, weekDays, *dayStart, *dayEnd, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := constrainedSendTimes(50, start, end, slots, 0, 0)
	if len(got) != 50 {
		t.Fatalf("want 50 times, got %d", len(got))
	}
	for i, ts := range got {
		if int(ts.Weekday()) != 1 {
			t.Fatalf("time %d (%s) not on Monday", i, ts)
		}
		mins := ts.Hour()*60 + ts.Minute()
		if mins < 15*60 || mins > 17*60 {
			t.Fatalf("time %d (%s) outside the usable 15:00-17:00 window (would include an end of day 23:59 bug)", i, ts)
		}
	}
}

// sortTestRecipient makes a recipient where every field holds the given value,
// first and last name hold the given names
func sortTestRecipient(value, first, last string) *model.Recipient {
	opt := func(s string) nullable.Nullable[vo.OptionalString127] {
		return nullable.NewNullableWithValue(*vo.NewOptionalString127Must(s))
	}
	return &model.Recipient{
		Email:           nullable.NewNullableWithValue(*vo.NewEmailMust(value + "@example.com")),
		Phone:           opt(value),
		ExtraIdentifier: opt(value),
		FirstName:       opt(first),
		LastName:        opt(last),
		Position:        opt(value),
		Department:      opt(value),
		City:            opt(value),
		Country:         opt(value),
		Misc:            opt(value),
		Language:        nullable.NewNullableWithValue(value),
	}
}

// sortOutcome reads the order of the recipients by their misc value
func sortOutcome(recipients []*model.Recipient) string {
	out := []string{}
	for _, r := range recipients {
		out = append(out, r.Misc.MustGet().String())
	}
	return strings.Join(out, ",")
}

// TestSortRecipientsEveryField sorts by every field the sort field value
// allows, ascending and descending
func TestSortRecipientsEveryField(t *testing.T) {
	for _, field := range vo.CampaignSortFields {
		if _, err := vo.NewCampaignSortField(field); err != nil {
			t.Fatalf("field %q not allowed: %v", field, err)
		}
		for _, order := range []string{"asc", "desc"} {
			t.Run(field+" "+order, func(t *testing.T) {
				var recipients []*model.Recipient
				if field == "name" {
					// first name decides, last name breaks a tie
					recipients = []*model.Recipient{
						sortTestRecipient("c", "Bo", "Zed"),
						sortTestRecipient("a", "anna", "Berg"),
						sortTestRecipient("b", "Bo", "Alm"),
					}
				} else {
					recipients = []*model.Recipient{
						sortTestRecipient("c", "x", "x"),
						sortTestRecipient("a", "x", "x"),
						sortTestRecipient("b", "x", "x"),
					}
				}
				got, known := sortRecipients(recipients, order, field)
				if !known {
					t.Fatalf("field %q reported as not known", field)
				}
				want := "a,b,c"
				if order == "desc" {
					want = "c,b,a"
				}
				if sortOutcome(got) != want {
					t.Errorf("order %s, want %s", sortOutcome(got), want)
				}
			})
		}
	}
}

// TestSortRecipientsUnknownField leaves the order as is and does not panic
func TestSortRecipientsUnknownField(t *testing.T) {
	for _, order := range []string{"asc", "desc"} {
		recipients := []*model.Recipient{
			sortTestRecipient("c", "x", "x"),
			sortTestRecipient("a", "x", "x"),
			sortTestRecipient("b", "x", "x"),
		}
		got, known := sortRecipients(recipients, order, "first_name")
		if known {
			t.Errorf("%s: unknown field reported as known", order)
		}
		if sortOutcome(got) != "c,a,b" {
			t.Errorf("%s: order changed to %s", order, sortOutcome(got))
		}
	}
}

// TestSortRecipientsMissingValue does not fail on recipients without a value
func TestSortRecipientsMissingValue(t *testing.T) {
	recipients := []*model.Recipient{
		sortTestRecipient("b", "x", "x"),
		{Misc: nullable.NewNullableWithValue(*vo.NewOptionalString127Must("none"))},
		sortTestRecipient("a", "x", "x"),
	}
	for _, field := range vo.CampaignSortFields {
		for _, order := range []string{"asc", "desc"} {
			if _, known := sortRecipients(recipients, order, field); !known {
				t.Errorf("%s %s reported as not known", field, order)
			}
		}
	}
}

// TestAlreadyClosedIsDone checks a sender close that lost to another close
// reports nothing, while other errors stay
func TestAlreadyClosedIsDone(t *testing.T) {
	if err := alreadyClosedIsDone(errs.Wrap(errs.ErrCampaignAlreadyClosed)); err != nil {
		t.Fatalf("already closed: %v", err)
	}
	if err := alreadyClosedIsDone(nil); err != nil {
		t.Fatalf("nil: %v", err)
	}
	other := errors.New("other")
	if err := alreadyClosedIsDone(other); !errors.Is(err, other) {
		t.Fatalf("other error lost: %v", err)
	}
}

// TestCloseReportRetriesOnceThenAudits checks a close report that finds no
// report browser tries once more later, and when that fails too it is
// dropped with one failed audit event by the system, while repeated drops
// are held back
func TestCloseReportRetriesOnceThenAudits(t *testing.T) {
	prevReserve, prevRetry, prevWait := closeReportReserve, closeReportRetryAfter, closeReportBrowserWait
	prevNeeds := closeReportNeedsBrowser
	t.Cleanup(func() {
		closeReportReserve, closeReportRetryAfter, closeReportBrowserWait = prevReserve, prevRetry, prevWait
		closeReportNeedsBrowser = prevNeeds
	})
	closeReportNeedsBrowser = func(*Campaign, uuid.UUID) bool { return true }
	var tries atomic.Int32
	closeReportReserve = func(ctx context.Context) (context.Context, func(), error) {
		tries.Add(1)
		return nil, nil, errors.New("no free report browser")
	}
	closeReportRetryAfter = 10 * time.Millisecond
	closeReportBrowserWait = time.Second
	// the retry writes the log on its own goroutine while the test reads it
	buf := &lockedBuffer{}
	logger := zap.New(zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.AddSync(buf),
		zapcore.InfoLevel,
	)).Sugar()
	c := &Campaign{Common: Common{Logger: zap.NewNop().Sugar(), AuditLogger: logger}}

	campaignID := uuid.New()
	c.sendCloseReport(nil, campaignID, false)
	if tries.Load() != 1 || c.closeReports.retries.Load() != 1 {
		t.Fatalf("expected one try and one retry waiting: %d %d", tries.Load(), c.closeReports.retries.Load())
	}
	if len(auditEventsNamed(t, buf.String(), "Campaign.SendCloseReport")) != 0 {
		t.Fatal("a report that tries again is not dropped yet")
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.closeReports.retries.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the retry did not run")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if tries.Load() != 2 {
		t.Fatalf("expected exactly one retry, got %d tries", tries.Load())
	}
	ev := auditEventsNamed(t, buf.String(), "Campaign.SendCloseReport")
	if len(ev) != 1 || ev[0]["result"] != "failed" {
		t.Fatalf("expected one failed event, got %v", ev)
	}
	d := eventDetails(t, ev[0])
	if d["actor"] != "system" || d["campaignId"] != campaignID.String() {
		t.Fatalf("drop event details: %v", d)
	}

	// with the retries full a report is dropped at once, the event is held back
	c.closeReports.retries.Store(closeReportMaxRetries)
	c.sendCloseReport(nil, uuid.New(), false)
	if tries.Load() != 3 || c.closeReports.retries.Load() != closeReportMaxRetries {
		t.Fatalf("expected a drop without a retry: %d %d", tries.Load(), c.closeReports.retries.Load())
	}
	if ev := auditEventsNamed(t, buf.String(), "Campaign.SendCloseReport"); len(ev) != 1 {
		t.Fatalf("a repeated drop must be held back, got %d events", len(ev))
	}
}

// lockedBuffer is a log buffer that may be written and read at once
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestSendTemplateGroupsContinuesAfterError checks a failing template does not
// stop the next one, and a template that closed the campaign stops the rest
func TestSendTemplateGroupsContinuesAfterError(t *testing.T) {
	c := &Campaign{Common: Common{Logger: zap.NewNop().Sugar()}}
	order := poolOf(3)
	campaign := &model.Campaign{}
	tried := []uuid.UUID{}
	err := c.sendTemplateGroups(campaign, order, func(id uuid.UUID) error {
		tried = append(tried, id)
		if id == order[0] {
			return errors.New("broken template")
		}
		return nil
	})
	if err == nil || len(tried) != 3 {
		t.Fatalf("want an error and all 3 groups tried, got %v and %d", err, len(tried))
	}

	tried = tried[:0]
	err = c.sendTemplateGroups(campaign, order, func(id uuid.UUID) error {
		tried = append(tried, id)
		// the first template closes the campaign
		campaign.ClosedAt = nullable.NewNullableWithValue(time.Now().Add(-time.Second))
		return nil
	})
	if err != nil || len(tried) != 1 {
		t.Fatalf("closed campaign should stop after one group, got %v and %d", err, len(tried))
	}
}

// TestSMTPUnreachableIsNotDelivered checks the mail client leaves no send
// error on a message when the server can not be reached, so the sender must
// treat a message that was not delivered as failed and never as sent
func TestSMTPUnreachableIsNotDelivered(t *testing.T) {
	m := mail.NewMsg()
	if err := m.From("sender@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := m.To("alice@example.com"); err != nil {
		t.Fatal(err)
	}
	m.Subject("test")
	m.SetBodyString(mail.TypeTextPlain, "test")
	c, err := mail.NewClient("127.0.0.1", mail.WithPort(1), mail.WithTimeout(2*time.Second), mail.WithTLSPolicy(mail.NoTLS))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sendErr := c.DialAndSendWithContext(ctx, m)
	if sendErr == nil {
		t.Fatal("expected the dial to fail")
	}
	if m.HasSendError() || m.IsDelivered() {
		t.Fatalf("expected no message error and not delivered, got sendError=%v delivered=%v", m.HasSendError(), m.IsDelivered())
	}
	reason := smtpNotDeliveredError(sendErr)
	if reason == nil || !strings.Contains(reason.Error(), "not delivered") || !errors.Is(reason, sendErr) {
		t.Fatalf("unexpected reason: %v", reason)
	}
	if smtpNotDeliveredError(nil) == nil {
		t.Fatal("a message not delivered must fail also without a send error")
	}
}

func TestReportScreenshotsWanted(t *testing.T) {
	all := reportScreenshotWants{email: true, before: true, landing: true, after: true}
	cases := []struct {
		content  string
		single   reportScreenshotWants
		list     reportScreenshotWants
		listUsed bool
	}{
		{`{{.CampaignName}}`, reportScreenshotWants{}, reportScreenshotWants{}, false},
		{`{{if .BeforeLandingPageScreenshot}}x{{end}}`, reportScreenshotWants{before: true}, reportScreenshotWants{}, false},
		{`{{.LandingPageScreenshot}}`, reportScreenshotWants{landing: true}, reportScreenshotWants{}, false},
		{`{{.AfterLandingPageScreenshot}}{{.EmailScreenshot}}`, reportScreenshotWants{email: true, after: true}, reportScreenshotWants{}, false},
		{`{{range .TemplateScreenshots}}{{.Email}}{{end}}`, reportScreenshotWants{}, reportScreenshotWants{email: true}, true},
		{`{{range $t := .TemplateScreenshots}}{{$t.BeforeLandingPage}}{{end}}{{.EmailScreenshot}}`, reportScreenshotWants{email: true}, reportScreenshotWants{before: true}, true},
		{`{{range .TemplateScreenshots}}{{.Name}}{{end}}`, reportScreenshotWants{}, reportScreenshotWants{}, true},
		{`{{range .TemplateScreenshots}}{{.LandingPage}}{{.AfterLandingPage}}{{.Email}}{{.BeforeLandingPage}}{{end}}`, reportScreenshotWants{}, all, true},
	}
	for _, tc := range cases {
		single, list, listUsed := reportScreenshotsWanted(tc.content)
		if single != tc.single || list != tc.list || listUsed != tc.listUsed {
			t.Errorf("%q: got %+v %+v %v, want %+v %+v %v", tc.content, single, list, listUsed, tc.single, tc.list, tc.listUsed)
		}
	}
}

func TestReportScreenshotsFor(t *testing.T) {
	email := reportScreenshotWants{email: true}
	landing := reportScreenshotWants{landing: true}

	// single fields only: the first template, nothing after it
	if w, ok := reportScreenshotsFor(0, email, reportScreenshotWants{}, false); !ok || w != email {
		t.Fatalf("first template with single fields: got %+v %v", w, ok)
	}
	if _, ok := reportScreenshotsFor(1, email, reportScreenshotWants{}, false); ok {
		t.Fatal("later templates must not be captured without the list")
	}
	// the list: the first template serves both, later ones only the list
	if w, ok := reportScreenshotsFor(0, email, landing, true); !ok || w != (reportScreenshotWants{email: true, landing: true}) {
		t.Fatalf("first template with list: got %+v %v", w, ok)
	}
	if w, ok := reportScreenshotsFor(3, email, landing, true); !ok || w != landing {
		t.Fatalf("later template with list: got %+v %v", w, ok)
	}
	// a list that only shows names still gets an entry per template
	if w, ok := reportScreenshotsFor(2, reportScreenshotWants{}, reportScreenshotWants{}, true); !ok || w.any() {
		t.Fatalf("names only list: got %+v %v", w, ok)
	}
	// the cap
	if _, ok := reportScreenshotsFor(reportScreenshotMaxTemplates-1, email, landing, true); !ok {
		t.Fatal("the last template under the cap must be captured")
	}
	if _, ok := reportScreenshotsFor(reportScreenshotMaxTemplates, email, landing, true); ok {
		t.Fatal("templates past the cap must not be captured")
	}
}

func TestDefaultReportScreenshotSections(t *testing.T) {
	for name, content := range map[string]string{
		"simulation": embedded.DefaultReportHTML,
		"training":   embedded.DefaultTrainingReportHTML,
	} {
		t.Run(name, func(t *testing.T) {
			testReportScreenshotSections(t, content)
		})
	}
}

func testReportScreenshotSections(t *testing.T, content string) {
	all := reportScreenshotWants{email: true, before: true, landing: true, after: true}
	single, list, listUsed := reportScreenshotsWanted(content)
	if single != all || list != all || !listUsed {
		t.Fatalf("default report must use every screenshot, got %+v %+v %v", single, list, listUsed)
	}

	// one template: the single pages, no template caption
	one := &model.ReportData{
		EmailScreenshot:       "data:image/jpeg;base64,EMAIL1",
		EmailFrom:             "IT Support <it@contoso.test>",
		EmailSubject:          "Password expires today",
		LandingPageScreenshot: "data:image/jpeg;base64,LANDING1",
		TemplateScreenshots: []model.ReportTemplateScreenshots{
			{Number: 1, Name: "First", Email: "data:image/jpeg;base64,EMAIL1", LandingPage: "data:image/jpeg;base64,LANDING1"},
		},
		TemplateCount: 1,
	}
	out := renderReport(t, content, one)
	if strings.Count(out, `src="data:image/jpeg;base64,EMAIL1"`) != 1 || strings.Count(out, `src="data:image/jpeg;base64,LANDING1"`) != 1 {
		t.Fatal("one template report must show each screenshot once")
	}
	if strings.Contains(out, "Template 1 of") {
		t.Fatal("one template report must not show the per template section")
	}
	if !strings.Contains(out, "IT Support &lt;it@contoso.test&gt;") || !strings.Contains(out, "Password expires today") {
		t.Fatal("one template report must show the escaped sender and the subject")
	}

	// several templates: every template, captioned, the single pages not repeated
	several := &model.ReportData{
		EmailScreenshot: "data:image/jpeg;base64,EMAIL1",
		TemplateScreenshots: []model.ReportTemplateScreenshots{
			{Number: 1, Name: "First", Email: "data:image/jpeg;base64,EMAIL1"},
			{Number: 2, Name: `<b>Second</b>`, Email: "data:image/jpeg;base64,EMAIL2", AfterLandingPage: "data:image/jpeg;base64,AFTER2", EmailFrom: "hr@second.test", EmailSubject: `<i>Benefits</i>`},
		},
		TemplateCount: 12,
	}
	out = renderReport(t, content, several)
	for _, want := range []string{
		`src="data:image/jpeg;base64,EMAIL1"`,
		`src="data:image/jpeg;base64,EMAIL2"`,
		`src="data:image/jpeg;base64,AFTER2"`,
		"Template 1 of 12: First",
		"Template 2 of 12: &lt;b&gt;Second&lt;/b&gt;",
		"hr@second.test",
		"&lt;i&gt;Benefits&lt;/i&gt;",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("several template report is missing %q", want)
		}
	}
	if strings.Count(out, `src="data:image/jpeg;base64,EMAIL1"`) != 1 {
		t.Error("several template report must not repeat the single pages")
	}
	if strings.Contains(out, "<b>Second</b>") {
		t.Error("template name was not escaped")
	}
	if strings.Contains(out, "<i>Benefits</i>") {
		t.Error("email subject was not escaped")
	}
	// the first template has no sender or subject, so only one block shows
	if strings.Count(out, `class="email-meta"`) != 1 {
		t.Error("only an email with a sender or subject gets the block")
	}
	if !strings.Contains(out, "Screenshots are taken of the first 2 templates.") {
		t.Error("a pool larger than the list must say so")
	}

	// the first template failed to load: the section still shows, and says
	// which template has no screenshots
	failedFirst := &model.ReportData{
		TemplateScreenshots: []model.ReportTemplateScreenshots{
			{Number: 1},
			{Number: 2, Name: "Second", Email: "data:image/jpeg;base64,EMAIL2"},
		},
		TemplateCount: 2,
	}
	out = renderReport(t, content, failedFirst)
	if !strings.Contains(out, `src="data:image/jpeg;base64,EMAIL2"`) {
		t.Error("the second template must show when the first failed")
	}
	if !strings.Contains(out, "No screenshots are available for this template.") {
		t.Error("a template without screenshots must say so")
	}
	if strings.Contains(out, "Screenshots are taken of the first") {
		t.Error("a pool that fits the list must not mention a limit")
	}
}

func TestRunReportCapturesBoundsParallelAndKeepsOrder(t *testing.T) {
	var jobs []*reportCaptureJob
	for i := 0; i < 10; i++ {
		jobs = append(jobs, &reportCaptureJob{what: fmt.Sprint(i), html: fmt.Sprint(i)})
	}
	var running, most atomic.Int64
	runReportCaptures(jobs, 3, 1<<20, zap.NewNop().Sugar(), func(job *reportCaptureJob) ([]byte, error) {
		n := running.Add(1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		// later jobs finish first
		i, _ := strconv.Atoi(job.html)
		time.Sleep(time.Duration(10-i) * 3 * time.Millisecond)
		running.Add(-1)
		if i == 4 {
			return nil, errors.New("failed")
		}
		return []byte(job.html), nil
	})
	if most.Load() > 3 {
		t.Fatalf("%d captures ran at once, want at most 3", most.Load())
	}
	for i, job := range jobs {
		want := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte(fmt.Sprint(i)))
		if i == 4 {
			want = ""
		}
		if job.uri != want {
			t.Fatalf("job %d has uri %q, want %q", i, job.uri, want)
		}
	}
}

func TestRunReportCapturesSizeLimit(t *testing.T) {
	uriLen := len("data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(make([]byte, 30)))
	var jobs []*reportCaptureJob
	for i := 0; i < 6; i++ {
		jobs = append(jobs, &reportCaptureJob{what: fmt.Sprint(i)})
	}
	var calls atomic.Int64
	// room for two screenshots, run one at a time so the skip is exact
	runReportCaptures(jobs, 1, 2*uriLen+1, zap.NewNop().Sugar(), func(job *reportCaptureJob) ([]byte, error) {
		calls.Add(1)
		return make([]byte, 30), nil
	})
	// the third capture runs as the taken bytes are still below the limit,
	// then left out in order, and no capture starts after it
	if calls.Load() != 3 {
		t.Fatalf("%d captures ran, want 3", calls.Load())
	}
	for i, job := range jobs {
		if (job.uri != "") != (i < 2) {
			t.Fatalf("job %d kept %v", i, job.uri != "")
		}
	}
}

func TestReportPDFFilename(t *testing.T) {
	cases := []struct {
		html, suffix, want string
	}{
		{"<html><head><title>Phishing Report - Q4 Finance</title></head></html>", "", "Phishing Report - Q4 Finance.pdf"},
		{"<title>\n  Program   Report\n</title>", "2026-11", "Program Report 2026-11.pdf"},
		{"<title>a/b: c?</title>", "", "a-b- c-.pdf"},
		{"<title>A &amp; B</title>", "", "A & B.pdf"},
		{"<html><body>no title</body></html>", "", "report.pdf"},
		{"<title>  </title>", "", "report.pdf"},
		{"<svg><title>icon</title></svg><title>Page</title>", "", "Page.pdf"},
	}
	for _, c := range cases {
		if got := reportPDFFilename(c.html, c.suffix); got != c.want {
			t.Errorf("reportPDFFilename(%q, %q) = %q, want %q", c.html, c.suffix, got, c.want)
		}
	}
}

func TestHTMLEscapeReportDataTemplates(t *testing.T) {
	bad := `<img src=x onerror=alert(1)>`
	rd := &model.ReportData{
		Domain:       bad,
		EmailFrom:    bad,
		EmailSubject: bad,
		Templates: []model.ReportCampaignTemplate{
			{Number: 1, Name: bad, Domain: bad, EmailFrom: bad, EmailSubject: bad},
		},
		TemplateScreenshots: []model.ReportTemplateScreenshots{
			{Number: 1, Name: bad, Domain: bad, EmailFrom: bad, EmailSubject: bad},
		},
	}
	cp := htmlEscapeReportData(rd)
	tt := cp.Templates[0]
	ts := cp.TemplateScreenshots[0]
	for name, v := range map[string]string{
		"Domain": cp.Domain, "EmailFrom": cp.EmailFrom, "EmailSubject": cp.EmailSubject,
		"Templates.Name": tt.Name, "Templates.Domain": tt.Domain,
		"Templates.EmailFrom": tt.EmailFrom, "Templates.EmailSubject": tt.EmailSubject,
		"TemplateScreenshots.Domain": ts.Domain,
	} {
		if strings.Contains(v, "<") {
			t.Errorf("%s is not escaped: %q", name, v)
		}
	}
	// the raw data is kept for plain text use, such as the email subject
	if rd.Templates[0].Name != bad || rd.Domain != bad {
		t.Error("escaping changed the raw report data")
	}
}

func TestToReportGroupStatsRates(t *testing.T) {
	got := toReportGroupStats([]model.CampaignGroupStat{
		{Group: "Sales", Total: 3, Clicked: 1, Submitted: 0, Reported: 2, TrainingStarted: 0, TrainingCompleted: 0},
		// an anonymous campaign withholds every outcome of a group as -1
		{Group: "Legal", Total: 4, Clicked: -1, Submitted: -1, Reported: -1, TrainingStarted: -1, TrainingCompleted: -1},
		{Group: "Empty", Total: 0},
	})
	if r := got[0]; r.ClickedRate < 33.33 || r.ClickedRate > 33.34 || r.ReportedRate < 66.66 || r.ReportedRate > 66.67 || r.SubmittedRate != 0 {
		t.Errorf("rates of a group: %+v", r)
	}
	w := got[1]
	for name, v := range map[string]float64{"clicked": w.ClickedRate, "submitted": w.SubmittedRate, "reported": w.ReportedRate, "training started": w.TrainingStartedRate, "training completed": w.TrainingCompletedRate} {
		if v != -1 {
			t.Errorf("a withheld %s count must give a -1 rate, got %v", name, v)
		}
	}
	if e := got[2]; e.ClickedRate != 0 || e.ReportedRate != 0 {
		t.Errorf("an empty group must give 0 rates: %+v", e)
	}
}

// TestLandingPageURLChecksPermissionFirst checks a session whose role holds
// no permissions is refused before the recipient is read, so the answer is
// the same for a recipient that exists and one that does not. The
// repositories are nil, so a read would panic.
func TestLandingPageURLChecksPermissionFirst(t *testing.T) {
	logger, buf := bufferLogger(zapcore.InfoLevel)
	c := &Campaign{Common: Common{Logger: logger}}
	id := uuid.New()
	_, err := c.GetLandingPageURLByCampaignRecipientID(context.Background(), adminSession(uuid.New(), data.RoleCompanyUser), &id)
	if !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("a role with no permissions got: %v", err)
	}
	ev := auditEventsNamed(t, buf.String(), "Campaign.GetLandingPageURLByCampaignRecipientID")
	if len(ev) != 1 || ev[0]["result"] != "denied" {
		t.Fatalf("the refused read was not audited once as denied: %v", ev)
	}
}
