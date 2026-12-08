package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// portalProgramState returns the state of a program at now
func portalProgramState(row *repository.PortalProgramRow, now time.Time) string {
	switch {
	case row.ClosedAt != nil:
		return model.PortalStateCompleted
	case row.StartAt != nil && row.StartAt.After(now):
		return model.PortalStateUpcoming
	}
	return model.PortalStateActive
}

// portalProgramHidesPeople reports whether a program shows no one by
// person: anonymous, or its people replaced with pseudonyms
func portalProgramHidesPeople(row *repository.PortalProgramRow) bool {
	return row.IsAnonymous || row.AnonymizedAt != nil || row.AnonymizingAt != nil
}

// portalPrograms maps program rows with the number of people of each
func (s *Portal) portalPrograms(ctx context.Context, rows []repository.PortalProgramRow, now time.Time) ([]model.PortalProgram, error) {
	out := make([]model.PortalProgram, len(rows))
	for i := range rows {
		row := &rows[i]
		counts, err := s.ProgramService.enrollmentCounts(ctx, &row.ID)
		if err != nil {
			return nil, err
		}
		out[i] = model.PortalProgram{
			ID:             row.ID,
			Name:           row.Name,
			State:          portalProgramState(row, now),
			StartAt:        row.StartAt,
			EndAt:          row.EndAt,
			ClosedAt:       row.ClosedAt,
			RecipientCount: int64(counts.total),
			IsAnonymous:    row.IsAnonymous,
			IsAnonymized:   row.AnonymizedAt != nil || row.AnonymizingAt != nil,
		}
	}
	return out, nil
}

// portalProgram is the one place every portal program read passes, the
// portal twin of authorizedProgram. It checks the policy shows programs and
// loads a program of the session company with id and company both matched.
// A draft, a program being deleted and an upcoming program the policy does
// not show are not found.
func (s *Portal) portalProgram(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	now time.Time,
) (*repository.PortalProgramRow, *model.ResolvedPortalPolicy, error) {
	companyID, policy, err := portalScope(ps)
	if err != nil {
		return nil, nil, err
	}
	if !policy.ViewPrograms {
		return nil, nil, ErrPortalForbidden
	}
	row, err := s.PortalRepository.GetProgram(ctx, companyID, id)
	if err != nil {
		return nil, nil, err
	}
	if portalProgramState(row, now) == model.PortalStateUpcoming && !policy.ShowUpcoming {
		return nil, nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return row, policy, nil
}

// loadPortalProgram reads the whole program of a checked row
func (s *Portal) loadPortalProgram(
	ctx context.Context,
	row *repository.PortalProgramRow,
	option *repository.ProgramOption,
	now time.Time,
) (*model.Program, error) {
	program, err := s.ProgramService.ProgramRepository.GetByID(ctx, &row.ID, option)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	program.SetReadState(now)
	return program, nil
}

// ListPrograms returns one page of the programs of the company in a state
func (s *Portal) ListPrograms(
	ctx context.Context,
	ps *model.PortalSession,
	state string,
	q *vo.QueryArgs,
) (*model.Result[model.PortalProgram], error) {
	companyID, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if !policy.ViewPrograms {
		return nil, ErrPortalForbidden
	}
	if !model.IsPortalState(state) {
		return nil, errs.NewValidationError(errPortalState)
	}
	if state == model.PortalStateUpcoming && !policy.ShowUpcoming {
		return nil, ErrPortalForbidden
	}
	now := time.Now()
	rows, more, err := s.PortalRepository.ListPrograms(ctx, companyID, state, now, q)
	if err != nil {
		return nil, err
	}
	programs, err := s.portalPrograms(ctx, rows, now)
	if err != nil {
		return nil, err
	}
	for i := range programs {
		if programs[i].State == model.PortalStateUpcoming {
			continue
		}
		if programs[i].Totals, err = s.programListTotals(ctx, &rows[i], now); err != nil {
			return nil, err
		}
	}
	out := model.NewEmptyResult[model.PortalProgram]()
	out.HasNextPage = more
	for i := range programs {
		out.Rows = append(out.Rows, &programs[i])
	}
	return out, nil
}

// programListTotals are the list totals of a started program, from the same
// cached results summary its page shows, so an anonymous program withholds
// what its page withholds
func (s *Portal) programListTotals(ctx context.Context, row *repository.PortalProgramRow, now time.Time) (*model.PortalListTotals, error) {
	program, err := s.loadPortalProgram(ctx, row, &repository.ProgramOption{WithSteps: true}, now)
	if err != nil {
		return nil, err
	}
	results, err := s.ProgramService.programResults(ctx, nil, program, now, nil, nil)
	if err != nil {
		return nil, err
	}
	sm := results.Summary
	if sm == nil {
		return nil, nil
	}
	out := &model.PortalListTotals{}
	if sm.HasPhishing {
		out.Sent, out.Clicked, out.Reported = sm.Sent, sm.ClickedLink, sm.Reported
	}
	if sm.HasTraining {
		out.TrainingSent, out.TrainingCompleted = sm.TrainingSent, sm.TrainingCompleted
	}
	return out, nil
}

func toPortalResultRow(r *ProgramResultRow) model.PortalProgramResultRow {
	return model.PortalProgramResultRow{
		Key:               r.Key,
		Name:              r.Name,
		Sent:              r.Sent,
		Clicked:           r.Clicked,
		Submitted:         r.Submitted,
		Reported:          r.Reported,
		TrainingSent:      r.TrainingSent,
		TrainingStarted:   r.TrainingStarted,
		TrainingCompleted: r.TrainingCompleted,
		Partial:           r.Partial,
		Suppressed:        r.Suppressed,
		OutcomesHidden:    r.OutcomesHidden,
	}
}

// GetProgram returns a program with its results. The results by template
// and the repeat offenders are left out.
func (s *Portal) GetProgram(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.PortalProgramDetail, error) {
	now := time.Now()
	row, _, err := s.portalProgram(ctx, ps, id, now)
	if err != nil {
		return nil, err
	}
	programs, err := s.portalPrograms(ctx, []repository.PortalProgramRow{*row}, now)
	if err != nil {
		return nil, err
	}
	program, err := s.loadPortalProgram(ctx, row, &repository.ProgramOption{WithSteps: true}, now)
	if err != nil {
		return nil, err
	}
	out := &model.PortalProgramDetail{
		PortalProgram: programs[0],
		TimeZone:      program.Location().String(),
	}
	kinds, err := s.ProgramService.stepKinds(ctx, program)
	if err != nil {
		return nil, err
	}
	out.HasPhishing, out.HasTraining = kinds.phishing, kinds.training
	if out.State == model.PortalStateUpcoming {
		return out, nil
	}
	results, err := s.ProgramService.programResults(ctx, nil, program, now, nil, nil)
	if err != nil {
		return nil, err
	}
	pr := &model.PortalProgramResults{
		Anonymous: results.Anonymous,
		Closed:    results.Closed,
		CountedTo: results.CountedTo,
		Months:    []model.PortalProgramResultRow{},
	}
	if sm := results.Summary; sm != nil {
		out.HasPhishing, out.HasTraining = sm.HasPhishing, sm.HasTraining
		pr.Summary = &model.PortalProgramSummary{
			Recipients:        sm.Recipients,
			Sent:              sm.Sent,
			ClickedLink:       sm.ClickedLink,
			SubmittedData:     sm.SubmittedData,
			Reported:          sm.Reported,
			TrainingSent:      sm.TrainingSent,
			TrainingStarted:   sm.TrainingStarted,
			TrainingCompleted: sm.TrainingCompleted,
			Suppressed:        sm.Suppressed,
		}
	}
	for _, m := range results.Months {
		pr.Months = append(pr.Months, toPortalResultRow(m))
	}
	out.Results = pr
	return out, nil
}

// GetProgramTimeline returns the counts of a program per day or week. The
// planned sends are 0 unless the policy shows upcoming sends.
func (s *Portal) GetProgramTimeline(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	fromText, toText string,
) (*model.PortalProgramTimeline, error) {
	now := time.Now()
	row, policy, err := s.portalProgram(ctx, ps, id, now)
	if err != nil {
		return nil, err
	}
	program, err := s.loadPortalProgram(ctx, row, nil, now)
	if err != nil {
		return nil, err
	}
	tl, err := s.ProgramService.programTimeline(ctx, program, fromText, toText, now)
	if err != nil {
		return nil, err
	}
	out := &model.PortalProgramTimeline{
		Anonymous: tl.Anonymous,
		TimeZone:  tl.TimeZone,
		From:      tl.From,
		To:        tl.To,
		Today:     tl.Today,
		Bucket:    tl.Bucket,
		Buckets:   []model.PortalProgramTimelineBucket{},
		StartAt:   tl.StartAt,
		EndAt:     tl.EndAt,
		ClosedAt:  tl.ClosedAt,
		PausedAt:  tl.PausedAt,
		SkipDays:  []model.PortalDays{},
	}
	for _, b := range tl.Buckets {
		planned := b.Planned
		if !policy.ShowUpcoming {
			planned = 0
		}
		out.Buckets = append(out.Buckets, model.PortalProgramTimelineBucket{
			Day:               b.Day,
			Days:              b.Days,
			Sent:              b.Sent,
			TrainingSent:      b.TrainingSent,
			Read:              b.Read,
			Clicked:           b.Clicked,
			Submitted:         b.Submitted,
			Reported:          b.Reported,
			TrainingStarted:   b.TrainingStarted,
			TrainingCompleted: b.TrainingCompleted,
			Planned:           planned,
		})
	}
	for _, d := range tl.SkipDays {
		out.SkipDays = append(out.SkipDays, model.PortalDays{From: d.From, To: d.To})
	}
	return out, nil
}

// GetProgramGroups returns the program results by department, position or
// language with the anonymous rules of the admin grouping
func (s *Portal) GetProgramGroups(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	by string,
) (*model.PortalProgramGroups, error) {
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if !policy.ViewPrograms || !portalShowsGroups(policy) {
		return nil, ErrPortalForbidden
	}
	if !IsValidProgramGroupBy(by) {
		return nil, errs.NewValidationError(errProgramGroupBy)
	}
	now := time.Now()
	row, _, err := s.portalProgram(ctx, ps, id, now)
	if err != nil {
		return nil, err
	}
	program, err := s.loadPortalProgram(ctx, row, &repository.ProgramOption{WithSteps: true}, now)
	if err != nil {
		return nil, err
	}
	var groups *ProgramResultGroups
	if by == ProgramGroupByLanguage {
		groups, err = s.ProgramService.programLanguageGroups(ctx, program, now)
	} else {
		groups, err = s.ProgramService.programResultGroups(ctx, program, by, now)
	}
	if err != nil {
		return nil, err
	}
	out := &model.PortalProgramGroups{
		By:        groups.By,
		Anonymous: groups.Anonymous,
		Rows:      []model.PortalProgramResultRow{},
		Omitted:   groups.Omitted,
	}
	rows := groups.Rows
	if !groups.Anonymous && !portalShowsNamed(policy) {
		rows = mergeSmallProgramRows(rows)
	}
	if len(rows) > portalGroupRowsMax {
		out.Omitted += len(rows) - portalGroupRowsMax
		rows = rows[:portalGroupRowsMax]
	}
	for _, r := range rows {
		out.Rows = append(out.Rows, toPortalResultRow(r))
	}
	return out, nil
}

// programPeopleAllowed checks the policy and the program give results per
// person
func (s *Portal) programPeopleAllowed(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	needUpcoming bool,
	now time.Time,
) (*repository.PortalProgramRow, error) {
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if !policy.ViewPrograms || !portalShowsNamed(policy) || (needUpcoming && !policy.ShowUpcoming) {
		return nil, ErrPortalForbidden
	}
	row, _, err := s.portalProgram(ctx, ps, id, now)
	if err != nil {
		return nil, err
	}
	if portalProgramHidesPeople(row) {
		return nil, ErrPortalForbidden
	}
	return row, nil
}

// GetProgramRecipients returns one page of the people of a program with
// their sends and phishing outcomes
func (s *Portal) GetProgramRecipients(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	q *vo.QueryArgs,
) (*model.Result[model.PortalProgramRecipient], error) {
	now := time.Now()
	row, err := s.programPeopleAllowed(ctx, ps, id, false, now)
	if err != nil {
		return nil, err
	}
	people, more, err := s.PortalRepository.EnrollmentPage(ctx, ps.CompanyID, id, q)
	if err != nil {
		return nil, err
	}
	out := model.NewEmptyResult[model.PortalProgramRecipient]()
	out.HasNextPage = more
	if len(people) == 0 {
		return out, nil
	}
	program, err := s.loadPortalProgram(ctx, row, nil, now)
	if err != nil {
		return nil, err
	}
	pageIDs := make([]*uuid.UUID, 0, len(people))
	for i := range people {
		pageIDs = append(pageIDs, people[i].RecipientID)
	}
	facts, err := s.ProgramService.loadProgramFacts(ctx, program, pageIDs)
	if err != nil {
		return nil, err
	}
	type counts struct{ sends, clicked, submitted, reported int }
	byPerson := map[uuid.UUID]*counts{}
	for _, sd := range facts.sends {
		if sd.RecipientID == nil {
			continue
		}
		c := byPerson[*sd.RecipientID]
		if c == nil {
			c = &counts{}
			byPerson[*sd.RecipientID] = c
		}
		c.sends++
		if sd.Training {
			continue
		}
		if sd.Clicked() {
			c.clicked++
		}
		if sd.SubmittedAt != nil {
			c.submitted++
		}
		if sd.ReportedAt != nil {
			c.reported++
		}
	}
	for i := range people {
		p := &people[i]
		r := &model.PortalProgramRecipient{
			RecipientID: portalRecipientOf(p, ps.CompanyID),
			Name:        portalFullName(p.FirstName, p.LastName),
			Email:       derefString(p.Email),
			Department:  derefString(p.Department),
			Status:      p.Status,
		}
		if p.RecipientID != nil {
			if c := byPerson[*p.RecipientID]; c != nil {
				r.Sends, r.Clicked, r.Submitted, r.Reported = c.sends, c.clicked, c.submitted, c.reported
			}
		}
		out.Rows = append(out.Rows, r)
	}
	return out, nil
}

// GetProgramRecipientSchedule returns the planned sends of one person of a
// program, without template names
func (s *Portal) GetProgramRecipientSchedule(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
	recipientID uuid.UUID,
) (*model.PortalProgramSchedule, error) {
	now := time.Now()
	row, err := s.programPeopleAllowed(ctx, ps, id, true, now)
	if err != nil {
		return nil, err
	}
	enrolled, err := s.PortalRepository.IsEnrolled(ctx, id, recipientID)
	if err != nil {
		return nil, err
	}
	if !enrolled {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	program, err := s.loadPortalProgram(ctx, row, &repository.ProgramOption{WithSteps: true}, now)
	if err != nil {
		return nil, err
	}
	sch, err := s.ProgramService.recipientSchedule(ctx, program, &id, &recipientID)
	if err != nil {
		return nil, err
	}
	window := func(w *ProgramScheduleWindow) *model.PortalScheduleWindow {
		if w == nil {
			return nil
		}
		return &model.PortalScheduleWindow{FirstDay: w.FirstDay, LastDay: w.LastDay, AfterEnd: w.AfterEnd}
	}
	out := &model.PortalProgramSchedule{
		TimeZone:         sch.TimeZone,
		EnrollmentStatus: sch.EnrollmentStatus,
		OrderMode:        sch.OrderMode,
		LoopMode:         sch.LoopMode,
		Round:            sch.Round,
		Sent:             sch.Sent,
		TemplateCount:    sch.TemplateCount,
		Rows:             []model.PortalScheduleRow{},
		NextWindows:      []model.PortalScheduleWindow{},
	}
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	for _, r := range sch.Rows {
		row := model.PortalScheduleRow{
			Training:    r.Training,
			Status:      r.Status,
			ScheduledAt: r.ScheduledAt,
			Window:      window(r.Window),
		}
		// the send time is an event time, shown only with event times
		if policy.ShowEventTimes {
			row.SentAt = r.SentAt
		}
		out.Rows = append(out.Rows, row)
	}
	for _, w := range sch.NextWindows {
		out.NextWindows = append(out.NextWindows, *window(w))
	}
	return out, nil
}

// addCount adds b to a, a count the row does not hold stays nil
func addCount(a, b *int) *int {
	if b == nil {
		return a
	}
	v := *b
	if a != nil {
		v += *a
	}
	return &v
}

// mergeSmallProgramRows merges the group rows of fewer than programMinGroup
// people into one Other row, then adds the smallest shown rows to it until
// it holds programMinGroup people, so a small group can not be found by
// subtracting the shown rows from the totals. An Other row still below
// programMinGroup, a program of so few people, shows no counts.
func mergeSmallProgramRows(rows []*ProgramResultRow) []*ProgramResultRow {
	shown := []*ProgramResultRow{}
	other := &ProgramResultRow{Key: "other", Name: OTHER_GROUP_LABEL}
	add := func(r *ProgramResultRow) {
		other.people += r.people
		other.Sent = addCount(other.Sent, r.Sent)
		other.Clicked = addCount(other.Clicked, r.Clicked)
		other.Submitted = addCount(other.Submitted, r.Submitted)
		other.Reported = addCount(other.Reported, r.Reported)
		other.TrainingSent = addCount(other.TrainingSent, r.TrainingSent)
		other.TrainingStarted = addCount(other.TrainingStarted, r.TrainingStarted)
		other.TrainingCompleted = addCount(other.TrainingCompleted, r.TrainingCompleted)
	}
	for _, r := range rows {
		if r.people >= programMinGroup {
			shown = append(shown, r)
		} else {
			add(r)
		}
	}
	for other.people > 0 && other.people < programMinGroup && len(shown) > 0 {
		smallest := 0
		for i, r := range shown {
			if r.people < shown[smallest].people {
				smallest = i
			}
		}
		add(shown[smallest])
		shown = append(shown[:smallest], shown[smallest+1:]...)
	}
	if other.people == 0 {
		return shown
	}
	if other.people < programMinGroup {
		other.Sent, other.Clicked, other.Submitted, other.Reported = nil, nil, nil, nil
		other.TrainingSent, other.TrainingStarted, other.TrainingCompleted = nil, nil, nil
		other.Suppressed = true
	}
	return append(shown, other)
}
