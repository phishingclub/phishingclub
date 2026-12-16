package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"

	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"

	go_errors "github.com/go-errors/errors"
	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/build"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/log"
	"github.com/phishingclub/phishingclub/lure"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/remotebrowser"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/script"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/validate"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/wneessen/go-mail"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// Campaign is the Campaign service
type Campaign struct {
	Common
	// templateLocks holds one mutex per campaign. A manual send and a template
	// pool change of the same campaign take it, so a recipient is never moved
	// to another template while its email is being sent.
	templateLocks sync.Map
	// sendRests holds the campaigns the sender rests, by id with the time the
	// rest ends, see restCampaignSends
	sendRests                     sync.Map
	LureCodeService               *LureCode
	CampaignRepository            *repository.Campaign
	CampaignRecipientRepository   *repository.CampaignRecipient
	RecipientRepository           *repository.Recipient
	RecipientGroupRepository      *repository.RecipientGroup
	AllowDenyRepository           *repository.AllowDeny
	WebhookRepository             *repository.Webhook
	ScriptRepository              *repository.Script
	ScriptDispatcher              *script.Dispatcher
	CampaignTemplateService       *CampaignTemplate
	TemplateService               *Template
	DomainService                 *Domain
	RecipientService              *Recipient
	MailService                   *Email
	APISenderService              *APISender
	SMTPConfigService             *SMTPConfiguration
	WebhookService                *Webhook
	MicrosoftDeviceCodeRepository *repository.MicrosoftDeviceCode
	AttachmentPath                string
	RemoteBrowserService          *RemoteBrowser
	// ProxySessionManager holds the AiTM proxy sessions, the sessions of a
	// campaign are cleared when it closes, is anonymized or is deleted
	ProxySessionManager           *ProxySessionManager
	ReportTemplateRepository      *repository.ReportTemplate
	CompanyReportConfigRepository *repository.CompanyReportConfig
	ReportSendLogRepository       *repository.ReportSendLog
	// ReportInboxRepository counts report inboxes with errors for the dashboard
	ReportInboxRepository *repository.ReportInbox
	OptionService         *Option
	RemoteBrowserExecPath string
	IPTrust               utils.IPTrust
	// TemplateRand spreads pool templates over recipients, nil uses math/rand
	TemplateRand TemplateRand
	// ProgramService plans the sends of a program's hidden campaigns the sender
	// holds back or a close cancels. Without it the sender only holds them.
	ProgramService *Program
	// closeReports bounds the automatic close reports that wait to try again
	closeReports closeReportState
	// CompanyRepository refuses new data in a company that is being deleted
	CompanyRepository *repository.Company
	// lateEventsMu guards lateEventsRanAt, the start of the last late event
	// sweep, see HandleLateEvents
	lateEventsMu    sync.Mutex
	lateEventsRanAt time.Time
}

// lateEventsEvery is how often HandleLateEvents runs its sweep
const lateEventsEvery = 5 * time.Minute

// lateEventsWindow is how far back HandleLateEvents looks at the time an
// event was created. An event takes its created_at just before its insert,
// so an insert that commits after an anonymize or a close is seen by at
// least two sweeps.
const lateEventsWindow = 15 * time.Minute

// HandleLateEvents is the backstop of the conditional event save (see
// repository.Campaign.SaveEventIfOpen) and of the proxy session clear. An
// event can still land in a campaign after its close or anonymize: one whose
// insert checked the campaign before the close and committed after the
// anonymize writes, or one of the events saved without the check (reported,
// sent, scripts). The sweep reads the events created in the last
// lateEventsWindow. In an anonymized campaign an event that names a person
// is moved off the person and loses its data, in a closed campaign whose
// data was anonymized at or after the close an event loses its data, the
// state an Anonymize run would give it. The proxy sessions of those
// campaigns are cleared. It runs at most once per lateEventsEvery and writes
// an audit event only when it changed something.
func (c *Campaign) HandleLateEvents(ctx context.Context, session *model.Session) error {
	ae := NewAuditEvent("Campaign.HandleLateEvents", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	now := time.Now()
	c.lateEventsMu.Lock()
	if !c.lateEventsRanAt.IsZero() && now.Sub(c.lateEventsRanAt) < lateEventsEvery {
		c.lateEventsMu.Unlock()
		return nil
	}
	c.lateEventsRanAt = now
	c.lateEventsMu.Unlock()

	since := now.Add(-lateEventsWindow)
	campaigns, err := c.CampaignRepository.GetLateEventCampaigns(ctx, since)
	if err != nil {
		return errs.Wrap(err)
	}
	var written int64
	changed := []string{}
	failed := []string{}
	for _, campaign := range campaigns {
		var n int64
		var err error
		switch {
		case campaign.AnonymizedAt != nil:
			n, err = c.CampaignRepository.AnonymizeLateEvents(ctx, campaign.ID, since)
		case campaign.ClosedAt != nil && campaign.DataAnonymizedAt != nil &&
			!campaign.DataAnonymizedAt.Before(*campaign.ClosedAt):
			n, err = c.CampaignRepository.ScrubLateEvents(ctx, campaign.ID, since)
		default:
			continue
		}
		// one failed campaign must not hold up the others, it is tried again
		// on the next run
		if err != nil {
			c.Logger.Errorw("failed to anonymize late events of campaign", "campaignID", campaign.ID.String(), "error", err)
			failed = append(failed, campaign.ID.String())
			continue
		}
		if n > 0 {
			written += n
			changed = append(changed, campaign.ID.String())
			c.clearProxySessions(campaign.ID)
		}
	}
	// written only when something changed. A campaign that keeps failing is
	// tried on every run and is in the error log, an event per run would fill
	// the audit log
	if written == 0 {
		return nil
	}
	c.Logger.Warnw("events added after a close or anonymize were anonymized", "events", written, "campaigns", len(changed))
	ae.Details["campaignIds"] = changed
	ae.Details["events"] = written
	if len(failed) > 0 {
		ae.Details["failedCampaignIds"] = failed
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// Create creates a new campaign
func (c *Campaign) Create(
	ctx context.Context,
	session *model.Session,
	campaign *model.Campaign,
) (_ *uuid.UUID, err error) {
	// program_id is owned by the program feature; a client campaign request can
	// never set it, or it would hide and lock a campaign no program owns
	campaign.ProgramID = nullable.Nullable[uuid.UUID]{}
	// closed at, anonymized at and data anonymized at are written only by the
	// close and anonymize actions, never taken from a request
	campaign.ClosedAt = nullable.Nullable[time.Time]{}
	campaign.AnonymizedAt = nullable.Nullable[time.Time]{}
	campaign.DataAnonymizedAt = nullable.Nullable[time.Time]{}
	ae := NewAuditEvent("Campaign.Create", session)
	defer c.auditDone(ae, &err)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	if len(campaign.RecipientGroupIDs) == 0 {
		return nil, validate.WrapErrorWithField(errors.New("no groups provided"), "Recipient Groups")
	}
	unlockCompany, err := refuseDeletingCompany(ctx, c.CompanyRepository, optionalID(campaign.CompanyID))
	if err != nil {
		return nil, err
	}
	defer unlockCompany()

	// handle backward compatibility: convert old single webhook to new array format
	if campaign.WebhookID.IsSpecified() && !campaign.WebhookID.IsNull() {
		webhookID := campaign.WebhookID.MustGet()
		// set default values for old fields if not specified
		if !campaign.WebhookIncludeData.IsSpecified() {
			campaign.WebhookIncludeData.Set(model.WebhookDataLevelFull)
		}
		if !campaign.WebhookEvents.IsSpecified() {
			campaign.WebhookEvents.Set(0)
		}
		// convert to new array format
		webhookConfig := &model.CampaignWebhook{
			WebhookID:          nullable.NewNullableWithValue(webhookID),
			WebhookIncludeData: campaign.WebhookIncludeData,
			WebhookEvents:      campaign.WebhookEvents,
		}
		campaign.Webhooks.Set([]*model.CampaignWebhook{webhookConfig})
		// clear old fields
		campaign.WebhookID.SetNull()
	}

	// validate new webhooks array
	if campaign.Webhooks.IsSpecified() && !campaign.Webhooks.IsNull() {
		webhooks := campaign.Webhooks.MustGet()
		for _, wh := range webhooks {
			if err := wh.Validate(); err != nil {
				return nil, errs.Wrap(err)
			}
		}
	}
	// if the schedule type is scheduled, set the start time to start of day and end to the end of the last day
	if campaign.ConstraintWeekDays.IsSpecified() && !campaign.ConstraintWeekDays.IsNull() {
		// send times, week days and daily hours must all be set before the
		// windows are built
		if err := campaign.ValidateScheduledTimes(); err != nil {
			return nil, errs.Wrap(err)
		}
		if err := c.updateSchedulesCampaignStartAndEndDates(campaign); err != nil {
			return nil, errs.Wrap(err)
		}
	}
	// late-schedule (indicated by a non-null schedule_at) is not compatible with self-managed campaigns
	if campaign.ScheduleAt.IsSpecified() && !campaign.ScheduleAt.IsNull() {
		if campaign.IsSelfManaged() {
			return nil, validate.WrapErrorWithField(
				errors.New("late scheduling is not available for self-managed campaigns"),
				"scheduleAt",
			)
		}
		// scheduleAt must be in the future
		scheduleAt := campaign.ScheduleAt.MustGet()
		if !scheduleAt.After(time.Now().UTC()) {
			return nil, validate.WrapErrorWithField(
				errors.New("schedule time must be in the future"),
				"scheduleAt",
			)
		}
		// send_start_at must be more than 24h after schedule_at
		if campaign.SendStartAt.IsSpecified() && !campaign.SendStartAt.IsNull() {
			sendStartAt := campaign.SendStartAt.MustGet()
			if sendStartAt.Sub(scheduleAt) < 24*time.Hour {
				return nil, validate.WrapErrorWithField(
					errors.New("send start must be at least 24 hours after the schedule-at time"),
					"scheduleAt",
				)
			}
		}
	}
	// a request with only templateID gets a pool of that one template
	campaign.NormalizeTemplatePool()
	// validate
	if err := campaign.Validate(); err != nil {
		return nil, errs.Wrap(err)
	}
	// every referenced record must be global or owned by the campaign company
	if err := ValidateCompanyRefs(
		ctx,
		c.CampaignRepository.DB,
		companyIDPtr(campaign.CompanyID),
		campaignCompanyRefs(campaign),
	); err != nil {
		return nil, err
	}
	// every pool template must exist, be usable and share the settings the
	// campaign copies from its first template
	poolTemplates, err := c.validateTemplatePool(ctx, campaign)
	if err != nil {
		return nil, err
	}
	cTemplate := poolTemplates[0]
	// every language the routing can pick must be sendable by every pool
	// template, the routes are checked again when the campaign is scheduled.
	// With the Language field the languages the group members have count.
	if routeBy, fallback, routes, err := c.languageRoutingOf(ctx, campaign); err != nil {
		return nil, err
	} else if reachable, err := c.reachableLanguages(ctx, routeBy, campaign); err != nil {
		return nil, errs.Wrap(err)
	} else if _, err := c.checkPoolLanguages(ctx, companyIDPtr(campaign.CompanyID), routeBy, fallback, routes, campaign.TemplatePool(), reachable); err != nil {
		return nil, err
	}
	// the training nature is owned by the template, never the client. Set it from
	// the template so the campaign row carries it from creation, before any
	// schedule snapshot, and a crafted request cannot flip it.
	isTrainingTemplate := false
	if v, err := cTemplate.IsTraining.Get(); err == nil {
		isTrainingTemplate = v
	}
	campaign.IsTraining = nullable.NewNullableWithValue(isTrainingTemplate)
	// check uniqueness
	var companyID *uuid.UUID
	if cid, err := campaign.CompanyID.Get(); err == nil {
		companyID = &cid
	}
	name := campaign.Name.MustGet()
	isOK, err := repository.CheckNameIsUnique(
		ctx,
		c.CampaignRepository.DB,
		"campaigns",
		name.String(),
		companyID,
		nil,
	)
	if err != nil {
		c.Logger.Errorw("failed to check campaign uniqueness", "error", err)
		return nil, errs.Wrap(err)
	}
	if !isOK {
		c.Logger.Debugw("campaign name is already taken", "error", name.String())
		return nil, validate.WrapErrorWithField(errors.New("is not unique"), "name")
	}
	// validate allow deny list selections
	if err := c.validateAllowDenyIsSameTypeByIDs(ctx, campaign); err != nil {
		return nil, errs.Wrap(err)
	}
	// a group that is being deleted can not be used. The read locks of the
	// groups are held until the campaign and its group links are written, see
	// deleteMarkLock
	unlockGroups := groupDeleteLock.read(campaign.RecipientGroupIDs.MustGet()...)
	defer unlockGroups()
	if deleting, err := c.RecipientGroupRepository.AnyBeingDeleted(ctx, campaign.RecipientGroupIDs.MustGet()); err != nil {
		return nil, errs.Wrap(err)
	} else if deleting {
		return nil, validate.WrapErrorWithField(errGroupDeleting, "Recipient Groups")
	}
	// check there is atleast one valid group
	// and remove any empty groups
	validGroups := []*uuid.UUID{}
	for _, groupID := range campaign.RecipientGroupIDs.MustGet() {
		count, err := c.RecipientGroupRepository.GetRecipientCount(ctx, groupID)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		if count > 0 {
			validGroups = append(validGroups, groupID)
		}
	}
	if len(validGroups) == 0 {
		return nil, errs.NewValidationError(
			errors.New("Selected groups have no recipients"),
		)
	}
	campaign.RecipientGroupIDs.Set(validGroups)
	// save
	id, err := c.CampaignRepository.Insert(ctx, campaign)
	if err != nil {
		c.Logger.Errorw("failed to create campaign", "error", err)
		return nil, errs.Wrap(err)
	}
	// a failure after the insert removes the half made campaign, so it does
	// not stay in the list and a retry does not collide on the name
	defer func() {
		if err == nil {
			return
		}
		if delErr := c.deleteByID(context.WithoutCancel(ctx), session, id, false); delErr != nil {
			c.Logger.Errorw("failed to remove campaign that was not created", "campaignID", id.String(), "error", delErr)
		}
	}()

	// save webhook configurations if present
	if campaign.Webhooks.IsSpecified() && !campaign.Webhooks.IsNull() {
		webhooks := campaign.Webhooks.MustGet()
		if len(webhooks) > 0 {
			err = c.CampaignRepository.AddWebhooks(ctx, id, webhooks)
			if err != nil {
				c.Logger.Errorw("failed to add webhooks to campaign", "error", err)
				return nil, errs.Wrap(err)
			}
		}
	}

	// save script configurations if present
	if campaign.Scripts.IsSpecified() && !campaign.Scripts.IsNull() {
		scripts := campaign.Scripts.MustGet()
		if len(scripts) > 0 {
			// validate before AddScripts so a missing scriptID fails as a clean
			// error instead of panicking on the MustGet inside the repository
			for _, ca := range scripts {
				if ca == nil {
					return nil, errs.Wrap(errors.New("script entry cannot be null"))
				}
				if err := ca.Validate(); err != nil {
					return nil, errs.Wrap(err)
				}
			}
			err = c.CampaignRepository.AddScripts(ctx, id, scripts)
			if err != nil {
				c.Logger.Errorw("failed to add scripts to campaign", "error", err)
				return nil, errs.Wrap(err)
			}
		}
	}

	createdCampaign, err := c.CampaignRepository.GetByID(
		ctx,
		id,
		&repository.CampaignOption{
			WithRecipientGroups: true,
			WithAllowDeny:       true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return nil, errs.Wrap(err)
	}
	if createdCampaign.ScheduleAt.IsSpecified() && !createdCampaign.ScheduleAt.IsNull() {
		// Late scheduling: the jitter is already saved by Insert, so the task runner
		// can apply it when schedule() is called hours later. The in memory copy on
		// createdCampaign is set too for code that reads it before then.
		createdCampaign.JitterMin = campaign.JitterMin
		createdCampaign.JitterMax = campaign.JitterMax
		err = c.setMostNotableCampaignEvent(ctx, createdCampaign, data.EVENT_CAMPAIGN_PENDING_SCHEDULE)
		if err != nil {
			return nil, errs.Wrap(err)
		}
	} else {
		// Immediate scheduling: jitter lives in memory only for this call, never written to DB.
		createdCampaign.JitterMin = campaign.JitterMin
		createdCampaign.JitterMax = campaign.JitterMax
		// the campaign, its groups, webhooks and scripts exist, a delete from
		// here on finds them. The sends are written by schedule, which takes the
		// locks again
		unlockGroups()
		unlockCompany()
		err = c.schedule(ctx, session, createdCampaign)
		if err != nil {
			c.Logger.Errorw("failed to schedule campaign", "error", err)
			return nil, errs.Wrap(err)
		}
	}
	ae.Details["id"] = id.String()
	ae.Details["templateIds"] = uuidStrings(campaign.TemplatePool())
	ae.Details["templateMixBy"] = campaign.TemplateMixField()
	if routeBy := campaign.LanguageRouteField(); routeBy != "" {
		// the route keys are recipient values, only their count is logged
		ae.Details["languageRouteBy"] = routeBy
		ae.Details["languageDefault"] = campaign.LanguageDefault.MustGet()
		ae.Details["languageRouteCount"] = model.LanguageRouteCount(campaign.LanguageRoutes)
	}
	c.AuditLogAuthorized(ae)
	return id, nil
}

// schedule campaign schedules the campaign
// this is a service method that does not perform auth, use with consideration
// applyJitter applies random jitter to a time based on jitter min/max in minutes
// if min is negative of max (symmetric), uses uniform distribution from min to max
// e.g., min=-10, max=10 means randomly offset anywhere from -10 to +10 minutes
// clamps the result to stay within startBound and endBound
func applyJitter(baseTime time.Time, jitterMin, jitterMax int, startBound, endBound time.Time) time.Time {
	if jitterMin == 0 && jitterMax == 0 {
		return baseTime
	}

	var randomJitter int

	// check if symmetric jitter (min = -max)
	if jitterMin == -jitterMax {
		// symmetric: uniform distribution from -max to +max
		randomJitter = rand.Intn(2*jitterMax+1) - jitterMax
	} else {
		// asymmetric: generate random jitter between min and max
		jitterRange := jitterMax - jitterMin
		if jitterRange > 0 {
			randomJitter = jitterMin + rand.Intn(jitterRange+1)
		} else {
			randomJitter = jitterMin
		}
	}

	jitteredTime := baseTime.Add(time.Duration(randomJitter) * time.Minute)

	// clamp to campaign bounds
	if jitteredTime.Before(startBound) {
		return startBound
	}
	if jitteredTime.After(endBound) {
		return endBound
	}

	return jitteredTime
}

// lureCodeAllocator hands out codes drawn up front for one schedule run. A
// campaign not using codes gets an empty allocator, so its recipients keep
// resolving by campaign recipient UUID alone.
type lureCodeAllocator struct {
	codes []lure.Code
	next  int
	state lureCodeAllocatorState
}

// lureCodeAllocatorState carries what a redraw needs.
type lureCodeAllocatorState struct {
	// false for a query mode campaign, which separates wanting no codes from a
	// batch that ran short
	enabled   bool
	algorithm lure.Algorithm
	length    int
}

// applyTo sets the next unused code on a recipient.
//
// Over drawing is harmless, an uninserted code is never claimed. Running short
// is not: the recipient would fall back to a query URL in a campaign whose point
// is the path form. The batch covers the worst case, so a shortfall is a bug.
func (a *lureCodeAllocator) applyTo(campaignRecipient *model.CampaignRecipient) error {
	var display nullable.Nullable[string]
	display.SetNull()
	if a != nil && a.state.enabled {
		if a.next >= len(a.codes) {
			return errs.Wrap(errors.New(
				"ran out of allocated lure codes while scheduling this campaign",
			))
		}
		display = nullable.NewNullableWithValue(a.codes[a.next].Display)
		a.next++
	}
	campaignRecipient.LureCode = display
	return nil
}

// newLureCodeAllocator draws every code a schedule run needs in one batch.
func (c *Campaign) newLureCodeAllocator(
	ctx context.Context,
	campaign *model.Campaign,
	count int,
) (*lureCodeAllocator, error) {
	if !campaign.UsesLureCodePath() || count <= 0 || c.LureCodeService == nil {
		return &lureCodeAllocator{}, nil
	}
	_, algorithm, length := campaign.LureSettings()
	codes, err := c.LureCodeService.AllocateBatch(ctx, algorithm, length, count)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return &lureCodeAllocator{
		codes: codes,
		state: lureCodeAllocatorState{
			enabled:   true,
			algorithm: algorithm,
			length:    length,
		},
	}, nil
}

// lureCodeInsertRetries bounds the redraws on insert. Allocation checks a code
// is free, but the insert lands later, so a concurrent schedule run or an
// operator setting a custom code can claim it in between.
const lureCodeInsertRetries = 3

// lureCodeUniqueKey is the unique index of the lure code, as each engine
// names it in a violation
var lureCodeUniqueKey = repository.UniqueKey{
	SQLite:   "campaign_recipients.lure_code",
	Postgres: "idx_campaign_recipients_lure_code",
}

// isLureCodeConflict reports whether an insert failed because the code was taken
// between allocation and insert. Only the lure code index matches, so an
// unrelated constraint is never swallowed and retried.
func isLureCodeConflict(err error) bool {
	return repository.IsUniqueViolation(err, lureCodeUniqueKey)
}

// insertScheduledRecipient inserts one scheduled recipient, redrawing its code if
// it was claimed between allocation and insert. The loop has no transaction to
// roll back, so a losing race would otherwise abort a half written schedule.
// campaignAnonymous reports whether a campaign is anonymous, failing closed: if the
// flag cannot be read it returns true so identity is protected rather than exposed.
func campaignAnonymous(campaign *model.Campaign) bool {
	if campaign == nil {
		return true
	}
	isAnon, err := campaign.IsAnonymous.Get()
	if err != nil {
		return true
	}
	return isAnon
}

// errRecipientTemplateHidden is returned by per recipient views that would show
// which template a person got on an anonymous campaign with several templates
var errRecipientTemplateHidden = errs.NewCustomError(
	errors.New("not available on an anonymous campaign with several templates"),
)

// recipientTemplateHidden reports whether per recipient views must not show which
// template a recipient got. That is an anonymous campaign that uses more than one
// template. It fails closed when the template use can not be read.
func (c *Campaign) recipientTemplateHidden(ctx context.Context, campaign *model.Campaign) (bool, error) {
	if !campaignAnonymous(campaign) {
		return false, nil
	}
	campaignID, err := campaign.ID.Get()
	if err != nil {
		return true, nil
	}
	many, err := c.CampaignRepository.HasTemplateGroupDataByCampaignID(ctx, &campaignID)
	if err != nil {
		return true, errs.Wrap(err)
	}
	return many, nil
}

// errRecipientContentHidden is returned by per recipient views that would show
// which template or language a person got on an anonymous campaign with
// several templates or languages
var errRecipientContentHidden = errs.NewCustomError(
	errors.New("not available on an anonymous campaign with several templates or languages"),
)

// recipientContentHidden reports whether per recipient views must not show
// which template or which language a recipient got. That is an anonymous
// campaign that uses more than one template or more than one language. It
// fails closed when the use can not be read.
func (c *Campaign) recipientContentHidden(ctx context.Context, campaign *model.Campaign) (bool, error) {
	if hidden, err := c.recipientTemplateHidden(ctx, campaign); err != nil || hidden {
		return true, err
	}
	if !campaignAnonymous(campaign) {
		return false, nil
	}
	campaignID, err := campaign.ID.Get()
	if err != nil {
		return true, nil
	}
	many, err := c.CampaignRepository.HasLanguageGroupDataByCampaignID(ctx, &campaignID)
	if err != nil {
		return true, errs.Wrap(err)
	}
	return many, nil
}

// applyAnonymousSnapshot assigns the stable random pseudonym and snapshots the
// grouping attributes onto a campaign recipient for an anonymous campaign; it does
// nothing for a normal campaign.
func (c *Campaign) applyAnonymousSnapshot(
	campaign *model.Campaign,
	campaignRecipient *model.CampaignRecipient,
	recipient *model.Recipient,
) {
	if !campaignAnonymous(campaign) {
		return
	}
	campaignRecipient.AnonymizedID = nullable.NewNullableWithValue(uuid.New())
	position := ""
	if v, err := recipient.Position.Get(); err == nil {
		position = v.String()
	}
	department := ""
	if v, err := recipient.Department.Get(); err == nil {
		department = v.String()
	}
	campaignRecipient.Position = nullable.NewNullableWithValue(position)
	campaignRecipient.Department = nullable.NewNullableWithValue(department)
}

// anonymizeEventForRecipient strips identity from an event and stamps the recipient's
// pseudonym. It fails closed: with a pseudonym it always strips and stamps it;
// without one it strips (uncounted) only for an anonymous campaign, and does
// nothing for a normal campaign.
func anonymizeEventForRecipient(isAnonymous bool, campaignRecipient *model.CampaignRecipient, event *model.CampaignEvent) {
	// a pseudonym is present only on anonymous campaigns: strip identity and stamp it
	if campaignRecipient != nil {
		if aid, err := campaignRecipient.AnonymizedID.Get(); err == nil {
			event.Anonymize(&aid)
			return
		}
	}
	// no pseudonym: strip (uncounted) only when the campaign is anonymous
	if isAnonymous {
		event.Anonymize(nil)
	}
}

func (c *Campaign) insertScheduledRecipient(
	ctx context.Context,
	allocator *lureCodeAllocator,
	campaignRecipient *model.CampaignRecipient,
) error {
	for attempt := 0; ; attempt++ {
		_, err := c.CampaignRecipientRepository.Insert(ctx, campaignRecipient)
		if err == nil {
			return nil
		}
		if attempt >= lureCodeInsertRetries ||
			!isLureCodeConflict(err) ||
			allocator == nil ||
			!allocator.state.enabled ||
			c.LureCodeService == nil {
			return errs.Wrap(err)
		}
		c.Logger.Infow("lure code was claimed between allocation and insert, redrawing",
			"attempt", attempt+1,
		)
		codes, drawErr := c.LureCodeService.AllocateBatch(
			ctx,
			allocator.state.algorithm,
			allocator.state.length,
			1,
		)
		if drawErr != nil || len(codes) == 0 {
			return errs.Wrap(err)
		}
		campaignRecipient.LureCode = nullable.NewNullableWithValue(codes[0].Display)
	}
}

// insertScheduledRecipients writes the materialized campaign recipients. With no
// lure codes it inserts them in one transaction so the rows share a single fsync;
// per row autocommit is fsync bound and made a large campaign exceed the server
// write timeout during create. Lure code campaigns keep the per row path, because a
// code redraw on a conflict runs on a second connection and would block on the
// transaction's own write lock.
func (c *Campaign) insertScheduledRecipients(
	ctx context.Context,
	allocator *lureCodeAllocator,
	campaignRecipients []*model.CampaignRecipient,
) error {
	if allocator != nil && allocator.state.enabled {
		for _, cr := range campaignRecipients {
			if err := c.insertScheduledRecipient(ctx, allocator, cr); err != nil {
				return err
			}
		}
		return nil
	}
	return c.CampaignRecipientRepository.DB.Transaction(func(tx *gorm.DB) error {
		txRepo := &repository.CampaignRecipient{DB: tx}
		for _, cr := range campaignRecipients {
			if _, err := txRepo.Insert(ctx, cr); err != nil {
				return err
			}
		}
		return nil
	})
}

// snapshotLureSettings copies the template's lure URL settings and training flag
// onto the campaign while it still holds no recipients.
//
// A campaign holding recipients has links out that resolve through those rows,
// so reading the template again could hand a new recipient a different URL form
// than the ones already delivered. That is the self managed case, where a
// reschedule keeps existing recipients. A non self managed reschedule deletes
// them all first and so does read the template again, which is safe because its
// recipients are recreated with new IDs and the old links die either way.
//
// A template that could not be read leaves the snapshot unwritten rather than
// settling on the defaults, because the write closes the question for good and a
// transient error would otherwise mark a path mode campaign as query mode with
// no way back while it holds recipients. Such a failure is returned. A normal
// campaign schedules on, so a lure setting cannot stop it, while a hidden
// program campaign is removed and made again, see getOrCreateStepCampaign, so
// a training step never sends as phishing.
func (c *Campaign) snapshotLureSettings(
	ctx context.Context,
	session *model.Session,
	campaign *model.Campaign,
) error {
	campaignID, err := campaign.ID.Get()
	if err != nil {
		return errs.Wrap(err)
	}
	hasRecipients, err := c.CampaignRecipientRepository.HasRecipientsByCampaignID(
		ctx,
		&campaignID,
	)
	if err != nil {
		// leaving the settings alone keeps the campaign consistent with whatever
		// its recipients already resolve through
		c.Logger.Errorw("failed to check for existing recipients, keeping lure settings",
			"error", err,
		)
		return errs.Wrap(err)
	}
	if hasRecipients {
		return nil
	}

	mode := data.LureURLModeQuery
	algorithm := string(lure.DefaultAlgorithm)
	length := lure.DefaultLength
	isTraining := false

	// the first template stands for the whole pool, since pool templates must
	// agree on these settings
	templateID, err := campaign.TemplateID.Get()
	if err != nil {
		// the template is gone, so the defaults below would be a guess that
		// overwrites a snapshot taken while the template still existed
		c.Logger.Errorw("campaign has no template, leaving the snapshot unwritten",
			"campaignID", campaignID.String(),
		)
		return errs.Wrap(err)
	}
	cTemplate, err := c.CampaignTemplateService.GetByID(
		ctx,
		session,
		&templateID,
		&repository.CampaignTemplateOption{},
	)
	if err != nil || cTemplate == nil {
		c.Logger.Errorw("could not read lure settings from template, leaving the snapshot unwritten",
			"campaignID", campaignID.String(),
			"templateID", templateID.String(),
			"error", err,
		)
		if err == nil {
			err = errors.New("template not found")
		}
		return errs.Wrap(err)
	}
	if v, err := cTemplate.LureURLMode.Get(); err == nil && data.IsValidLureURLMode(v) {
		mode = v
	}
	if v, err := cTemplate.LureCodeAlgo.Get(); err == nil && lure.IsValidAlgorithm(lure.Algorithm(v)) {
		algorithm = v
	}
	if v, err := cTemplate.LureCodeLength.Get(); err == nil && v >= lure.MinLength && v <= lure.MaxLength {
		length = v
	}
	if v, err := cTemplate.IsTraining.Get(); err == nil {
		isTraining = v
	}
	campaign.LureURLMode = nullable.NewNullableWithValue(mode)
	campaign.LureCodeAlgo = nullable.NewNullableWithValue(algorithm)
	campaign.LureCodeLength = nullable.NewNullableWithValue(length)
	campaign.IsTraining = nullable.NewNullableWithValue(isTraining)

	if err := c.CampaignRepository.SetLureSettingsByID(
		ctx,
		&campaignID,
		mode,
		algorithm,
		length,
		isTraining,
	); err != nil {
		// the in memory campaign still carries them, so this run allocates
		// correctly even unpersisted
		c.Logger.Errorw("failed to persist lure settings snapshot", "error", err)
		return errs.Wrap(err)
	}
	return nil
}

func (c *Campaign) schedule(
	ctx context.Context,
	session *model.Session,
	campaign *model.Campaign,
) error {
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.Logger.Errorw("failed to create campaign", "error", err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		return errs.ErrAuthorizationFailed
	}
	// the sends are written under the read locks of the company and the
	// groups, so a delete mark of either sees them. A campaign of a company
	// that is being deleted is not scheduled, the delete removes it
	unlockCompany, err := refuseDeletingCompany(ctx, c.CompanyRepository, optionalID(campaign.CompanyID))
	if err != nil {
		return err
	}
	defer unlockCompany()
	if campaign.RecipientGroupIDs.IsSpecified() && !campaign.RecipientGroupIDs.IsNull() {
		defer groupDeleteLock.read(campaign.RecipientGroupIDs.MustGet()...)()
	}
	// settle the lure settings before any row is written, so every recipient in
	// this run is allocated under the same rules. A failure is logged and the
	// campaign schedules on with the settings it holds
	_ = c.snapshotLureSettings(ctx, session, campaign)
	// the pool and the language of each new row are settled before any row is
	// written, so routing that picks a language a pool template can not send is
	// refused also for a late or repeated schedule
	pool, err := c.templatePool(ctx, campaign)
	if err != nil {
		return errs.Wrap(err)
	}
	languages, err := c.campaignLanguagesFor(ctx, campaign, pool)
	if err != nil {
		return err
	}

	// get all recipients and remove duplicates
	recipients := []*model.Recipient{}
	dubMap := map[string]bool{}
	if campaign.RecipientGroupIDs.IsSpecified() && !campaign.RecipientGroupIDs.IsNull() {
		for _, groupID := range campaign.RecipientGroupIDs.MustGet() {
			group, err := c.RecipientGroupRepository.GetByID(
				ctx,
				groupID,
				&repository.RecipientGroupOption{},
			)
			if err != nil {
				c.Logger.Errorw("failed to get recipient group by id", "error", err)
				return errs.Wrap(err)
			}
			// the members of a group that is being deleted get nothing
			if group.DeletingAt != nil {
				continue
			}

			var recps []*model.Recipient
			// dynamic groups resolve members via their filter query at schedule time
			isDynamic := group.IsDynamic.IsSpecified() && !group.IsDynamic.IsNull() && group.IsDynamic.MustGet()
			if isDynamic {
				result, err := c.RecipientGroupRepository.GetRecipientsByGroupID(
					ctx,
					groupID,
					&repository.RecipientOption{ExcludeSoftDeleted: true},
				)
				if err != nil {
					c.Logger.Errorw("failed to get dynamic group recipients", "error", err)
					return errs.Wrap(err)
				}
				recps = result.Rows
			} else {
				// static groups: reload with recipients preloaded from the junction table
				groupWithRecipients, err := c.RecipientGroupRepository.GetByID(
					ctx,
					groupID,
					&repository.RecipientGroupOption{
						WithRecipients: true,
					},
				)
				if err != nil {
					c.Logger.Errorw("failed to get recipient group recipients", "error", err)
					return errs.Wrap(err)
				}
				recps = groupWithRecipients.Recipients
				if recps == nil {
					c.Logger.Error("recipient group did not load recipients")
					return errors.New("recipient group did not load recipients")
				}
			}

			// exclude SCIM soft-deleted recipients (pending prune) from targeting
			activeRecps := make([]*model.Recipient, 0, len(recps))
			for _, recp := range recps {
				if recp.ScimSoftDeletedAt != nil {
					continue
				}
				activeRecps = append(activeRecps, recp)
			}
			recps = activeRecps

			// collect all and remove duplicates
			for _, recp := range recps {
				id := recp.ID.MustGet().String()
				if _, ok := dubMap[id]; ok {
					continue
				}
				dubMap[id] = true
				recipients = append(recipients, recp)
			}
		}
	}
	// handle self managed campaign
	// if this is a self-managed campaign, we must not remove existing
	// campaign-recipients when rescheduling as this would give them new IDs
	// which would mean previous sent links will not work anymore.
	// instead we must only add new recipients and remove the ones that are no longer in the recipient groups
	if campaign.IsSelfManaged() {
		if err := campaign.ValidateNoSendTimesSet(); err != nil {
			return errs.Wrap(err)
		}
		// sort by email when self managed
		sort.Slice(recipients, func(a, b int) bool {
			if v, err := recipients[a].Email.Get(); err == nil {
				if v2, err := recipients[b].Email.Get(); err == nil {
					return strings.ToLower(v.String()) > strings.ToLower(v2.String())
				}
			}
			return false
		})
		campaignID := campaign.ID.MustGet()
		// remove campaign-recipients that are not supplied in a re-schedule
		recipientIDs := make([]*uuid.UUID, len(recipients))
		for i, recp := range recipients {
			rid := recp.ID.MustGet()
			recipientIDs[i] = &rid
		}
		// enough for the worst case where every supplied recipient is new, unused
		// draws are discarded. before the delete below, so an exhausted code space
		// leaves the schedule untouched rather than half applied.
		allocator, err := c.newLureCodeAllocator(ctx, campaign, len(recipients))
		if err != nil {
			return errs.Wrap(err)
		}
		// find the recipients that are not already in the schedule
		newRecipients := []*model.Recipient{}
		for _, recipient := range recipients {
			// check if already exists
			rid := recipient.ID.MustGet()
			_, err := c.CampaignRecipientRepository.GetByCampaignAndRecipientID(
				ctx,
				&campaignID,
				&rid,
				&repository.CampaignRecipientOption{},
			)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				c.Logger.Errorw("failed to get campaign recipient by campaign and recipient id",
					"error", err,
				)
				return errs.Wrap(err)
			}
			// if exists, skip it
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			newRecipients = append(newRecipients, recipient)
		}
		// the emails of the languages the new rows get, before any row is
		// written or removed
		if err := c.checkStampEmails(ctx, languages, recipientLanguages(newRecipients)); err != nil {
			return err
		}
		// c.Logger.Debugw("keeping recpient IDs", recipientIDs)
		err = c.CampaignRecipientRepository.DeleteRecipientsNotIn(
			ctx,
			&campaignID,
			recipientIDs,
		)
		if err != nil {
			c.Logger.Errorw("failed to delete campaign recipients", "error", err)
			return errs.Wrap(err)
		}
		// each new recipient gets the pool template its "Balance per" group has
		// least of so far, then the one least used in the campaign, so a group
		// stays mixed also after a template is added.
		mixBy := campaign.TemplateMixField()
		templateCounts := map[uuid.UUID]int{}
		groupCounts := map[string]map[uuid.UUID]int{}
		if len(pool) > 1 && len(newRecipients) > 0 {
			existing, err := c.CampaignRecipientRepository.GetTemplateAssignments(ctx, &campaignID)
			if err != nil {
				return errs.Wrap(err)
			}
			var fallback *uuid.UUID
			if v, err := campaign.TemplateID.Get(); err == nil {
				fallback = &v
			}
			for _, row := range existing {
				tid := row.TemplateID
				if tid == nil {
					tid = fallback
				}
				if tid == nil {
					continue
				}
				templateCounts[*tid]++
				key := assignmentMixValue(row, mixBy)
				if groupCounts[key] == nil {
					groupCounts[key] = map[uuid.UUID]int{}
				}
				groupCounts[key][*tid]++
			}
		}
		keys := make([]string, len(newRecipients))
		for i, recipient := range newRecipients {
			keys[i] = recipientMixValue(recipient, mixBy)
			if groupCounts[keys[i]] == nil {
				groupCounts[keys[i]] = map[uuid.UUID]int{}
			}
		}
		rng := c.templateRand()
		for _, i := range groupByKey(keys, rng) {
			recipient := newRecipients[i]
			recpID := nullable.NewNullableWithValue(recipient.ID.MustGet())
			templateID := pickForGroup(groupCounts[keys[i]], templateCounts, pool, rng)
			campaignRecipient := &model.CampaignRecipient{
				RecipientID: recpID,
				CampaignID:  nullable.NewNullableWithValue(campaignID),
				SelfManaged: nullable.NewNullableWithValue(true),
				TemplateID:  nullable.NewNullableWithValue(templateID),
				Language:    languages.languageFor(recipient, templateID),
			}
			c.applyAnonymousSnapshot(campaign, campaignRecipient, recipient)
			if err := allocator.applyTo(campaignRecipient); err != nil {
				c.Logger.Errorw("failed to allocate lure code", "error", err)
				return err
			}
			// save campaign-recipient
			err = c.insertScheduledRecipient(ctx, allocator, campaignRecipient)
			if err != nil {
				c.Logger.Errorw("failed to create campaign", "error", err)
				return errs.Wrap(err)
			}
		}
		err = c.setMostNotableCampaignEvent(
			ctx,
			campaign,
			data.EVENT_CAMPAIGN_SELF_MANAGED,
		)
		if err != nil {
			// err is logged in method call
			return errs.Wrap(err)
		}

		return nil
	}
	if err := campaign.ValidateSendTimesSet(); err != nil {
		return errs.Wrap(err)
	}
	// set schedule with a even spread between startAt and end time. Days are cut
	// at UTC midnight, so the week day is read in UTC too
	startAt := campaign.SendStartAt.MustGet().UTC()
	endAt := campaign.SendEndAt.MustGet().UTC()
	recipientsCount := len(recipients)
	// no recipients, no schedule
	if recipientsCount == 0 {
		return fmt.Errorf("no recipients to schedule")
	}
	// the emails of the languages the rows get, before any row is written
	if err := c.checkStampEmails(ctx, languages, recipientLanguages(recipients)); err != nil {
		return err
	}
	campaignRecipients := make([]*model.CampaignRecipient, recipientsCount)
	// sort the recipients by the selected sort field and order
	sortOrder := campaign.SortOrder.MustGet().String()
	sortField := campaign.SortField.MustGet().String()
	recipients, known := sortRecipients(recipients, sortOrder, sortField)
	if !known {
		c.Logger.Errorw("unknown recipient sort field, recipients are not sorted",
			"campaign", campaign.Name.MustGet().String(),
			"sortField", sortField,
		)
	}
	// schedule the emails
	if recipientsCount == 0 {
		return fmt.Errorf("no recipients to schedule for '%s'", campaign.Name.MustGet())
	}
	scheduledEvent := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SCHEDULED]

	// before any row is written, so an exhausted code space fails before the
	// campaign is half scheduled
	allocator, err := c.newLureCodeAllocator(ctx, campaign, recipientsCount)
	if err != nil {
		return errs.Wrap(err)
	}

	// give each recipient a template from the pool. recipients are already in
	// schedule order, so ones scheduled one after another rarely share a
	// template. sends due in the same sender run go out together, and jitter
	// can swap close neighbours.
	mixBy := campaign.TemplateMixField()
	keys := make([]string, len(recipients))
	for i, recipient := range recipients {
		keys[i] = recipientMixValue(recipient, mixBy)
	}
	assigned := assignTemplates(keys, pool, c.templateRand())
	templateByRecipient := make(map[uuid.UUID]uuid.UUID, len(recipients))
	for i, recipient := range recipients {
		templateByRecipient[recipient.ID.MustGet()] = assigned[i]
	}
	templateFor := func(recipient *model.Recipient) nullable.Nullable[uuid.UUID] {
		return nullable.NewNullableWithValue(templateByRecipient[recipient.ID.MustGet()])
	}
	languageFor := func(recipient *model.Recipient) nullable.Nullable[string] {
		return languages.languageFor(recipient, templateByRecipient[recipient.ID.MustGet()])
	}

	// get jitter values if specified
	jitterMin := 0
	jitterMax := 0
	if campaign.JitterMin.IsSpecified() && !campaign.JitterMin.IsNull() {
		jitterMin = campaign.JitterMin.MustGet()
	}
	if campaign.JitterMax.IsSpecified() && !campaign.JitterMax.IsNull() {
		jitterMax = campaign.JitterMax.MustGet()
	}
	c.Logger.Debugw("scheduling campaign with jitter",
		"campaignName", campaign.Name.MustGet(),
		"jitterMin", jitterMin,
		"jitterMax", jitterMax,
	)

	// handle single recipient
	if recipientsCount == 1 {
		recpID := nullable.NewNullableWithValue(recipients[0].ID.MustGet())
		campaignID := nullable.NewNullableWithValue(campaign.ID.MustGet())
		jitteredStartAt := applyJitter(startAt, jitterMin, jitterMax, startAt, endAt)
		campaignRecipient := &model.CampaignRecipient{
			RecipientID:    recpID,
			CampaignID:     campaignID,
			SendAt:         nullable.NewNullableWithValue(jitteredStartAt),
			NotableEventID: nullable.NewNullableWithValue(*scheduledEvent),
			TemplateID:     templateFor(recipients[0]),
			Language:       languageFor(recipients[0]),
		}
		c.applyAnonymousSnapshot(campaign, campaignRecipient, recipients[0])
		if err := allocator.applyTo(campaignRecipient); err != nil {
			c.Logger.Errorw("failed to allocate lure code", "error", err)
			return err
		}
		err := c.insertScheduledRecipient(ctx, allocator, campaignRecipient)
		if err != nil {
			c.Logger.Errorw("failed to create campaign", "error", err)
			return errs.Wrap(err)
		}
		err = c.setMostNotableCampaignEvent(
			ctx,
			campaign,
			data.EVENT_CAMPAIGN_SCHEDULED,
		)
		if err != nil {
			// err is logged in method call
			return errs.Wrap(err)
		}
		return nil
	}
	// handle delivery schedule with specific week days
	// it is when there a start and end date, specific weekdays and times ranges to send in.
	if campaign.ConstraintWeekDays.IsSpecified() && !campaign.ConstraintWeekDays.IsNull() {
		c.Logger.Debugw("schedule campaign with contraints",
			"campaignName", campaign.Name.MustGet(),
		)
		slots, err := model.DailySlots(
			startAt,
			endAt,
			campaign.ConstraintWeekDays.MustGet().AsSlice(),
			campaign.ConstraintStartTime.MustGet(),
			campaign.ConstraintEndTime.MustGet(),
			campaign.DailySlotTimeZone(),
		)
		if err != nil {
			return errs.Wrap(err)
		}
		campaignDuration := time.Duration(0)
		// first we calculate the diff, so we know the offset for we need to push between each in range moment
		for _, slot := range slots {
			// the number of minutes the campaign spans on this delivery day
			campaignDuration += slot.End.Sub(slot.Start)
		}
		//  interval is the minutes between each recipient schedule
		//interval := int(campaignDuration.Minutes()) / (recipientsCount - 1) // -1 as the first send it placed at the start time
		interval := time.Duration(campaignDuration.Nanoseconds() / int64(recipientsCount-1))
		// schedule each recipient
		// iterate through the time again and progess on each interval until all recipients are set
		c.Logger.Debugw("campaign interval", "interval", interval)
		for _, slot := range slots {
			c.Logger.Debugw("scheduling date", "slotStart", slot.Start)
			// iterate over the hours in the day and jump each interval
			// if over the end time, break and skip to next day, saving the surplus of interval minutes
			// to be added to next send
			dayConstraintStart := slot.Start
			dayConstraintEnd := slot.End
			currentDayStart := dayConstraintStart
			for currentDayStart.Before(dayConstraintEnd) || currentDayStart.Equal(dayConstraintEnd) {
				c.Logger.Debugw("scheduling date at", "currentDayStart", currentDayStart)
				// check if we have any recipients left
				if len(recipients) == 0 {
					break
				}
				// get the next recipient
				recipient := recipients[0]
				recipients = recipients[1:]
				// apply jitter to send time, clamped to daily constraint bounds
				jitteredTime := applyJitter(currentDayStart, jitterMin, jitterMax, dayConstraintStart, dayConstraintEnd)
				// save
				campaignRecipient := &model.CampaignRecipient{
					RecipientID:    recipient.ID,
					CampaignID:     campaign.ID,
					SendAt:         nullable.NewNullableWithValue(jitteredTime),
					NotableEventID: nullable.NewNullableWithValue(*scheduledEvent),
					TemplateID:     templateFor(recipient),
					Language:       languageFor(recipient),
				}
				c.applyAnonymousSnapshot(campaign, campaignRecipient, recipient)
				if err := allocator.applyTo(campaignRecipient); err != nil {
					c.Logger.Errorw("failed to allocate lure code", "error", err)
					return err
				}
				err := c.insertScheduledRecipient(ctx, allocator, campaignRecipient)
				if err != nil {
					c.Logger.Errorw("failed to create campaign", "error", err)
					return errs.Wrap(err)
				}
				// check if we are over the end time
				currentDayStart = currentDayStart.Add(interval * time.Duration(1))

			}
		}
		err = c.setMostNotableCampaignEvent(
			ctx,
			campaign,
			data.EVENT_CAMPAIGN_SCHEDULED,
		)
		if err != nil {
			// err is logged in method call
			return errs.Wrap(err)
		}

		return nil
	}

	// handle basic delivery schedule
	// it is when there is no constraints, equal distribution between start and end datetime
	campaignDuration := endAt.Sub(startAt)
	// Calculate interval between emails
	// TODO make this work in minutes
	interval := time.Duration(campaignDuration.Nanoseconds() / int64(recipientsCount-1))
	for i, recipient := range recipients {
		// calculate base time from original schedule, not previous jittered time
		baseTime := startAt.Add(time.Duration(i) * interval)
		// apply jitter to send time
		jitteredSentAt := applyJitter(baseTime, jitterMin, jitterMax, startAt, endAt)
		// todo perhaps this array is unnecesssary
		//recpID := recipient.ID.MustGet()
		//campaignID := campaign.ID.MustGet()
		campaignRecipients[i] = &model.CampaignRecipient{
			RecipientID:    recipient.ID,
			CampaignID:     campaign.ID,
			SendAt:         nullable.NewNullableWithValue(jitteredSentAt),
			NotableEventID: nullable.NewNullableWithValue(*scheduledEvent),
			TemplateID:     templateFor(recipient),
			Language:       languageFor(recipient),
		}
		c.applyAnonymousSnapshot(campaign, campaignRecipients[i], recipient)
		if err := allocator.applyTo(campaignRecipients[i]); err != nil {
			c.Logger.Errorw("failed to allocate lure code", "error", err)
			return err
		}
	}
	// insert all rows in one transaction so a large campaign does not exceed the
	// server write timeout from per row fsyncs
	if err = c.insertScheduledRecipients(ctx, allocator, campaignRecipients); err != nil {
		c.Logger.Errorw("failed to create campaign", "error", err)
		return errs.Wrap(err)
	}
	err = c.setMostNotableCampaignEvent(
		ctx,
		campaign,
		data.EVENT_CAMPAIGN_SCHEDULED,
	)
	if err != nil {
		// err is logged in method call
		return errs.Wrap(err)
	}
	return nil
}

// recipientSortKey gives the lower cased value a recipient is sorted by and
// false when the recipient has no value for the field. The field keys are the
// values vo.NewCampaignSortField allows. name sorts by first name, then last
// name. The last result is false for a field that is not known.
func recipientSortKey(r *model.Recipient, sortField string) (string, bool, bool) {
	str := func(v string, err error) (string, bool, bool) {
		if err != nil {
			return "", false, true
		}
		return strings.ToLower(v), true, true
	}
	switch sortField {
	case "email":
		v, err := r.Email.Get()
		return str(v.String(), err)
	case "name":
		first, _ := r.FirstName.Get()
		last, _ := r.LastName.Get()
		return strings.ToLower(first.String()) + "\x00" + strings.ToLower(last.String()), true, true
	case "phone":
		v, err := r.Phone.Get()
		return str(v.String(), err)
	case "position":
		v, err := r.Position.Get()
		return str(v.String(), err)
	case "department":
		v, err := r.Department.Get()
		return str(v.String(), err)
	case "city":
		v, err := r.City.Get()
		return str(v.String(), err)
	case "country":
		v, err := r.Country.Get()
		return str(v.String(), err)
	case "misc":
		v, err := r.Misc.Get()
		return str(v.String(), err)
	case "language":
		return str(r.Language.Get())
	case "extraID":
		v, err := r.ExtraIdentifier.Get()
		return str(v.String(), err)
	}
	return "", false, false
}

// sortRecipients sorts the recipients by the selected sort field and order.
// A recipient without a value for the field is not moved against others.
// It returns false when the sort field is not known, the recipients are then
// left in their order.
func sortRecipients(recipients []*model.Recipient, sortOrder, sortField string) ([]*model.Recipient, bool) {
	if sortOrder == "random" {
		sort.Slice(recipients, func(i, j int) bool {
			// return a random bool
			// #nosec
			return rand.Float32() < 0.5
		})
		return recipients, true
	}
	if sortOrder != "asc" && sortOrder != "desc" {
		return recipients, true
	}
	if len(recipients) > 0 {
		if _, _, known := recipientSortKey(recipients[0], sortField); !known {
			return recipients, false
		}
	}
	desc := sortOrder == "desc"
	sort.Slice(recipients, func(a, b int) bool {
		v, okA, _ := recipientSortKey(recipients[a], sortField)
		v2, okB, _ := recipientSortKey(recipients[b], sortField)
		if !okA || !okB {
			return false
		}
		if desc {
			return v > v2
		}
		return v < v2
	})
	return recipients, true
}

// GetByID gets a campaign by its id
func (c *Campaign) GetByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	options *repository.CampaignOption,
) (*model.Campaign, error) {
	ae := NewAuditEvent("Campaign.GetById", session)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	campaign, err := c.CampaignRepository.GetByID(ctx, id, options)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return nil, errs.Wrap(err)
	}
	// a program owns its hidden campaigns; a client campaign read never sees one,
	// so knowing its id cannot resurface it
	if !options.IncludeProgramManaged && campaign.IsProgramManaged() {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	// the recipient table is paginated, so this cannot be derived from one page
	hasCustom, err := c.CampaignRecipientRepository.HasCustomLureCodesByCampaignID(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to check for custom lure codes", "error", err)
	} else {
		campaign.HasCustomLureCodes = hasCustom
	}
	if err := c.attachTemplatePools(ctx, campaign); err != nil {
		c.Logger.Errorw("failed to get campaign template pool", "error", err)
		return nil, errs.Wrap(err)
	}
	// no audit on read
	return campaign, nil
}

// GetByName gets a campaign by its name
func (c *Campaign) GetByName(
	ctx context.Context,
	session *model.Session,
	name string,
	companyID *uuid.UUID,
	options *repository.CampaignOption,
) (*model.Campaign, error) {
	ae := NewAuditEvent("Campaign.GetByName", session)
	ae.Details["name"] = name
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	campaign, err := c.CampaignRepository.GetByNameAndCompanyID(ctx, name, companyID, options)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by name", "error", err)
		return nil, errs.Wrap(err)
	}
	// a program owns its hidden campaigns; a client campaign read never sees one
	if !options.IncludeProgramManaged && campaign.IsProgramManaged() {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	// no audit on read
	return campaign, nil
}

// GetByCompanyID gets a campaigns by it company id
func (c *Campaign) GetByCompanyID(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	options *repository.CampaignOption,
) (*model.Result[model.Campaign], error) {
	result := model.NewEmptyResult[model.Campaign]()
	ae := NewAuditEvent("Campaign.GetByCompanyID", session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	result, err = c.CampaignRepository.GetAllByCompanyID(ctx, companyID, options)
	if err != nil {
		c.Logger.Errorw("failed to get campaigns by company id", "error", err)
		return nil, errs.Wrap(err)
	}
	if result != nil {
		if err := c.attachTemplatePools(ctx, result.Rows...); err != nil {
			c.Logger.Errorw("failed to get campaign template pools", "error", err)
			return result, errs.Wrap(err)
		}
	}
	// no audit on read
	return result, nil
}

// GetStats gets stats for a campaign
// if no company id is given it retrieves stats for global including all companies
func (c *Campaign) GetStats(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	includeTestCampaigns bool,
) (*model.CampaignsStatView, error) {
	ae := NewAuditEvent("Campaign.GetStats", session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// get stats
	active, err := c.CampaignRepository.GetActiveCounts(ctx, companyID, includeTestCampaigns)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	upcoming, err := c.CampaignRepository.GetUpcomingCount(ctx, companyID, includeTestCampaigns)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	finished, err := c.CampaignRepository.GetFinishedCount(ctx, companyID, includeTestCampaigns)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	// failed sends in the scope of the dashboard events tab
	failedID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED]
	var failed int64
	if failedID != nil {
		failed, err = c.CampaignRepository.CountDashboardEvents(
			ctx,
			companyID,
			time.Now().AddDate(0, 0, -FailedSendingDays),
			&repository.CampaignEventAllOption{
				IncludeTestCampaigns: includeTestCampaigns,
				ProgramEventTypeIDs:  programRecipientEventIDs(),
				EventTypeIDs:         []string{failedID.String()},
			},
		)
		if err != nil {
			return nil, errs.Wrap(err)
		}
	}
	var inboxErrors int64
	if c.ReportInboxRepository != nil {
		inboxErrors, err = c.ReportInboxRepository.CountWithError(ctx, companyID)
		if err != nil {
			return nil, errs.Wrap(err)
		}
	}
	return &model.CampaignsStatView{
		Active:            active.Active,
		SelfManaged:       active.SelfManaged,
		Upcoming:          upcoming,
		Finished:          finished,
		Paused:            active.Paused,
		FailedSending:     failed,
		FailedSendingDays: FailedSendingDays,
		ReportInboxErrors: inboxErrors,
	}, nil
}

// FailedSendingDays is how far back the dashboard counts failed sends
const FailedSendingDays = 7

// GetResultStats gets results stats for a campaign
func (c *Campaign) GetResultStats(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
) (*model.CampaignResultView, error) {
	ae := NewAuditEvent("Campaign.GetResultStats", session)
	ae.Details["campaignId"] = campaignID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return nil, err
	}
	// get stats
	stats, err := c.CampaignRepository.GetResultStats(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to get campaign results statistics", "error", err)
		return nil, errs.Wrap(err)
	}
	// no audit on read
	return stats, nil
}

// anonymityGroupFloor is the smallest group whose outcome counts are shown; groups
// below it are merged so a lone recipient's outcome cannot be read.
const anonymityGroupFloor = 3

// OTHER_GROUP_LABEL is the bucket name for merged small groups.
const OTHER_GROUP_LABEL = "Other (small)"

// GetGroupedResultStats returns outcome counts grouped by a recipient attribute,
// suppressing any group smaller than the anonymity floor. Only anonymous campaigns
// snapshot the grouping attributes, so a normal campaign returns an empty result.
func (c *Campaign) GetGroupedResultStats(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
	groupColumn string,
) ([]model.CampaignGroupStat, error) {
	ae := NewAuditEvent("Campaign.GetGroupedResultStats", session)
	ae.Details["campaignId"] = campaignID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return nil, err
	}
	return c.groupedResultStats(ctx, campaignID, groupColumn)
}

// groupedResultStats returns the grouped results of a campaign the caller
// may read, with the anonymous rules applied
func (c *Campaign) groupedResultStats(
	ctx context.Context,
	campaignID *uuid.UUID,
	groupColumn string,
) ([]model.CampaignGroupStat, error) {
	// the position/department breakdown is available for every campaign that has
	// the data, matching the report. the grouping value falls back to the
	// recipient's live attribute when there is no snapshot, so a normal campaign
	// groups by the recipient's position/department.
	isAnon, err := c.CampaignRepository.IsAnonymousByID(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to check campaign anonymity for grouped stats", "error", err)
		return nil, errs.Wrap(err)
	}
	// anonymous and anonymized campaigns show group sizes only, with per group
	// outcomes withheld; normal and training campaigns show the outcomes.
	isAnonymized, err := c.CampaignRepository.IsAnonymizedByID(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to check campaign anonymized flag for grouped stats", "error", err)
		return nil, errs.Wrap(err)
	}
	stats, err := c.CampaignRepository.GetGroupedResultStats(ctx, campaignID, groupColumn)
	if err != nil {
		c.Logger.Errorw("failed to get grouped result stats", "error", err)
		return nil, errs.Wrap(err)
	}
	// no audit on read
	if groupColumn == repository.GroupedStatByTemplate {
		return templateGroupStats(stats, isAnon || isAnonymized), nil
	}
	// position, department and language: an anonymous or anonymized campaign
	// merges small groups and shows sizes only
	if groupColumn == repository.GroupedStatByLanguage {
		return sortLanguageGroupStats(groupStats(stats, isAnon || isAnonymized)), nil
	}
	return groupStats(stats, isAnon || isAnonymized), nil
}

// sortLanguageGroupStats orders results by language by the language name,
// then the unspecified group, then the merged small groups, so named,
// anonymous and anonymized campaigns list them the same way
func sortLanguageGroupStats(stats []model.CampaignGroupStat) []model.CampaignGroupStat {
	rank := func(g model.CampaignGroupStat) int {
		switch g.Group {
		case OTHER_GROUP_LABEL:
			return 2
		case repository.UnspecifiedLanguageGroup:
			return 1
		}
		return 0
	}
	sort.SliceStable(stats, func(i, j int) bool {
		if a, b := rank(stats[i]), rank(stats[j]); a != b {
			return a < b
		}
		return stats[i].Group < stats[j].Group
	})
	return stats
}

// groupStats prepares results per position or department. An anonymous or
// anonymized campaign merges small groups and shows sizes only, so no one can be
// singled out. A normal campaign already lists each recipient's result, in the
// app and in the report, so its groups are shown as they are.
func groupStats(stats []model.CampaignGroupStat, anonymous bool) []model.CampaignGroupStat {
	if !anonymous {
		return stats
	}
	return suppressSmallGroups(stats, true)
}

// templateGroupStats returns results per template without merging small groups.
// A template says nothing about the person who got it, and a normal campaign
// already lists each recipient's template, so a small template group singles no
// one out. An anonymous campaign never shows which person got which template, and
// with hideOutcomes set only the group sizes are shown.
func templateGroupStats(stats []model.CampaignGroupStat, hideOutcomes bool) []model.CampaignGroupStat {
	if !hideOutcomes {
		return stats
	}
	for i := range stats {
		stats[i].Clicked = -1
		stats[i].Submitted = -1
		stats[i].Reported = -1
		stats[i].TrainingStarted = -1
		stats[i].TrainingCompleted = -1
	}
	return stats
}

// HasGroupData reports whether the campaign's recipients carry any position or
// department, so the UI can decide whether to offer the grouped breakdown.
func (c *Campaign) HasGroupData(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
) (bool, error) {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return false, errs.Wrap(err)
	}
	if !isAuthorized {
		ae := NewAuditEvent("Campaign.HasGroupData", session)
		ae.Details["campaignId"] = campaignID.String()
		c.AuditLogNotAuthorized(ae)
		return false, errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return false, err
	}
	return c.CampaignRepository.HasGroupDataByCampaignID(ctx, campaignID)
}

// HasTemplateGroupData reports whether results can be grouped by template, which
// is when the campaign uses more than one template
func (c *Campaign) HasTemplateGroupData(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
) (bool, error) {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return false, errs.Wrap(err)
	}
	if !isAuthorized {
		ae := NewAuditEvent("Campaign.HasTemplateGroupData", session)
		ae.Details["campaignId"] = campaignID.String()
		c.AuditLogNotAuthorized(ae)
		return false, errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return false, err
	}
	return c.CampaignRepository.HasTemplateGroupDataByCampaignID(ctx, campaignID)
}

// HasLanguageGroupData reports whether results can be grouped by language,
// which is when the campaign's recipients are in more than one language or
// its routes pick more than one
func (c *Campaign) HasLanguageGroupData(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
) (bool, error) {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return false, errs.Wrap(err)
	}
	if !isAuthorized {
		ae := NewAuditEvent("Campaign.HasLanguageGroupData", session)
		ae.Details["campaignId"] = campaignID.String()
		c.AuditLogNotAuthorized(ae)
		return false, errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return false, err
	}
	return c.CampaignRepository.HasLanguageGroupDataByCampaignID(ctx, campaignID)
}

// hasNamedGroups reports whether any group has a real attribute value rather than
// the "(unspecified)" or Other placeholder.
func hasNamedGroups(stats []model.CampaignGroupStat) bool {
	for _, g := range stats {
		if g.Group != "(unspecified)" && g.Group != OTHER_GROUP_LABEL {
			return true
		}
	}
	return false
}

// suppressSmallGroups merges groups below the floor into an "Other" bucket, then
// absorbs the smallest shown groups until that bucket also reaches the floor, so a
// small group cannot be recovered by subtracting the shown groups from the total.
// When hideOutcomes is set every per group outcome is withheld and only the group
// sizes are shown: publishing per group outcomes alongside the campaign wide totals
// lets a shown or dashed column be back solved to an individual's result.
func suppressSmallGroups(stats []model.CampaignGroupStat, hideOutcomes bool) []model.CampaignGroupStat {
	shown := []model.CampaignGroupStat{}
	var other model.CampaignGroupStat
	other.Group = OTHER_GROUP_LABEL
	addToOther := func(g model.CampaignGroupStat) {
		other.Total += g.Total
		other.Clicked += g.Clicked
		other.Submitted += g.Submitted
		other.Reported += g.Reported
		other.TrainingStarted += g.TrainingStarted
		other.TrainingCompleted += g.TrainingCompleted
	}
	for _, g := range stats {
		if g.Total >= anonymityGroupFloor {
			shown = append(shown, g)
		} else {
			addToOther(g)
		}
	}
	// smallest shown first, so absorbing to reach the floor sacrifices the least detail
	sort.Slice(shown, func(i, j int) bool { return shown[i].Total < shown[j].Total })
	for other.Total > 0 && other.Total < anonymityGroupFloor && len(shown) > 0 {
		addToOther(shown[0])
		shown = shown[1:]
	}
	if other.Total > 0 {
		// only possible when the whole campaign has fewer than `floor` people, where
		// the campaign wide aggregate is unavoidable anyway; withhold the breakdown.
		if other.Total < anonymityGroupFloor {
			other.Clicked = 0
			other.Submitted = 0
			other.Reported = 0
			other.TrainingStarted = 0
			other.TrainingCompleted = 0
			other.Suppressed = true
		}
		shown = append(shown, other)
	}
	if hideOutcomes {
		// anonymized campaigns show group sizes only; -1 renders as a dash
		for i := range shown {
			if !shown[i].Suppressed {
				shown[i].Clicked = -1
				shown[i].Submitted = -1
				shown[i].Reported = -1
				shown[i].TrainingStarted = -1
				shown[i].TrainingCompleted = -1
			}
		}
	}
	return shown
}

// rowHasRecipient reports whether a campaign recipient row is still linked
// to its recipient
func rowHasRecipient(row *model.CampaignRecipient) bool {
	return row.RecipientID.IsSpecified() && !row.RecipientID.IsNull()
}

// templateAndLanguageMix reports whether a campaign uses more than one
// template and whether it uses more than one language
func (c *Campaign) templateAndLanguageMix(
	ctx context.Context,
	campaignID *uuid.UUID,
) (manyTemplates bool, manyLanguages bool, err error) {
	manyTemplates, err = c.CampaignRepository.HasTemplateGroupDataByCampaignID(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to check campaign template use", "error", err)
		return false, false, errs.Wrap(err)
	}
	manyLanguages, err = c.CampaignRepository.HasLanguageGroupDataByCampaignID(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to check campaign language use", "error", err)
		return false, false, errs.Wrap(err)
	}
	return manyTemplates, manyLanguages, nil
}

// GetRecipientsByCampaignID gets all recipients for a campaign
func (c *Campaign) GetRecipientsByCampaignID(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
	options *repository.CampaignRecipientOption,
) (*model.Result[model.CampaignRecipient], error) {
	ae := NewAuditEvent("Campaign.GetRecipientsByCampaignID", session)
	ae.Details["campaignId"] = campaignID.String()
	result := model.NewEmptyResult[model.CampaignRecipient]()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return nil, err
	}
	// an anonymous campaign keeps identity but withholds each outcome and timing
	// (below). force an identity neutral order first so those withheld values cannot
	// be read back from the row order. fail closed: on error, treat as anonymous.
	isAnon, err := c.CampaignRepository.IsAnonymousByID(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to check campaign anonymity before returning recipients", "error", err)
		isAnon = true
	}
	// a campaign anonymized after the fact keeps each row's outcome, so the
	// language and template of a row would tie that outcome to a group of
	// people. fail closed: on error, treat as anonymized.
	isAnonymized := false
	if !isAnon {
		isAnonymized, err = c.CampaignRepository.IsAnonymizedByID(ctx, campaignID)
		if err != nil {
			c.Logger.Errorw("failed to check campaign anonymization before returning recipients", "error", err)
			isAnonymized = true
		}
	}
	manyTemplates, manyLanguages := false, false
	if isAnon || isAnonymized {
		manyTemplates, manyLanguages, err = c.templateAndLanguageMix(ctx, campaignID)
		if err != nil {
			return result, err
		}
	}
	// the send order and send times of a row are the same as before the
	// campaign was anonymized, so they could be matched to the person (and
	// rows of one language go out one after the other). on an anonymized
	// campaign order by the random row id and leave the timing out (below).
	hideSendOrder := isAnonymized
	if hideSendOrder {
		options.OrderByRowID = true
		options.Search = ""
	}
	if isAnon {
		options.OrderBy = "recipients.first_name"
		// rows with the same name are ordered by the random row id, not by
		// the order they were scheduled in
		options.ThenByRowID = true
		// search matches every allowed column, including the outcome and timing
		// columns withheld from the response, so it could filter the named list by
		// who clicked or when. clear it so only the sort is available, on a neutral
		// column.
		options.Search = ""
	} else if options.OrderBy == "" {
		options.OrderBy = "campaign_recipients.sent_at"
	}
	result, err = c.CampaignRecipientRepository.GetByCampaignID(
		ctx,
		campaignID,
		options,
	)
	if err != nil {
		c.Logger.Errorw("failed to get recipients by campaign id", "error", err)
		return result, errs.Wrap(err)
	}
	// rows created before template pools have no template and use the
	// campaign's first template, which the client reads from the campaign
	poolCampaign := &model.Campaign{ID: nullable.NewNullableWithValue(*campaignID)}
	if err := c.attachTemplatePools(ctx, poolCampaign); err != nil {
		c.Logger.Errorw("failed to get campaign template pool", "error", err)
		return result, errs.Wrap(err)
	}
	if isAnon {
		// which person got which template is not shown for an anonymous campaign
		for _, row := range result.Rows {
			row.TemplateID.SetNull()
			row.Template = nil
			// nor which language a person got
			row.Language.SetNull()
		}
	} else if err := c.attachRecipientTemplates(ctx, poolCampaign, result.Rows); err != nil {
		c.Logger.Errorw("failed to get recipient templates", "error", err)
		return result, errs.Wrap(err)
	}
	if isAnonymized {
		// the language of a row is never shown on an anonymized campaign, nor
		// the template when the campaign has several templates or languages
		hideTemplate := manyTemplates || manyLanguages
		for _, row := range result.Rows {
			row.Language.SetNull()
			if hideTemplate {
				row.TemplateID.SetNull()
				row.Template = nil
			}
		}
	} else if !isAnon {
		// a removed recipient's row on a named campaign keeps its template,
		// but not its language
		for _, row := range result.Rows {
			if !rowHasRecipient(row) {
				row.Language.SetNull()
			}
		}
	}
	if isAnon {
		// with several templates or languages, people left unsent together
		// could be people on the same template or language, so the sent
		// indicator is withheld as well
		for _, row := range result.Rows {
			row.NotableEventID.SetNull()
			row.NotableEventName = ""
			// replace exact timing with a coarse sent indicator
			row.Sent = !manyTemplates && !manyLanguages && row.SentAt.IsSpecified() && !row.SentAt.IsNull()
			row.SendAt.SetNull()
			row.SentAt.SetNull()
			row.LastAttemptAt.SetNull()
			row.CancelledAt.SetNull()
		}
	}
	if hideSendOrder {
		for _, row := range result.Rows {
			row.SendAt.SetNull()
			row.SentAt.SetNull()
			row.LastAttemptAt.SetNull()
			row.CancelledAt.SetNull()
		}
	}
	// no audit on read
	return result, nil
}

// GetAllEvents gets one page of the events of the dashboard: the events of
// campaigns and the recipient events of programs that are not anonymous. A
// program event carries the program id and name in place of its hidden
// campaign. eventTypeID, when set, keeps only that event type.
func (c *Campaign) GetAllEvents(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	queryArgs *vo.QueryArgs,
	includeTestCampaigns bool,
	eventTypeID *uuid.UUID,
) (*model.Result[model.CampaignEvent], error) {
	result := model.NewEmptyResult[model.CampaignEvent]()
	ae := NewAuditEvent("Campaign.GetAllEvents", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	options := &repository.CampaignEventAllOption{
		QueryArgs:            queryArgs,
		WithUser:             true,
		WithCampaign:         true,
		IncludeTestCampaigns: includeTestCampaigns,
		ProgramEventTypeIDs:  programRecipientEventIDs(),
	}
	if eventTypeID != nil {
		options.EventTypeIDs = []string{eventTypeID.String()}
	}
	result, err = c.CampaignRepository.GetAllEvents(ctx, companyID, options)
	if err != nil {
		c.Logger.Errorw("failed to get all events", "error", err)
		return result, errs.Wrap(err)
	}
	if err := c.nameProgramEvents(ctx, result.Rows); err != nil {
		c.Logger.Errorw("failed to name program events", "error", err)
		return result, errs.Wrap(err)
	}
	// no audit on read
	return result, nil
}

// nameProgramEvents replaces the hidden campaign of a program event with the
// program id and name. Only the company of the campaign is kept, so nothing of
// the hidden campaign reaches the client.
func (c *Campaign) nameProgramEvents(ctx context.Context, events []*model.CampaignEvent) error {
	ids := []*uuid.UUID{}
	for _, ev := range events {
		if ev.Campaign == nil || !ev.Campaign.IsProgramManaged() {
			continue
		}
		id := ev.Campaign.ProgramID.MustGet()
		ids = append(ids, &id)
	}
	if len(ids) == 0 {
		return nil
	}
	names, err := c.CampaignRepository.GetProgramNamesByIDs(ctx, ids)
	if err != nil {
		return errs.Wrap(err)
	}
	for _, ev := range events {
		if ev.Campaign == nil || !ev.Campaign.IsProgramManaged() {
			continue
		}
		programID := ev.Campaign.ProgramID.MustGet()
		ev.ProgramID = &programID
		ev.ProgramName = names[programID]
		ev.Company = ev.Campaign.Company
		ev.CampaignID = nil
		ev.Campaign = nil
	}
	return nil
}

// GetEventsByCampaignID gets all events for a campaign
func (c *Campaign) GetEventsByCampaignID(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
	queryArgs *vo.QueryArgs,
	since *time.Time,
	eventTypeIDs []string,
) (*model.Result[model.CampaignEvent], error) {
	result := model.NewEmptyResult[model.CampaignEvent]()
	ae := NewAuditEvent("Campaign.GetEventsByCampaignID", session)
	ae.Details["campaignId"] = campaignID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return result, err
	}
	result, err = c.CampaignRepository.GetEventsByCampaignID(
		ctx,
		campaignID,
		&repository.CampaignEventOption{
			QueryArgs:    queryArgs,
			WithUser:     true,
			EventTypeIDs: eventTypeIDs,
		},
		since,
	)
	if err != nil {
		c.Logger.Errorw("failed to get events by campaign id", "error", err)
		return result, errs.Wrap(err)
	}
	// no audit on read
	return result, nil
}

// ExportReportPDF builds the campaign report PDF and its filename for a
// download and audits it. The report lists each recipient with their outcome, so a download is
// recorded like the event exports.
func (c *Campaign) ExportReportPDF(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
) (_ []byte, _ string, err error) {
	ae := NewAuditEvent("Campaign.ExportReport", session)
	defer c.auditDone(ae, &err)
	ae.Details["campaignId"] = campaignID.String()
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, "", errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, "", errs.ErrAuthorizationFailed
	}
	pdf, filename, err := c.BuildReportPDF(ctx, session, campaignID)
	if err != nil {
		return nil, "", err
	}
	c.AuditLogAuthorized(ae)
	return pdf, filename, nil
}

// ExportEventsByCampaignID returns every event of a campaign for a file export
// and audits it. Events hold captured data, so unlike viewing them in the
// page an export is always written to the audit log. kind is events or
// submissions.
func (c *Campaign) ExportEventsByCampaignID(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
	queryArgs *vo.QueryArgs,
	eventTypeIDs []string,
	kind string,
) (_ *model.Result[model.CampaignEvent], err error) {
	ae := NewAuditEvent("Campaign.ExportEvents", session)
	defer c.auditDone(ae, &err)
	ae.Details["campaignId"] = campaignID.String()
	ae.Details["kind"] = kind
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	result, err := c.GetEventsByCampaignID(ctx, session, campaignID, queryArgs, nil, eventTypeIDs)
	if err != nil {
		return nil, err
	}
	ae.Details["rows"] = len(result.Rows)
	c.AuditLogAuthorized(ae)
	return result, nil
}

// GetAll gets all campaigns using pagination
func (c *Campaign) GetAll(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	options *repository.CampaignOption,
) (*model.Result[model.Campaign], error) {
	result := model.NewEmptyResult[model.Campaign]()
	ae := NewAuditEvent("Campaign.GetAll", session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	result, err = c.CampaignRepository.GetAll(
		ctx,
		companyID,
		options,
	)
	if err != nil {
		c.Logger.Errorw("failed to get all campaigns", "error", err)
		return result, errs.Wrap(err)
	}
	if result != nil {
		if err := c.attachTemplatePools(ctx, result.Rows...); err != nil {
			c.Logger.Errorw("failed to get campaign template pools", "error", err)
			return result, errs.Wrap(err)
		}
	}
	// no audit on read
	return result, nil
}

// GetAllWithinDates gets all campaigns active, scheduled or self managed within dates
func (c *Campaign) GetAllWithinDates(
	ctx context.Context,
	session *model.Session,
	startDate time.Time,
	endDate time.Time,
	companyID *uuid.UUID,
	options *repository.CampaignOption,
) (*model.Result[model.Campaign], error) {
	result := model.NewEmptyResult[model.Campaign]()
	ae := NewAuditEvent("Campaign.GetAllWithinDates", session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	result, err = c.CampaignRepository.GetAllCampaignWithinDates(
		ctx,
		companyID,
		startDate,
		endDate,
		options,
	)
	if err != nil {
		c.Logger.Errorw("failed to get all campaigns between dates", "error", err)
		return result, errs.Wrap(err)
	}
	// the template pools are read only for a caller that reads the templates
	if result != nil && options.WithCampaignTemplate {
		if err := c.attachTemplatePools(ctx, result.Rows...); err != nil {
			c.Logger.Errorw("failed to get campaign template pools", "error", err)
			return result, errs.Wrap(err)
		}
	}
	// no audit on read
	return result, nil
}

// GetAllActive gets all active campaigns using pagination
func (c *Campaign) GetAllActive(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	options *repository.CampaignOption,
) (*model.Result[model.Campaign], error) {
	result := model.NewEmptyResult[model.Campaign]()
	ae := NewAuditEvent("Campaign.GetAllActive", session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	result, err = c.CampaignRepository.GetAllActive(
		ctx,
		companyID,
		options,
	)
	if err != nil {
		c.Logger.Errorw("failed to get all active campaigns", "error", err)
		return result, errs.Wrap(err)
	}
	if result != nil {
		if err := c.attachTemplatePools(ctx, result.Rows...); err != nil {
			c.Logger.Errorw("failed to get campaign template pools", "error", err)
			return result, errs.Wrap(err)
		}
	}
	// no audit on read
	return result, nil
}

// GetAllUpcoming gets all upcoming campaigns using pagination
func (c *Campaign) GetAllUpcoming(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	options *repository.CampaignOption,
) (*model.Result[model.Campaign], error) {
	result := model.NewEmptyResult[model.Campaign]()
	ae := NewAuditEvent("Campaign.GetAllUpcoming", session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	result, err = c.CampaignRepository.GetAllUpcoming(
		ctx,
		companyID,
		options,
	)
	if err != nil {
		c.Logger.Errorw("failed to get all upcoming campaigns", "error", err)
		return result, errs.Wrap(err)
	}
	if result != nil {
		if err := c.attachTemplatePools(ctx, result.Rows...); err != nil {
			c.Logger.Errorw("failed to get campaign template pools", "error", err)
			return result, errs.Wrap(err)
		}
	}
	// no audit on read
	return result, nil
}

// GetAllFinished gets all finished campaigns using pagination
func (c *Campaign) GetAllFinished(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	options *repository.CampaignOption,
) (*model.Result[model.Campaign], error) {
	result := model.NewEmptyResult[model.Campaign]()
	ae := NewAuditEvent("Campaign.GetAllFinished", session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	result, err = c.CampaignRepository.GetAllFinished(
		ctx,
		companyID,
		options,
	)
	if err != nil {
		c.Logger.Errorw("failed to get all finished campaigns", "error", err)
		return result, errs.Wrap(err)
	}
	if result != nil {
		if err := c.attachTemplatePools(ctx, result.Rows...); err != nil {
			c.Logger.Errorw("failed to get campaign template pools", "error", err)
			return result, errs.Wrap(err)
		}
	}
	// no audit on read
	return result, nil
}

// SaveTrackingPixelLoaded saves the tracking pixel event for a campaign recipient
// no permissions to check - this endpoint is public
// only a campaign recipient id is required
func (c *Campaign) SaveTrackingPixelLoaded(
	ctx *gin.Context,
	campaignRecipientID *uuid.UUID,
) error {
	// get the campaign campaignRecipient
	campaignRecipient, err := c.CampaignRecipientRepository.GetByCampaignRecipientID(
		ctx.Request.Context(),
		campaignRecipientID,
	)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.Logger.Debugw("campaign recipient not found for tracking pixel", "campaign_recipient_id", campaignRecipientID.String())
			return err
		}
		c.Logger.Errorw("failed to get campaign recipient by id", "error", err)
		return errs.Wrap(err)
	}
	// an anonymized campaign recipient has no recipient id, which happens for a
	// closed anonymous campaign whose link was severed. these public endpoints can
	// be hit long after close from a token in a delivered email, so return quietly
	// rather than dereferencing a null id.
	if campaignRecipient.RecipientID.IsNull() {
		return c.saveUnlinkedTrackingPixelLoaded(ctx, campaignRecipient)
	}
	recipientID := campaignRecipient.RecipientID.MustGet()
	campaignID := campaignRecipient.CampaignID.MustGet()

	// do not record events for SCIM-disabled (deprovisioned) recipients
	if recipient, rErr := c.RecipientRepository.GetByID(ctx.Request.Context(), &recipientID, &repository.RecipientOption{}); rErr == nil && recipient.ScimSoftDeletedAt != nil {
		c.Logger.Debugw("skipping tracking pixel event: recipient is scim-disabled", "campaignRecipientID", campaignRecipientID.String())
		return nil
	}

	campaign, err := c.CampaignRepository.GetByID(
		ctx,
		&campaignID,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// do not record events for closed campaigns
	if !campaign.IsActive() {
		c.Logger.Debugw("skipping tracking pixel event: campaign is closed", "campaignID", campaignID.String())
		return nil
	}
	trackingPixelLoadedEventID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ]
	newEventID := uuid.New()
	ip := vo.NewOptionalString64Must(utils.ExtractClientIP(ctx.Request, c.IPTrust))
	ua := ctx.Request.UserAgent()
	if len(ua) > 255 {
		ua = strings.TrimSpace(ua[:255])
	}
	userAgent := vo.NewOptionalString255Must(ua)
	// extract metadata (ja4, platform, accept-language)
	metadata := model.ExtractCampaignEventMetadata(ctx, campaign)
	campaignEvent := &model.CampaignEvent{
		ID:          &newEventID,
		CampaignID:  &campaignID,
		RecipientID: &recipientID,
		IP:          ip,
		UserAgent:   userAgent,
		EventID:     trackingPixelLoadedEventID,
		Data:        vo.NewEmptyOptionalString1MB(),
		Metadata:    metadata,
	}
	anonymizeEventForRecipient(campaignAnonymous(campaign), campaignRecipient, campaignEvent)
	err = c.CampaignRepository.SaveEventIfOpen(ctx, campaignEvent)
	if errors.Is(err, repository.ErrEventCampaignClosed) {
		c.Logger.Debugw("skipping tracking pixel event: campaign closed")
		return nil
	}
	if err != nil {
		c.Logger.Errorw("failed to save tracking pixel loaded event", "error", err)
		return errs.Wrap(err)
	}
	// handle most notable event
	err = c.SetNotableCampaignRecipientEvent(
		ctx,
		campaignRecipient,
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ,
	)
	if err != nil {
		// logging was done in the previous call
		return errs.Wrap(err)
	}
	// handle webhooks
	err = c.HandleWebhooks(
		ctx,
		&campaignID,
		&recipientID,
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ,
		nil,
	)
	if err != nil {
		return errs.Wrap(err)
	}
	return nil
}

// saveUnlinkedTrackingPixelLoaded records the opened event of a send without a
// person link. Only an unlinked send of an anonymous program in an open
// campaign is recorded, on its pseudonym with no identity, and no webhook or
// script runs, as for every event of a single recipient on an anonymous
// campaign. Any other send, such as one of a closed anonymous campaign, is
// skipped quietly.
func (c *Campaign) saveUnlinkedTrackingPixelLoaded(
	ctx *gin.Context,
	campaignRecipient *model.CampaignRecipient,
) error {
	campaignID, err := campaignRecipient.CampaignID.Get()
	if err != nil || c.ProgramService == nil {
		c.Logger.Debugw("skipping tracking pixel event: recipient is anonymized")
		return nil
	}
	campaign, err := c.CampaignRepository.GetByID(ctx, &campaignID, &repository.CampaignOption{})
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	pseudonym, ok := UnlinkedAnonymousProgramSend(ctx, c.ProgramService.ProgramRepository, campaign, campaignRecipient)
	if !ok || !campaign.IsActive() {
		c.Logger.Debugw("skipping tracking pixel event: recipient is anonymized")
		return nil
	}
	eventID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ]
	newEventID := uuid.New()
	campaignEvent := &model.CampaignEvent{
		ID:         &newEventID,
		CampaignID: &campaignID,
		EventID:    eventID,
	}
	campaignEvent.Anonymize(&pseudonym)
	err = c.CampaignRepository.SaveEventIfOpen(ctx, campaignEvent)
	if errors.Is(err, repository.ErrEventCampaignClosed) {
		c.Logger.Debugw("skipping tracking pixel event: campaign closed")
		return nil
	}
	if err != nil {
		c.Logger.Errorw("failed to save tracking pixel loaded event", "error", err)
		return errs.Wrap(err)
	}
	return c.SetNotableCampaignRecipientEvent(ctx, campaignRecipient, data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ)
}

// SaveRecipientReported records that a recipient reported the phishing message for
// their campaign. It resolves the campaign recipient from the same token used by the
// tracking pixel, ignores closed campaigns and SCIM-disabled recipients, and
// de-duplicates so repeated reports do not create multiple events. The reported
// count is unauthenticated on purpose: it is served on an unguessable path and only
// ever marks a positive outcome for a recipient that is already part of the campaign.
func (c *Campaign) SaveRecipientReported(
	ctx *gin.Context,
	campaignRecipientID *uuid.UUID,
) error {
	campaignRecipient, err := c.CampaignRecipientRepository.GetByCampaignRecipientID(
		ctx.Request.Context(),
		campaignRecipientID,
	)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.Logger.Debugw("campaign recipient not found for report", "campaign_recipient_id", campaignRecipientID.String())
			return err
		}
		c.Logger.Errorw("failed to get campaign recipient by id", "error", err)
		return errs.Wrap(err)
	}
	campaign, ok, err := c.reportableCampaign(ctx.Request.Context(), campaignRecipient, time.Now())
	if err != nil || !ok {
		return err
	}

	ip := vo.NewOptionalString64Must(utils.ExtractClientIP(ctx.Request, c.IPTrust))
	ua := ctx.Request.UserAgent()
	if len(ua) > 255 {
		ua = strings.TrimSpace(ua[:255])
	}
	_, err = c.recordReported(
		ctx,
		campaignRecipient,
		campaign,
		reportedEventFields{
			IP:        ip,
			UserAgent: vo.NewOptionalString255Must(ua),
			Data:      vo.NewEmptyOptionalString1MB(),
			Metadata:  model.ExtractCampaignEventMetadata(ctx, campaign),
		},
	)
	return err
}

// UpdateByID updates a campaign by id
func (c *Campaign) UpdateByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	incoming *model.Campaign,
) (err error) {
	// program_id is owned by the program feature; a client campaign request can
	// never set or change it
	incoming.ProgramID = nullable.Nullable[uuid.UUID]{}
	ae := NewAuditEvent("Campaign.UpdateById", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	if len(incoming.RecipientGroupIDs) == 0 {
		return validate.WrapErrorWithField(errors.New("no groups provided"), "Recipient Groups")
	}
	// a request with only templateID gets a pool of that one template, unless
	// it names the stored first template, see below
	onlyTemplateID := incoming.TemplateID.IsSpecified() && !incoming.TemplateIDs.IsSpecified()
	if incoming.TemplateID.IsSpecified() || incoming.TemplateIDs.IsSpecified() {
		incoming.NormalizeTemplatePool()
	}
	// the pool size and duplicates are checked before any query uses the ids
	if incoming.TemplateIDs.IsSpecified() {
		if err := incoming.ValidateTemplatePool(); err != nil {
			return err
		}
	}
	// if the schedule type is scheduled, set the start time to start of day and end to the end of the last day
	if incoming.ConstraintWeekDays.IsSpecified() && !incoming.ConstraintWeekDays.IsNull() {
		if err := incoming.ValidateScheduledTimes(); err != nil {
			return errs.Wrap(err)
		}
		if err := c.updateSchedulesCampaignStartAndEndDates(incoming); err != nil {
			return errs.Wrap(err)
		}
	}
	// validate allow deny list selections
	if err := c.validateAllowDenyIsSameTypeByIDs(ctx, incoming); err != nil {
		return errs.Wrap(err)
	}
	// get campaign and change the values
	current, err := c.CampaignRepository.GetByID(
		ctx,
		id,
		&repository.CampaignOption{
			WithRecipientGroups: true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns; they cannot be edited through the
	// campaign endpoints and answer as not found, so their existence is not told
	if current.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	// a closed campaign is not edited. A self managed campaign has no start
	// time, so the start check below does not stop it.
	if current.ClosedAt.IsSpecified() && !current.ClosedAt.IsNull() {
		return validate.WrapErrorWithField(
			errors.New("a closed campaign can not be edited"),
			"Not allowed",
		)
	}
	// a campaign of a company that is being deleted is not changed, before
	// anything is written. The read lock is held to the end of the save
	unlockCompany, err := refuseDeletingCompany(ctx, c.CompanyRepository, companyIDPtr(current.CompanyID))
	if err != nil {
		return err
	}
	defer unlockCompany()
	// check if the campaign is within the allowed time frame for editing
	// we allow editing up until 5 minutes before the campaigns start time
	if sendStartAt, err := current.SendStartAt.Get(); err == nil {
		nowPlus5 := time.Now().Add(5 * time.Minute)
		// c.Logger.Debugw("now (+5min): %s campaign: %s", nowPlus5.String(), sendStartAt.String())
		if nowPlus5.After(sendStartAt) {
			c.Logger.Debugw(
				"campaign too close to start to edit",
				"campaignID", current.ID.MustGet().String(),
				"nowPlus5", nowPlus5,
				"sendStartAt", sendStartAt,
			)
			return validate.WrapErrorWithField(
				errors.New("Campaign already started or too close to start time"),
				"Not allowed",
			)
		}
	}
	// a scheduled campaign can not be turned into a self managed one by an update:
	// the merge keeps the stored send times and the scheduled recipients, so it
	// would fail half way. Reject it before anything is written.
	if incoming.IsSelfManaged() && !current.IsSelfManaged() {
		return validate.WrapErrorWithField(
			errors.New("a scheduled campaign can not be changed to self managed, create a new campaign instead"),
			"sendStartAt",
		)
	}

	// the company is never changed by an update, so the stored company decides
	// which records the request may reference
	companyID := companyIDPtr(current.CompanyID)
	stored, err := c.CampaignRepository.GetByID(
		ctx,
		id,
		&repository.CampaignOption{
			WithRecipientGroups: true,
			WithAllowDeny:       true,
			WithWebhooks:        true,
			WithScripts:         true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign references", "error", err)
		return errs.Wrap(err)
	}
	storedPool, err := c.CampaignRepository.GetTemplatePoolIDs(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to get campaign template pool", "error", err)
		return errs.Wrap(err)
	}
	if len(storedPool) == 0 {
		if v, err := stored.TemplateID.Get(); err == nil {
			storedPool = []uuid.UUID{v}
		}
	}
	storedPoolRefs := make([]*uuid.UUID, len(storedPool))
	for i := range storedPool {
		storedPoolRefs[i] = &storedPool[i]
	}
	stored.TemplateIDs = nullable.NewNullableWithValue(storedPoolRefs)
	// a client that only knows templateID and sends the stored first template
	// keeps the whole pool
	if onlyTemplateID && len(storedPool) > 0 {
		if v, err := incoming.TemplateID.Get(); err == nil && v == storedPool[0] {
			incoming.TemplateIDs = nullable.NewNullableWithValue(storedPoolRefs)
		}
	}
	if err := ValidateCompanyRefs(
		ctx,
		c.CampaignRepository.DB,
		companyID,
		newCompanyRefs(campaignCompanyRefs(incoming), campaignCompanyRefs(stored)),
	); err != nil {
		return err
	}
	storedDates := current.AnonymizeDates()
	// update the values
	if v, err := incoming.Name.Get(); err == nil {
		// check uniqueness
		name := incoming.Name.MustGet()
		isOK, err := repository.CheckNameIsUnique(
			ctx,
			c.CampaignRepository.DB,
			"campaigns",
			name.String(),
			companyID,
			id,
		)
		if err != nil {
			c.Logger.Errorw("failed to check campaign uniqueness", "error", err)
			return errs.Wrap(err)
		}
		if !isOK {
			c.Logger.Debugw("campaign name not unique", "name", name.String())
			return validate.WrapErrorWithField(errors.New("is not unique"), "name")
		}

		current.Name.Set(v)
	}
	// update values
	if v, err := incoming.SaveSubmittedData.Get(); err == nil {
		current.SaveSubmittedData.Set(v)
	}
	if v, err := incoming.SaveBrowserMetadata.Get(); err == nil {
		current.SaveBrowserMetadata.Set(v)
	}
	if v, err := incoming.IsAnonymous.Get(); err == nil {
		// anonymity cannot change once recipients are materialized: pseudonyms are
		// assigned at materialization, and a self managed campaign is not otherwise
		// edit locked, so a late flip to anonymous would leave already recorded events
		// carrying identity. block the change once any recipient exists.
		currentAnon := campaignAnonymous(current)
		if v != currentAnon {
			hasRecipients, hErr := c.CampaignRecipientRepository.HasRecipientsByCampaignID(ctx, id)
			if hErr != nil {
				c.Logger.Errorw("failed to check recipients before changing anonymity", "error", hErr)
				return errs.Wrap(hErr)
			}
			if hasRecipients {
				return validate.WrapErrorWithField(
					errors.New("anonymous mode cannot be changed after recipients are added"),
					"isAnonymous",
				)
			}
		}
		current.IsAnonymous.Set(v)
	}
	if v, err := incoming.IsTest.Get(); err == nil {
		current.IsTest.Set(v)
	}
	if v, err := incoming.Obfuscate.Get(); err == nil {
		current.Obfuscate.Set(v)
	}
	if v, err := incoming.TemplateMixBy.Get(); err == nil {
		if !model.IsValidTemplateMixBy(v) {
			return validate.WrapErrorWithField(errors.New("unknown field to mix templates by"), "templateMixBy")
		}
		if previous := current.TemplateMixField(); previous != v && !(previous == model.TemplateMixDepartment && v == "") {
			ae.Details["previousTemplateMixBy"] = previous
			ae.Details["templateMixBy"] = v
		}
		current.TemplateMixBy.Set(v)
	}
	routingChanged, err := mergeLanguageRouting(ctx, c.CampaignRepository, id, current, incoming, ae)
	if err != nil {
		return err
	}
	if routingChanged {
		if err := c.refuseAnonymousRoutingChange(ctx, id, current); err != nil {
			return err
		}
	}
	// deprecated: webhookIncludeData and webhookEvents on the campaign root are not
	// written back - they are only read for backward-compat in HandleWebhooks.
	// per-webhook settings are managed via the webhooks array and campaign_webhooks table.
	var previousTemplateID *uuid.UUID
	if v, err := current.TemplateID.Get(); err == nil {
		previousTemplateID = &v
	}
	poolChanged := false
	newPool := incoming.TemplatePool()
	if incoming.TemplateIDs.IsSpecified() && len(newPool) > 0 {
		poolChanged = !slices.Equal(newPool, storedPool)
		// an unchanged pool was checked when it was set
		if poolChanged {
			templates, err := c.validateTemplatePool(ctx, incoming)
			if err != nil {
				return err
			}
			// a scheduled campaign drops its recipients and copies the settings
			// again below, so only a self managed one keeps them
			if incoming.IsSelfManaged() {
				if err := c.checkPoolKeepsTraining(ctx, id, current, templates[0]); err != nil {
					return err
				}
			}
			ae.Details["previousTemplateIds"] = uuidStrings(storedPool)
			ae.Details["templateIds"] = uuidStrings(newPool)
		}
		current.TemplateID.Set(newPool[0])
		current.TemplateIDs = incoming.TemplateIDs
	}
	if v, err := incoming.SortField.Get(); err == nil {
		current.SortField.Set(v)
	}
	if v, err := incoming.SortOrder.Get(); err == nil {
		current.SortOrder.Set(v)
	}
	if v, err := incoming.SendStartAt.Get(); err == nil {
		current.SendStartAt.Set(v.Truncate(time.Minute))
	}
	if v, err := incoming.SendEndAt.Get(); err == nil {
		current.SendEndAt.Set(v.Truncate(time.Minute))
	}
	if v, err := incoming.ConstraintWeekDays.Get(); err == nil {
		current.ConstraintWeekDays.Set(v)
	}
	if v, err := incoming.ConstraintStartTime.Get(); err == nil {
		current.ConstraintStartTime.Set(v)
	}
	if v, err := incoming.ConstraintEndTime.Get(); err == nil {
		current.ConstraintEndTime.Set(v)
	}
	// the zone belongs to the week days and hours it came with; new week days
	// sent without a zone are UTC
	if incoming.ConstraintWeekDays.IsSpecified() && !incoming.ConstraintWeekDays.IsNull() {
		if v, err := incoming.ConstraintTimeZone.Get(); err == nil {
			current.ConstraintTimeZone.Set(v)
		} else {
			current.ConstraintTimeZone.SetNull()
		}
	}
	// week days sent as null switch the campaign away from Daily Slots (to Time
	// Box or Self Managed), so the daily hours and zone go with them. Leaving the
	// field out keeps the stored schedule as it is.
	if incoming.ConstraintWeekDays.IsSpecified() && incoming.ConstraintWeekDays.IsNull() {
		current.ConstraintWeekDays.SetNull()
		current.ConstraintStartTime.SetNull()
		current.ConstraintEndTime.SetNull()
		current.ConstraintTimeZone.SetNull()
	}
	// new send times for a stored Daily Slots schedule are held to the same range
	// limit as on create, so building the windows stays cheap
	if v, err := current.ConstraintWeekDays.Get(); err == nil && v.Count() > 0 && !incoming.ConstraintWeekDays.IsSpecified() {
		if start, err := current.SendStartAt.Get(); err == nil {
			if end, err := current.SendEndAt.Get(); err == nil {
				if err := model.ValidateDailySlotRange(start, end); err != nil {
					return errs.Wrap(err)
				}
			}
		}
	}
	if v, err := incoming.CloseAt.Get(); err == nil {
		current.CloseAt.Set(v.Truncate(time.Minute))
	}
	if v, err := incoming.AnonymizeAt.Get(); err == nil {
		current.AnonymizeAt.Set(v.Truncate(time.Minute))
	}
	if v, err := incoming.DataAnonymizeAt.Get(); err == nil {
		current.DataAnonymizeAt.Set(v.Truncate(time.Minute))
	}
	// closed at, anonymized at and data anonymized at are written only by the
	// close and anonymize actions, never taken from an update
	if v, err := incoming.ScheduleAt.Get(); err == nil {
		current.ScheduleAt.Set(v)
	} else if incoming.ScheduleAt.IsSpecified() {
		// incoming was explicitly null, clear the scheduled time, reverting to immediate scheduling
		current.ScheduleAt.SetNull()
		// also clear any persisted jitter, it was stored for late-scheduling and is no longer needed
		current.JitterMin.SetNull()
		current.JitterMax.SetNull()
	}
	if v, err := incoming.RecipientGroupIDs.Get(); err == nil {
		current.RecipientGroupIDs.Set(v)
	}
	// handle backward compatibility: convert old single webhook to new array format
	if incoming.WebhookID.IsSpecified() && !incoming.WebhookID.IsNull() {
		webhookID := incoming.WebhookID.MustGet()
		// set default values for old fields if not specified
		webhookIncludeData := model.WebhookDataLevelFull
		if incoming.WebhookIncludeData.IsSpecified() && !incoming.WebhookIncludeData.IsNull() {
			webhookIncludeData = incoming.WebhookIncludeData.MustGet()
		}
		webhookEvents := 0
		if incoming.WebhookEvents.IsSpecified() && !incoming.WebhookEvents.IsNull() {
			webhookEvents = incoming.WebhookEvents.MustGet()
		}
		// convert to new array format
		webhookConfig := &model.CampaignWebhook{
			WebhookID:          nullable.NewNullableWithValue(webhookID),
			WebhookIncludeData: nullable.NewNullableWithValue(webhookIncludeData),
			WebhookEvents:      nullable.NewNullableWithValue(webhookEvents),
		}
		incoming.Webhooks.Set([]*model.CampaignWebhook{webhookConfig})
		// clear old fields
		incoming.WebhookID.SetNull()
	}

	// handle new webhooks array
	if incoming.Webhooks.IsSpecified() {
		// always clear the deprecated webhook_id column when the new format is used
		// so the legacy fallback in HandleWebhooks never reads a stale value
		current.WebhookID.SetNull()
		if incoming.Webhooks.IsNull() || len(incoming.Webhooks.MustGet()) == 0 {
			current.Webhooks.SetNull()
		} else {
			webhooks := incoming.Webhooks.MustGet()
			// validate each webhook
			for _, wh := range webhooks {
				if err := wh.Validate(); err != nil {
					return errs.Wrap(err)
				}
			}
			current.Webhooks.Set(webhooks)
		}
	}

	// handle scripts array, mirroring webhooks
	if incoming.Scripts.IsSpecified() {
		if incoming.Scripts.IsNull() || len(incoming.Scripts.MustGet()) == 0 {
			current.Scripts.SetNull()
		} else {
			scripts := incoming.Scripts.MustGet()
			for _, ca := range scripts {
				if ca == nil {
					return errs.Wrap(errors.New("script entry cannot be null"))
				}
				if err := ca.Validate(); err != nil {
					return errs.Wrap(err)
				}
			}
			current.Scripts.Set(scripts)
		}
	}

	// a group that is being deleted can not be used. The read locks of the
	// groups are held to the end of the save, see deleteMarkLock
	defer groupDeleteLock.read(current.RecipientGroupIDs.MustGet()...)()
	if deleting, err := c.RecipientGroupRepository.AnyBeingDeleted(ctx, current.RecipientGroupIDs.MustGet()); err != nil {
		return errs.Wrap(err)
	} else if deleting {
		return validate.WrapErrorWithField(errGroupDeleting, "Recipient Groups")
	}
	// check there is atleast one valid group
	// and remove any empty groups
	validGroups := []*uuid.UUID{}
	for _, groupID := range current.RecipientGroupIDs.MustGet() {
		count, err := c.RecipientGroupRepository.GetRecipientCount(ctx, groupID)
		if err != nil {
			return errs.Wrap(err)
		}
		if count > 0 {
			validGroups = append(validGroups, groupID)
		}
	}
	if len(validGroups) == 0 {
		return errs.NewValidationError(
			errors.New("Selected groups have no recipients"),
		)
	}
	// overwrite the allow / deny
	current.AllowDenyIDs = incoming.AllowDenyIDs
	if _, err := current.AllowDenyIDs.Get(); err == nil {
		if incoming.DenyPageID.IsSpecified() {
			if incoming.DenyPageID.IsNull() {
				current.DenyPageID.SetNull()
			} else {
				current.DenyPageID.Set(incoming.DenyPageID.MustGet())
			}
		}

	}

	// handle evasion page ID
	if incoming.EvasionPageID.IsSpecified() {
		if incoming.EvasionPageID.IsNull() {
			current.EvasionPageID.SetNull()
		} else {
			current.EvasionPageID.Set(incoming.EvasionPageID.MustGet())
		}
	}
	// late-schedule (indicated by a non-null schedule_at) is not compatible with self-managed campaigns
	if current.ScheduleAt.IsSpecified() && !current.ScheduleAt.IsNull() {
		if current.IsSelfManaged() {
			return validate.WrapErrorWithField(
				errors.New("late scheduling is not available for self-managed campaigns"),
				"scheduleAt",
			)
		}
		// reject scheduleAt if the campaign has already moved past pending_schedule,
		// at that point recipients have been resolved and scheduling is done; there is
		// nothing meaningful for a new scheduleAt to do and it would revert the campaign
		// back to pending_schedule state unexpectedly.
		if currentNotableEventID, err := current.NotableEventID.Get(); err == nil {
			if currentEventName, ok := cache.EventNameByID[currentNotableEventID.String()]; ok {
				if cache.IsMoreNotableCampaignRecipientEvent(currentEventName, data.EVENT_CAMPAIGN_PENDING_SCHEDULE) {
					return validate.WrapErrorWithField(
						errors.New("scheduleAt cannot be set on a campaign that has already been scheduled"),
						"scheduleAt",
					)
				}
			}
		}
		// scheduleAt must be in the future
		scheduleAt := current.ScheduleAt.MustGet()
		if !scheduleAt.After(time.Now().UTC()) {
			return validate.WrapErrorWithField(
				errors.New("schedule time must be in the future"),
				"scheduleAt",
			)
		}
		// send_start_at must be more than 24h after schedule_at
		if current.SendStartAt.IsSpecified() && !current.SendStartAt.IsNull() {
			sendStartAt := current.SendStartAt.MustGet()
			if sendStartAt.Sub(scheduleAt) < 24*time.Hour {
				return validate.WrapErrorWithField(
					errors.New("send start must be at least 24 hours after the schedule-at time"),
					"scheduleAt",
				)
			}
		}
	}
	// an anonymous self managed campaign uses one template, see
	// model.Campaign.ValidateAnonymousSelfManagedPool
	finalPool := storedPool
	if incoming.TemplateIDs.IsSpecified() && len(newPool) > 0 {
		finalPool = newPool
	}
	if campaignAnonymous(current) && current.IsSelfManaged() && len(finalPool) > 1 {
		return validate.WrapErrorWithField(
			errors.New("an anonymous self managed campaign can use only one template"),
			"templateIDs",
		)
	}
	// every language the routing can pick must be sendable by every template
	// of the pool the campaign has after this update. With the Language field
	// the languages the group members have count.
	if routeBy, fallback, routes, err := c.languageRoutingOf(ctx, current); err != nil {
		return errs.Wrap(err)
	} else if reachable, err := c.reachableLanguages(ctx, routeBy, current); err != nil {
		return errs.Wrap(err)
	} else if _, err := c.checkPoolLanguages(ctx, companyID, routeBy, fallback, routes, finalPool, reachable); err != nil {
		return err
	} else if campaignAnonymous(current) && current.IsSelfManaged() {
		// see model.Campaign.ValidateAnonymousSelfManagedLanguages
		if err := model.AnonymousSelfManagedLanguagesError(routeBy, fallback, routes); err != nil {
			return err
		}
	}
	// validate and update
	if err := current.ValidateUpdate(storedDates); err != nil {
		return errs.Wrap(err)
	}
	// closed at is written only by close. The campaign was read open, and
	// writing that back would open it again if it closed during the update.
	current.ClosedAt = nullable.Nullable[time.Time]{}
	// a self managed campaign keeps its recipients. the moves are worked out
	// before the campaign row points at the new pool, so a recipient without a
	// template is judged by the template it was given until now. The rows not
	// sent yet of a self managed campaign get the language the new routing
	// picks. The campaign row, the pool, the moves and the new stamps are
	// written in one transaction under one template lock. A scheduled
	// campaign is rebuilt and stamped below.
	var plan func() (*poolChange, error)
	if poolChanged {
		plan = func() (*poolChange, error) {
			return c.planPoolChange(ctx, id, current, incoming, previousTemplateID, newPool, routingChanged)
		}
	}
	restampRouting := routingChanged && current.IsSelfManaged()
	pool, restamped, err := c.updateWithPoolAndRestamp(ctx, id, current, finalPool, plan, restampRouting)
	if err != nil {
		c.Logger.Errorw("failed to update campaign", "error", err)
		return errs.Wrap(err)
	}
	if restampRouting {
		ae.Details["languageRestamped"] = restamped
	}
	if pool != nil {
		poolAE := NewAuditEvent("Campaign.UpdateTemplatePool", session)
		poolAE.Details["id"] = id.String()
		poolAE.Details["previousTemplateIds"] = uuidStrings(storedPool)
		poolAE.Details["templateIds"] = uuidStrings(newPool)
		// planned moves; a move skipped because of a send in between is counted
		poolAE.Details["plannedMoves"] = pool.moved
		c.AuditLogAuthorized(poolAE)
	}

	// update webhook configurations
	if current.Webhooks.IsSpecified() {
		// remove all existing webhooks
		err = c.CampaignRepository.RemoveWebhooksByCampaignID(ctx, id)
		if err != nil {
			c.Logger.Errorw("failed to remove webhooks from campaign", "error", err)
			return errs.Wrap(err)
		}
		// add new webhooks if present
		if !current.Webhooks.IsNull() {
			webhooks := current.Webhooks.MustGet()
			if len(webhooks) > 0 {
				err = c.CampaignRepository.AddWebhooks(ctx, id, webhooks)
				if err != nil {
					c.Logger.Errorw("failed to add webhooks to campaign", "error", err)
					return errs.Wrap(err)
				}
			}
		}
	}

	// update script configurations
	if current.Scripts.IsSpecified() {
		// remove all existing scripts
		err = c.CampaignRepository.RemoveScriptsByCampaignID(ctx, id)
		if err != nil {
			c.Logger.Errorw("failed to remove scripts from campaign", "error", err)
			return errs.Wrap(err)
		}
		// add new scripts if present
		if !current.Scripts.IsNull() {
			scripts := current.Scripts.MustGet()
			if len(scripts) > 0 {
				err = c.CampaignRepository.AddScripts(ctx, id, scripts)
				if err != nil {
					c.Logger.Errorw("failed to add scripts to campaign", "error", err)
					return errs.Wrap(err)
				}
			}
		}
	}
	// re-schedule the campaign
	// TODO should this all be in the schedule method
	// remove all existing schedules if the campaign is not self-managed
	if !incoming.IsSelfManaged() {
		err = c.CampaignRecipientRepository.DeleteByCampaigID(
			ctx,
			id,
		)
		if err != nil {
			c.Logger.Errorw("failed to remove recipient groups", "error", err)
			return errs.Wrap(err)
		}
		err = c.CampaignRepository.RemoveCampaignRecipientGroups(
			ctx,
			id,
		)
		if err != nil {
			c.Logger.Errorw("failed to remove campaignrecipient groups", "error", err)
			return errs.Wrap(err)
		}
	} else {
		// if self managed remove only the campaign recipients groups
		err = c.CampaignRepository.RemoveCampaignRecipientGroups(
			ctx,
			id,
		)
		if err != nil {
			c.Logger.Errorw("failed to remove recipient groups", "error", err)
			return errs.Wrap(err)
		}
	}
	if incoming.RecipientGroupIDs.IsSpecified() && !incoming.RecipientGroupIDs.IsNull() {
		recipientGroupIDs := incoming.RecipientGroupIDs.MustGet()
		err = c.CampaignRepository.AddRecipientGroups(
			ctx,
			id,
			recipientGroupIDs,
		)
	}
	if err != nil {
		c.Logger.Errorw("failed to add recipient groups", "error", err)
		return errs.Wrap(err)
	}
	if current.ScheduleAt.IsSpecified() && !current.ScheduleAt.IsNull() {
		// Late-scheduling: persist jitter to the DB so the task runner can apply it
		// when schedule() is called hours later. Only overwrite jitter when the incoming
		// payload explicitly specifies it, unspecified means "leave existing value alone".
		if incoming.JitterMin.IsSpecified() {
			current.JitterMin = incoming.JitterMin
			current.JitterMax = incoming.JitterMax
		}
		err = c.setMostNotableCampaignEvent(ctx, current, data.EVENT_CAMPAIGN_PENDING_SCHEDULE)
		if err != nil {
			return errs.Wrap(err)
		}
	} else {
		// Immediate scheduling: jitter lives in memory only for this call, never written to DB.
		current.JitterMin = incoming.JitterMin
		current.JitterMax = incoming.JitterMax
		err = c.schedule(ctx, session, current)
		if err != nil {
			c.Logger.Errorw("failed to re-schedule campaign", "error", err)
			return errs.Wrap(err)
		}
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// validateAllowDenyIsSameType checks if the allow and deny lists are of the same type
// allow and deny are mutually exclusive
func (c *Campaign) validateAllowDenyIsSameTypeByIDs(
	ctx context.Context,
	campaign *model.Campaign,
) error {
	if campaign.AllowDenyIDs.IsSpecified() && !campaign.AllowDenyIDs.IsNull() {
		allowDenyIDs := campaign.AllowDenyIDs.MustGet()
		if len(allowDenyIDs) == 0 {
			return nil
		}
		entries := make([]*model.AllowDeny, 0, len(allowDenyIDs))
		for _, id := range allowDenyIDs {
			entry, err := c.AllowDenyRepository.GetByID(ctx, id, &repository.AllowDenyOption{})
			if err != nil {
				c.Logger.Errorw("failed to get allow deny by id", "error", err)
				return validate.WrapErrorWithField(errors.New("filter not found"), "allowDenyIDs")
			}
			entries = append(entries, entry)
		}
		return model.ValidateAllowDenySameType(entries)
	}
	return nil
}

// updateSchedulesCampaignStartAndEndDates updates the schedules for a campaign
// it uses the first and last selected weekday and along with sending times to adjust
// the start and end of the campaign
func (c *Campaign) updateSchedulesCampaignStartAndEndDates(
	campaign *model.Campaign,
) error {
	// the send start becomes the first delivery day's start and the send end the
	// last delivery day's end. The day and hour checks come first so their errors
	// are the same as the later model validation gives.
	if campaign.ConstraintWeekDays.MustGet().Count() == 0 {
		return validate.WrapErrorWithField(errors.New("must have at least one day selected"), "ConstraintWeekDays")
	}
	if !campaign.ConstraintStartTime.MustGet().IsBefore(campaign.ConstraintEndTime.MustGet()) {
		return validate.WrapErrorWithField(errors.New("constraint end time must be after start time"), "ConstraintEndTime")
	}
	if err := model.ValidateDailySlotRange(campaign.SendStartAt.MustGet(), campaign.SendEndAt.MustGet()); err != nil {
		return err
	}
	slots, err := model.DailySlots(
		campaign.SendStartAt.MustGet(),
		campaign.SendEndAt.MustGet(),
		campaign.ConstraintWeekDays.MustGet().AsSlice(),
		campaign.ConstraintStartTime.MustGet(),
		campaign.ConstraintEndTime.MustGet(),
		campaign.DailySlotTimeZone(),
	)
	if err != nil {
		return err
	}
	if len(slots) == 0 {
		return validate.WrapErrorWithField(
			errors.New("no selected week day falls inside the delivery dates"),
			"ConstraintWeekDays",
		)
	}
	campaign.SendStartAt.Set(slots[0].Start)
	campaign.SendEndAt.Set(slots[len(slots)-1].End)
	return nil
}

// DeleteByID deletes a campaign by id
func (c *Campaign) DeleteByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
) error {
	return c.deleteByID(ctx, session, id, false)
}

// deleteByID is DeleteByID with a switch that lets a program delete the hidden
// campaigns it owns
func (c *Campaign) deleteByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	allowProgramManaged bool,
) (err error) {
	ae := NewAuditEvent("Campaign.DeleteById", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// a program owns its hidden campaigns; they cannot be deleted through the
	// campaign endpoints, only by removing the program
	existing, err := c.CampaignRepository.GetByID(ctx, id, &repository.CampaignOption{})
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, they answer as not found here
	if !allowProgramManaged && existing.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	// the campaign is closed before its links and rows are removed, so a
	// delete that stops half way never leaves it sending or serving pages
	// without its allow and deny lists
	if existing.IsActive() {
		// closed by another call meanwhile is the same as closed
		if err := c.CampaignRepository.SetClosedAtByID(ctx, id, time.Now()); err != nil && !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
			c.Logger.Errorw("failed to close campaign before delete", "error", err)
			return errs.Wrap(err)
		}
	}
	// delete all campaign-webhook junction records
	err = c.CampaignRepository.RemoveWebhooksByCampaignID(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to delete campaign webhooks by campaign id", "error", err)
		return errs.Wrap(err)
	}
	// delete all campaign-script junction records
	err = c.CampaignRepository.RemoveScriptsByCampaignID(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to delete campaign scripts by campaign id", "error", err)
		return errs.Wrap(err)
	}
	// delete all microsoft device codes for the campaign
	if err = c.MicrosoftDeviceCodeRepository.DeleteByCampaignID(ctx, id); err != nil {
		c.Logger.Errorw("failed to delete microsoft device codes by campaign id", "error", err)
		return errs.Wrap(err)
	}
	// delete all campaign-allowDeny relations to the campaign
	err = c.CampaignRepository.RemoveAllowDenyListsByCampaignID(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to delete campaign allow deny by campaign id", "error", err)
		return errs.Wrap(err)
	}
	// remove all related events
	err = c.CampaignRepository.DeleteEventsByCampaignID(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to delete campaign events by campaign id", "error", err)
		return errs.Wrap(err)
	}
	// delete the relation between the campaign and the recipient groups
	if err := c.CampaignRepository.RemoveCampaignRecipientGroups(ctx, id); err != nil {
		c.Logger.Errorw("failed to delete campaign recipient groups by campaign id",
			"campaignID", id.String(),
			"error", err,
		)
		return errs.Wrap(err)
	}
	err = c.CampaignRecipientRepository.DeleteByCampaigID(
		ctx,
		id,
	)
	if err != nil {
		c.Logger.Errorw("failed to remove recipient groups", "error", err)
		return errs.Wrap(err)
	}
	// delete campaign
	err = c.CampaignRepository.DeleteByID(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to delete campaign by id", "error", err)
		return errs.Wrap(err)
	}
	if c.RemoteBrowserService != nil {
		c.RemoteBrowserService.TerminateByCampaignID(*id)
	}
	c.clearProxySessions(id)
	c.AuditLogAuthorized(ae)
	return nil
}

// DeleteEventByID deletes a single campaign event by its ID
// only allows deletion on open campaigns (not closed)
// recalculates the notable event if the deleted event was the notable one
func (c *Campaign) DeleteEventByID(
	ctx context.Context,
	session *model.Session,
	eventID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("Campaign.DeleteEventByID", session)
	defer c.auditDone(ae, &err)
	ae.Details["eventId"] = eventID.String()

	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}

	// get the event to be deleted
	event, err := c.CampaignRepository.GetEventByID(ctx, eventID)
	if err != nil {
		c.Logger.Errorw("failed to get campaign event by id", "error", err, "eventID", eventID.String())
		return errs.Wrap(err)
	}

	ae.Details["campaignId"] = event.CampaignID.String()
	if event.RecipientID != nil {
		ae.Details["recipientId"] = event.RecipientID.String()
	}

	// get the campaign to check if it's closed
	campaign, err := c.CampaignRepository.GetByID(ctx, event.CampaignID, &repository.CampaignOption{})
	if err != nil {
		c.Logger.Errorw("failed to get campaign", "error", err, "campaignID", event.CampaignID.String())
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}

	// check if campaign is closed
	if campaign.ClosedAt.IsSpecified() && !campaign.ClosedAt.IsNull() {
		c.Logger.Debugw("cannot delete event from closed campaign",
			"campaignID", event.CampaignID.String(),
			"eventID", eventID.String(),
		)
		return errs.ErrCampaignAlreadyClosed
	}

	// get the campaign recipient to recalculate notable event after deletion
	var campaignRecipient *model.CampaignRecipient

	if event.RecipientID != nil {
		campaignRecipient, err = c.CampaignRecipientRepository.GetByCampaignAndRecipientID(
			ctx,
			event.CampaignID,
			event.RecipientID,
			&repository.CampaignRecipientOption{},
		)
		if err != nil {
			c.Logger.Errorw("failed to get campaign recipient",
				"error", err,
				"campaignID", event.CampaignID.String(),
				"recipientID", event.RecipientID.String(),
			)
			return errs.Wrap(err)
		}
	}

	// delete the event
	err = c.CampaignRepository.DeleteEventByID(ctx, eventID)
	if err != nil {
		c.Logger.Errorw("failed to delete campaign event", "error", err, "eventID", eventID.String())
		return errs.Wrap(err)
	}

	// recalculate notable event after deleting an event for this recipient
	if campaignRecipient != nil {
		campaignRecipientID, err := campaignRecipient.ID.Get()
		if err != nil {
			c.Logger.Errorw("campaign recipient has no ID, skipping notable event update",
				"error", err,
				"campaignID", event.CampaignID.String(),
			)
		} else {
			mostNotableEventTypeID, err := c.CampaignRepository.GetMostNotableEventForRecipient(
				ctx,
				event.CampaignID,
				event.RecipientID,
				eventID,
			)
			if err != nil {
				c.Logger.Errorw("failed to get most notable event for recipient",
					"error", err,
					"campaignID", event.CampaignID.String(),
					"recipientID", event.RecipientID.String(),
				)
			} else {
				err = c.CampaignRecipientRepository.UpdateNotableEventByID(ctx, &campaignRecipientID, mostNotableEventTypeID)
				if err != nil {
					c.Logger.Errorw("failed to update campaign recipient notable event",
						"error", err,
						"campaignRecipientID", campaignRecipientID.String(),
					)
				}
			}
		}
	}

	c.AuditLogAuthorized(ae)
	return nil
}

// SendNextBatch sends the next batch of emails
// atm this is only audit logged on auth failures
func (c *Campaign) SendNextBatch(
	ctx context.Context,
	session *model.Session,
) error {
	ae := NewAuditEvent("Campaign.SendNextBatch", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// get next batch
	campaignRecipients, err := c.CampaignRecipientRepository.GetUnsendRecipientsForSending(
		ctx,
		1000, // limit
		&repository.CampaignRecipientOption{
			WithRecipient:      true,
			ExcludeCampaignIDs: c.restingCampaigns(time.Now()),
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get next batch", "error", err)
		return errs.Wrap(err)
	}
	// group campaignrecipients by campaign so if it is send via SMTP we can reuse
	// the connection
	campaignMap := map[string][]*model.CampaignRecipient{}
	for _, campaignRecipient := range campaignRecipients {
		campaignID := campaignRecipient.CampaignID.MustGet().String()
		campaignMap[campaignID] = append(campaignMap[campaignID], campaignRecipient)
	}
	// iterate each campaign and send the messages
	for campaignID, campaignRecipients := range campaignMap {
		err = c.campaignSendFailed(uuid.MustParse(campaignID), c.sendCampaignMessages(ctx, session, campaignID, campaignRecipients))
	}

	return errs.Wrap(err)
}

// campaignSendFailed handles the error of the send of one campaign and
// returns the error that is left. A row the claim found locked by another
// writer (repository.ErrClaimLocked) stops only this campaign for this batch,
// the next batch tries it again, so it is not an error and the campaign does
// not rest. Any other error is logged and the campaign rests.
func (c *Campaign) campaignSendFailed(campaignID uuid.UUID, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, repository.ErrClaimLocked) {
		c.Logger.Debugw("campaign send left for the next batch, a row is locked by another writer",
			"campaignID", campaignID.String(),
		)
		return nil
	}
	c.Logger.Errorw("failed to send campaign messages", "error", err)
	c.restCampaignSends(campaignID, time.Now())
	return err
}

// campaignSendRest is how long the sender leaves out a campaign it could not
// send
const campaignSendRest = time.Minute

// restCampaignSends leaves the rows of a campaign out of the next batches for
// a while. A send that stops with an error can leave the rows of the campaign
// due and untouched, for example when a read fails, a program campaign waits
// or the campaign has no template. The batch has a limit and no order, so the
// same rows would be read first on every run and could fill the whole batch,
// and the other campaigns would never be sent. The rest is kept in memory
// only, a restart sends the campaign again at once.
func (c *Campaign) restCampaignSends(campaignID uuid.UUID, now time.Time) {
	c.sendRests.Store(campaignID, now.Add(campaignSendRest))
}

// restingCampaigns returns the campaigns the sender rests at the time given
// and forgets the rests that have ended
func (c *Campaign) restingCampaigns(now time.Time) []*uuid.UUID {
	ids := []*uuid.UUID{}
	c.sendRests.Range(func(key, value any) bool {
		id, _ := key.(uuid.UUID)
		until, _ := value.(time.Time)
		if !now.Before(until) {
			c.sendRests.Delete(key)
			return true
		}
		ids = append(ids, &id)
		return true
	})
	return ids
}

// calendarContentType is the MIME content type for a calendar invitation.
// Sending an ics file as this alternative part makes Outlook and Exchange
// Online render the native Accept, Tentative and Decline banner in the
// reading pane instead of showing the file as a plain attachment.
const calendarContentType = "text/calendar; method=REQUEST"

// isCalendarAttachment reports whether the file is an ics calendar file.
// A file is only ever sent as a calendar invitation when its extension
// matches, even if SendAsCalendar is enabled, so the flag can never turn a
// regular file into a malformed calendar part.
func isCalendarAttachment(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".ics" || ext == ".ical"
}

func (c *Campaign) sendCampaignMessages(
	ctx context.Context,
	session *model.Session,
	cid string,
	campaignRecipients []*model.CampaignRecipient,
) error {
	campaignID := uuid.MustParse(cid)
	// fetch the campaign to ensure that it is still active and to fetch details for sending
	campaign, err := c.CampaignRepository.GetByID(
		ctx,
		&campaignID,
		&repository.CampaignOption{
			WithCampaignTemplate: false,
			// the send batch also delivers a program's hidden campaigns
			IncludeProgramManaged: true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id",
			"campaignID", campaignID,
			"error", err,
		)
		return errs.Wrap(err)
	}
	// check if the campaign has been close while sending is being processed
	if !campaign.IsActive() {
		c.Logger.Debugw("campaign is not active",
			"campaignID", campaign.ID.MustGet().String(),
		)
		return errors.New("skipping send, campaign is not active")
	}
	// a hidden program campaign sends nothing once its program has ended. An
	// end date moved closer cancels the sends in chunks after the edit and the
	// scheduler closes the program on its next tick, until then the sends wait
	// and are cancelled by the close. The campaign is paused here, so the due
	// read leaves its rows out and they can not fill every batch while the
	// close is still to come or keeps failing. The tick keeps the campaigns of
	// an ended program paused, see ReconcileCampaignPause.
	if programID, err := campaign.ProgramID.Get(); err == nil && c.ProgramService != nil {
		ended, err := c.ProgramService.ProgramRepository.IsEndedByID(ctx, &programID, time.Now())
		if err != nil {
			c.Logger.Errorw("failed to read program end before sending",
				"campaignID", campaignID.String(),
				"error", err,
			)
			return errs.Wrap(err)
		}
		if ended {
			c.Logger.Debugw("skipping send and pausing campaign, program has ended",
				"campaignID", campaignID.String(),
				"programID", programID.String(),
			)
			if err := c.CampaignRepository.PauseOpenByID(ctx, &campaignID); err != nil {
				c.Logger.Errorw("failed to pause campaign of ended program",
					"campaignID", campaignID.String(),
					"error", err,
				)
				return errs.Wrap(err)
			}
			return nil
		}
		// an edit stores the new steps before it cancels the sends of a step it
		// removed, a removed template is never sent. The campaign rests and
		// the edit or the next pass cancels its sends.
		removed, err := c.ProgramService.ProgramRepository.IsCampaignStepRemoved(ctx, &campaignID)
		if err != nil {
			return errs.Wrap(err)
		}
		if removed {
			return errs.Wrap(errors.New("skipping send, the program step of the campaign was removed"))
		}
	}
	// send each template's recipients together, so a template is loaded once per
	// batch and an SMTP connection is shared by recipients with the same sender
	byTemplate := map[uuid.UUID][]*model.CampaignRecipient{}
	order := []uuid.UUID{}
	for _, campaignRecipient := range campaignRecipients {
		templateID, err := campaignRecipient.EffectiveTemplateID(campaign)
		if err != nil {
			c.Logger.Infow("campaign has no template", "error", err)
			return errs.Wrap(errors.New("skipping send, campaign has no template"))
		}
		if _, ok := byTemplate[templateID]; !ok {
			order = append(order, templateID)
		}
		byTemplate[templateID] = append(byTemplate[templateID], campaignRecipient)
	}
	return c.sendTemplateGroups(campaign, order, func(templateID uuid.UUID) error {
		return c.sendCampaignMessagesWithTemplate(
			ctx,
			session,
			campaign,
			templateID,
			byTemplate[templateID],
		)
	})
}

// sendTemplateGroups sends each template's group in order. A group that fails
// with an error is logged and the next group is still tried, and the errors are
// returned together. A template missing its domain, email or sender, or with an
// email that does not parse, closes the whole campaign, which stops the groups
// after it.
func (c *Campaign) sendTemplateGroups(
	campaign *model.Campaign,
	order []uuid.UUID,
	send func(templateID uuid.UUID) error,
) error {
	var sendErrs []error
	for _, templateID := range order {
		if !campaign.IsActive() {
			break
		}
		if err := send(templateID); err != nil {
			c.Logger.Errorw("failed to send campaign messages for template",
				"templateID", templateID.String(),
				"error", err,
			)
			sendErrs = append(sendErrs, err)
		}
	}
	return errors.Join(sendErrs...)
}

// holdProgramSends keeps a hidden campaign of a program open when its template
// can not be sent now. The sends are cancelled and their people planned again
// as if the step was not given, see Program.replanHeldSends, so the scheduler
// skips the step for that pick only and gives the person another template,
// and offers the step again once it can be sent. The program page warns about
// the template. Closing the campaign would end the step for the loop. It
// reports false for a campaign that is not a program campaign, which the
// caller closes.
func (c *Campaign) holdProgramSends(
	ctx context.Context,
	campaign *model.Campaign,
	campaignRecipients []*model.CampaignRecipient,
	reason string,
) (bool, error) {
	if !campaign.IsProgramManaged() {
		return false, nil
	}
	c.Logger.Warnw("program template can not be sent now, its sends are planned again",
		"campaignID", campaign.ID.MustGet().String(),
		"reason", reason,
	)
	if c.ProgramService == nil {
		return true, errs.Wrap(errors.New("program sends held: " + reason))
	}
	ids := make([]*uuid.UUID, 0, len(campaignRecipients))
	for _, cr := range campaignRecipients {
		if id, err := cr.ID.Get(); err == nil {
			ids = append(ids, &id)
		}
	}
	if err := c.CampaignRecipientRepository.Cancel(ctx, ids); err != nil {
		return true, errs.Wrap(err)
	}
	c.ProgramService.replanHeldSends(ctx, campaign, campaignRecipients)
	return true, nil
}

// programTemplateNotSendable returns why a program template can not be sent,
// empty when it can: it is marked as not usable, or it has neither a landing
// page nor a landing proxy
func programTemplateNotSendable(t *model.CampaignTemplate) string {
	if usable, err := t.IsUsable.Get(); err == nil && !usable {
		return "the template is not usable"
	}
	_, errPage := t.LandingPageID.Get()
	_, errProxy := t.LandingProxyID.Get()
	if errPage != nil && errProxy != nil {
		return "the template has no landing page"
	}
	return ""
}

// sendCampaignMessagesWithTemplate sends to recipients that share one template.
// A template that can not be sent closes the campaign, while a hidden campaign
// of a program stays open and its sends wait, see holdProgramSends.
func (c *Campaign) sendCampaignMessagesWithTemplate(
	ctx context.Context,
	session *model.Session,
	campaign *model.Campaign,
	templateID uuid.UUID,
	campaignRecipients []*model.CampaignRecipient,
) error {
	campaignID := campaign.ID.MustGet()
	// the template with the email of its own language. The rows of the other
	// languages get their email from the language rows, see
	// languageSendGroups, so the shared sender and connection stay one per
	// template
	cTemplate, err := c.CampaignTemplateService.GetByIDForLanguage(
		ctx,
		session,
		&templateID,
		"",
		&repository.CampaignTemplateOption{
			WithDomain:             true,
			WithSMTPConfiguration:  true,
			WithAPISender:          true,
			WithIdentifier:         true,
			WithBeforeLandingProxy: true,
			WithLandingProxy:       true,
		},
	)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if held, holdErr := c.holdProgramSends(ctx, campaign, campaignRecipients, "template was deleted"); held {
			return holdErr
		}
		// unsent recipients point at a deleted template. deleting a template
		// closes the campaigns using it, so this only happens before that close
		// is done or when a save raced the delete. the campaign is closed here
		// too, so it can never keep running with recipients it can not send to.
		c.Logger.Warnw("template was deleted, closing campaign",
			"campaignID", campaignID.String(),
			"templateID", templateID.String(),
		)
		// the campaign is read again, as the delete may have moved its first
		// template
		fresh, readErr := c.CampaignRepository.GetByID(ctx, &campaignID, &repository.CampaignOption{})
		if readErr != nil {
			return errs.Wrap(errors.Join(errors.New("template was deleted"), readErr))
		}
		var closeErr error
		if fresh.IsActive() {
			closeErr = c.closeCampaign(
				ctx,
				session,
				&campaignID,
				fresh,
				"template was deleted",
			)
		}
		if closeErr == nil || errors.Is(closeErr, errs.ErrCampaignAlreadyClosed) {
			// the campaign is closed, so the other template groups of this run
			// must not send from the recipients loaded before the close
			_ = campaign.Closed()
			closeErr = nil
		}
		return errs.Wrap(errors.Join(errors.New("template was deleted"), closeErr))
	}
	if err != nil {
		c.Logger.Errorw("failed to get campaign template by id", "error", err)
		// a failed read may pass, a program keeps its campaign and the sends are
		// tried again on the next run
		if campaign.IsProgramManaged() {
			return errs.Wrap(err)
		}
		closeErr := alreadyClosedIsDone(c.closeCampaign(
			ctx,
			session,
			&campaignID,
			campaign,
			"failed get email",
		))
		return errs.Wrap(errors.Join(err, closeErr))
	}
	// a program template must be usable and have a landing page or proxy. A
	// page or proxy removed from it leaves the template in place, but its
	// links would lead nowhere
	if campaign.IsProgramManaged() {
		if reason := programTemplateNotSendable(cTemplate); reason != "" {
			if held, holdErr := c.holdProgramSends(ctx, campaign, campaignRecipients, reason); held {
				return holdErr
			}
		}
	}
	// domain
	domain := cTemplate.Domain
	if domain == nil {
		if held, holdErr := c.holdProgramSends(ctx, campaign, campaignRecipients, "the template has no domain"); held {
			return holdErr
		}
		// if the domain has been removed from the campaign template used in this campaign, close the campaign
		closeErr := alreadyClosedIsDone(c.closeCampaign(
			ctx,
			session,
			&campaignID,
			campaign,
			"Campaign does not have a domain relation",
		))
		if closeErr != nil {
			return errs.Wrap(errors.Join(err, closeErr))
		}
		c.Logger.Warnw("Running campaign does not have a domain relation - cancelling campaign",
			"campaignID", campaignID.String(),
		)
		return nil
	}
	// get campaign's company context for attachment filtering
	var campaignCompanyID *uuid.UUID
	if campaign.CompanyID.IsSpecified() && !campaign.CompanyID.IsNull() {
		companyID := campaign.CompanyID.MustGet()
		campaignCompanyID = &companyID
	}
	// the rows are split by their stamped language and every language is
	// checked before any row is tried. A language that can not be sent closes
	// the campaign, while a program campaign holds only the rows of that
	// language and sends the others
	groups, holdErr, done, err := c.languageSendGroups(ctx, session, campaign, cTemplate, campaignRecipients, campaignCompanyID)
	if done {
		return err
	}
	if len(groups) == 0 {
		return holdErr
	}
	groupRows := []*model.CampaignRecipient{}
	for _, g := range groups {
		groupRows = append(groupRows, g.rows...)
	}
	// check if sending is API or SMTP
	isSmtpCampaign := cTemplate.SMTPConfigurationID.IsSpecified() && !cTemplate.SMTPConfigurationID.IsNull()
	isAPISenderCampaign := cTemplate.APISenderID.IsSpecified() && !cTemplate.APISenderID.IsNull()
	// close the campaign
	if !isSmtpCampaign && !isAPISenderCampaign {
		if held, err := c.holdProgramSends(ctx, campaign, groupRows, "the template has no SMTP configuration or API sender"); held {
			return errors.Join(holdErr, err)
		}
		c.Logger.Warnw("Running campaign does not have a SMTP or API sender relation - cancelling campaign",
			"campaignID", campaignID.String(),
		)
		// if there is no smtp config or api sender, then one of them has been removed from the campaigns template
		return alreadyClosedIsDone(c.closeCampaign(
			ctx,
			session,
			&campaignID,
			campaign,
			"Campaign does not have a either an SMTP configuration or an API Sender",
		))
	}
	if isAPISenderCampaign {
		// send via API, each row with the email of its language
		for _, g := range groups {
			for _, campaignRecipient := range g.rows {
				claimed, err := c.claimForSending(ctx, campaignRecipient)
				if err != nil {
					return errs.Wrap(errors.Join(holdErr, err))
				}
				if !claimed {
					continue
				}
				// generate custom campaign URL if first page is MITM
				customCampaignURL, urlErr := c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
				if urlErr != nil {
					c.Logger.Errorw("failed to get campaign url for API sender", "error", urlErr)
					customCampaignURL = ""
				}

				// send via API with custom URL (domain and template stay the same for assets)
				err = c.APISenderService.SendWithCustomURL(
					ctx,
					session,
					cTemplate,
					campaignRecipient,
					domain,
					g.content.String(),
					g.email,
					customCampaignURL,
					campaignCompanyID,
					campaignID,
				)
				if err != nil {
					c.Logger.Errorw("failed to send message via. API", "error", err)
				}
				err = c.saveSendingResult(
					ctx,
					campaignRecipient,
					err,
				)
				if err != nil {
					c.Logger.Errorw("failed to save sending result", "error", err)
					return errs.Wrap(errors.Join(holdErr, err))
				}
			}
		}
		err = c.setMostNotableCampaignEvent(
			ctx,
			campaign,
			data.EVENT_CAMPAIGN_ACTIVE,
		)
		if err != nil {
			// err is logged in method call
			return errs.Wrap(errors.Join(holdErr, err))
		}
		return holdErr
	}
	if !isSmtpCampaign {
		c.Logger.Error("no sender configuration found")
		return errors.New("no sender configuration found")
	}
	// get the SMTP configuration
	smtpConfigID, err := cTemplate.SMTPConfigurationID.Get()
	if err != nil {
		c.Logger.Infow(
			"failed to get SMTP configuration from template - template no longer usable",
			"smtpConfigID", smtpConfigID,
		)
		return errs.Wrap(err)
	}
	smtpConfig, err := c.SMTPConfigService.GetByID(
		ctx,
		session,
		&smtpConfigID,
		&repository.SMTPConfigurationOption{
			WithHeaders: true,
		},
	)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		c.Logger.Errorw("smtp configuration did not load", "error", err)
		return errs.Wrap(err)
	}
	smtpPort, err := smtpConfig.Port.Get()
	if err != nil {
		c.Logger.Errorw("failed to get smtp port", "error", err)
		return errs.Wrap(err)
	}
	smtpHost, err := smtpConfig.Host.Get()
	if err != nil {
		c.Logger.Errorw("failed to get smtp host", "error", err)
		return errs.Wrap(err)
	}
	smtpIgnoreCertErrors, err := smtpConfig.IgnoreCertErrors.Get()
	if err != nil {
		c.Logger.Errorw("failed to get smtp ignore cert errors", "error", err)
		return errs.Wrap(err)
	}
	emailOptions := []mail.Option{
		mail.WithPort(smtpPort.Int()),
		mail.WithTLSConfig(
			&tls.Config{
				ServerName: smtpHost.String(),
				// #nosec
				InsecureSkipVerify: smtpIgnoreCertErrors,
				// MinVersion:         tls.VersionTLS12,
			},
		),
	}
	// port 465 speaks implicit TLS (SMTPS): the connection is wrapped in
	// TLS on connect instead of being upgraded later via STARTTLS. go-mail
	// ignores the TLS policy while SSL is on.
	if smtpPort.Int() == 465 {
		emailOptions = append(emailOptions, mail.WithSSL())
	}
	// use a custom HELO/EHLO hostname when set, otherwise go-mail
	// falls back to the machine hostname
	if helo, err := smtpConfig.Helo.Get(); err == nil {
		if h := helo.String(); len(h) > 0 {
			emailOptions = append(emailOptions, mail.WithHELO(h))
		}
	}
	// setup authentication if provided
	username, err := smtpConfig.Username.Get()
	if err != nil {
		c.Logger.Errorw("failed to get smtp username", "error", err)
		return errs.Wrap(err)
	}
	password, err := smtpConfig.Password.Get()
	if err != nil {
		c.Logger.Errorw("failed to get smtp password", "error", err)
		return errs.Wrap(err)
	}
	if un := username.String(); len(un) > 0 {
		emailOptions = append(
			emailOptions,
			mail.WithUsername(
				un,
			),
		)
		if pw := password.String(); len(pw) > 0 {
			emailOptions = append(
				emailOptions,
				mail.WithPassword(
					pw,
				),
			)
		}
	}
	// prepare all messages
	messageOptions := []mail.MsgOption{
		mail.WithNoDefaultUserAgent(),
	}
	// buildWith builds the message of a row with the email of its language
	buildWith := func(email *model.Email, content vo.OptionalString1MB) func(*model.CampaignRecipient) (*mail.Msg, error) {
		return func(campaignRecipient *model.CampaignRecipient) (*mail.Msg, error) {
			m := mail.NewMsg(messageOptions...)
			var err error
			/* TODO at the moment the mail envelope from is a email, so it can not be empty by definition
			if envelopefrom.string() == "" {
				// extract the email only from mail.mailheaderfrom
				// and use that as the envelope from
				// this is a fallback if the envelope from is not set
				address, err := netmail.parseaddress(email.mailheaderfrom)
				if err != nil {
					c.logger.errorw("failed to parse mail header 'from'", "error", err)
					return false,errs.Wrap(err)
				}
				err = m.envelopefrom(address.address)
				if err != nil {
					c.logger.errorw("failed to set envelope from", "error", err)
					return false,errs.Wrap(err)
				}
			} else {
				err = m.envelopefrom(email.mailenvelopefrom)
				if err != nil {
					c.logger.errorw("failed to set envelope from", "error", err)
					return false,errs.Wrap(err)
				}
			}
			*/
			err = m.EnvelopeFrom(email.MailEnvelopeFrom.MustGet().String())
			if err != nil {
				c.Logger.Errorw("failed to set envelope from", "error", err)
				return nil, errs.Wrap(err)
			}
			// message id from the sending domain so the host is not leaked
			setMessageIDFromAddress(m, email.MailEnvelopeFrom.MustGet().String())
			// headers
			err = m.From(email.MailHeaderFrom.MustGet().String())
			if err != nil {
				c.Logger.Errorw("failed to set mail header 'From'", "error", err)
				return nil, errs.Wrap(err)
			}
			recpEmail := campaignRecipient.Recipient.Email.MustGet().String()
			err = m.To(recpEmail)
			if err != nil {
				c.Logger.Errorw("failed to set mail header 'To'", "error", err)
				return nil, errs.Wrap(err)
			}

			urlIdentifier := cTemplate.URLIdentifier
			if urlIdentifier == nil {
				c.Logger.Error("url identifier is MUST be loaded for the campaign template")
				return nil, fmt.Errorf("url identifier is MUST be loaded for the campaign template")
			}

			// get template domain for assets and tracking pixel
			domainName, err := domain.Name.Get()
			if err != nil {
				c.Logger.Errorw("failed to get domain name", "error", err)
				return nil, errs.Wrap(err)
			}
			urlPath := cTemplate.URLPath.MustGet().String()

			// generate custom campaign URL if first page is MITM
			customCampaignURL, err := c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
			if err != nil {
				c.Logger.Errorw("failed to get campaign url", "error", err)
				return nil, errs.Wrap(err)
			}

			t := c.TemplateService.CreateMail(
				ctx,
				domainName.String(),
				urlIdentifier.Name.MustGet(),
				urlPath,
				campaignRecipient,
				email,
				nil,
				campaignCompanyID,
				NewFlowContext(cTemplate, campaignID),
			)

			// the only builder that knows about proxy first pages and path mode codes
			(*t)["URL"] = customCampaignURL

			// build per recipient template funcs so that {{MicrosoftDeviceCode}} resolves
			// to a real device code for this campaign recipient.
			// use the actual recipient id (not the campaign recipient row id) so the
			// lookup key matches what the landing page path uses.
			actualRecipientID := campaignRecipient.RecipientID.MustGet()
			recipientDeviceFuncs := c.TemplateService.TemplateFuncsWithDeviceCode(ctx, &campaignID, &actualRecipientID)

			// custom headers support the same per recipient variables as the subject and body
			applyCustomSMTPHeaders(m, smtpConfig.Headers, t, recipientDeviceFuncs, c.Logger)

			// process subject through template
			subjectTemplate, err := template.New("subject").Funcs(recipientDeviceFuncs).Parse(email.MailHeaderSubject.MustGet().String())
			if err != nil {
				c.Logger.Errorw("failed to parse subject template", "error", err)
				return nil, errs.Wrap(err)
			}
			var subjectBuffer bytes.Buffer
			err = subjectTemplate.Execute(&subjectBuffer, t)
			if err != nil {
				c.Logger.Errorw("failed to execute subject template", "error", err)
				return nil, errs.Wrap(err)
			}
			m.Subject(subjectBuffer.String())

			// re-parse the body template per recipient so device code funcs are bound
			// to the correct recipient id
			recipientMailTmpl, err := template.New("email").Funcs(recipientDeviceFuncs).Parse(content.String())
			if err != nil {
				c.Logger.Errorw("failed to parse per recipient mail template", "error", err)
				return nil, errs.Wrap(err)
			}
			var bodyBuffer bytes.Buffer
			err = recipientMailTmpl.Execute(&bodyBuffer, t)
			if err != nil {
				c.Logger.Errorw("failed to execute mail template", "error", err)
				return nil, errs.Wrap(err)
			}
			m.SetBodyString("text/html", bodyBuffer.String())
			// attachments
			attachments := email.Attachments
			for _, emailAttachment := range attachments {
				attachment := emailAttachment.Attachment
				p, err := c.MailService.AttachmentService.GetPath(attachment)
				if err != nil {
					return nil, fmt.Errorf("failed to get attachment path: %s", err)
				}

				// check if attachment should be inline (for cid: references)
				if emailAttachment.IsInline {
					// inline attachment - embedded in email body, can be referenced via cid:filename
					if !attachment.EmbeddedContent.MustGet() {
						// simple inline image - no template processing needed
						m.EmbedFile(p)
					} else {
						// inline image with template processing
						attachmentContent, err := os.ReadFile(p)
						if err != nil {
							return nil, errs.Wrap(err)
						}
						// setup attachment for executing as email template
						attachmentAsEmail := model.Email{
							ID:                email.ID,
							CreatedAt:         email.CreatedAt,
							UpdatedAt:         email.UpdatedAt,
							Name:              email.Name,
							MailEnvelopeFrom:  email.MailEnvelopeFrom,
							MailHeaderFrom:    email.MailHeaderFrom,
							MailHeaderSubject: email.MailHeaderSubject,
							Content:           email.Content,
							AddTrackingPixel:  email.AddTrackingPixel,
							CompanyID:         email.CompanyID,
							Attachments:       email.Attachments,
							Company:           email.Company,
						}
						attachmentAsEmail.Content = nullable.NewNullableWithValue(
							*vo.NewUnsafeOptionalString1MB(string(attachmentContent)),
						)
						// generate custom campaign URL for attachment
						customCampaignURL, err := c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
						if err != nil {
							c.Logger.Errorw("failed to get campaign url for attachment", "error", err)
							return nil, errs.Wrap(err)
						}

						attachmentStr, err := c.TemplateService.CreateMailBodyWithCustomURLAndRecipient(
							ctx,
							urlIdentifier.Name.MustGet(),
							urlPath,
							domain,
							campaignRecipient,
							&attachmentAsEmail,
							nil,
							customCampaignURL,
							campaignCompanyID,
							&campaignID,
							&actualRecipientID,
							NewFlowContext(cTemplate, campaignID),
						)
						if err != nil {
							return nil, errs.Wrap(fmt.Errorf("failed to setup attachment with embedded content: %s", err))
						}
						// use EmbedReader for inline images - sets Content-Disposition: inline and Content-ID header
						// the filename becomes the Content-ID, so use <img src="cid:filename.jpg"> in HTML
						m.EmbedReader(
							filepath.Base(p),
							strings.NewReader(attachmentStr),
						)
					}
				} else if !attachment.EmbeddedContent.MustGet() {
					if attachment.SendAsCalendar.MustGet() && isCalendarAttachment(p) {
						// calendar invitation parsed natively by Outlook, raw file content
						icsContent, err := os.ReadFile(p)
						if err != nil {
							return nil, fmt.Errorf("failed to read calendar file: %s", err)
						}
						m.AddAlternativeString(calendarContentType, string(icsContent))
					} else {
						// regular attachment - shows in attachment list
						m.AttachFile(p)
					}
				} else {
					// regular attachment with template processing
					attachmentContent, err := os.ReadFile(p)
					if err != nil {
						return nil, errs.Wrap(err)
					}
					// setup attachment for executing as email template
					attachmentAsEmail := model.Email{
						ID:                email.ID,
						CreatedAt:         email.CreatedAt,
						UpdatedAt:         email.UpdatedAt,
						Name:              email.Name,
						MailEnvelopeFrom:  email.MailEnvelopeFrom,
						MailHeaderFrom:    email.MailHeaderFrom,
						MailHeaderSubject: email.MailHeaderSubject,
						Content:           email.Content,
						AddTrackingPixel:  email.AddTrackingPixel,
						CompanyID:         email.CompanyID,
						Attachments:       email.Attachments,
						Company:           email.Company,
					}
					attachmentAsEmail.Content = nullable.NewNullableWithValue(
						*vo.NewUnsafeOptionalString1MB(string(attachmentContent)),
					)
					// generate custom campaign URL for attachment
					customCampaignURL, err := c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
					if err != nil {
						c.Logger.Errorw("failed to get campaign url for attachment", "error", err)
						return nil, errs.Wrap(err)
					}

					attachmentStr, err := c.TemplateService.CreateMailBodyWithCustomURLAndRecipient(
						ctx,
						urlIdentifier.Name.MustGet(),
						urlPath,
						domain,
						campaignRecipient,
						&attachmentAsEmail,
						nil,
						customCampaignURL,
						campaignCompanyID,
						&campaignID,
						&actualRecipientID,
						NewFlowContext(cTemplate, campaignID),
					)
					if err != nil {
						return nil, errs.Wrap(fmt.Errorf("failed to setup attachment with embedded content: %s", err))
					}
					if attachment.SendAsCalendar.MustGet() && isCalendarAttachment(p) {
						// calendar invitation parsed natively by Outlook, with rendered variables
						m.AddAlternativeString(calendarContentType, attachmentStr)
					} else {
						m.AttachReadSeeker(
							filepath.Base(p),
							strings.NewReader(attachmentStr),
						)
					}
				}
			}
			return m, nil
		}
	}
	// claim and prepare the messages of every language, a row whose message
	// can not be built gets a failed send event and is not tried again. All
	// languages share the SMTP connection below.
	messages := []*mail.Msg{}
	mailToCampaignRecipient := map[string]*model.CampaignRecipient{}
	var buildErr error
	for _, g := range groups {
		built, byAddress, err := c.claimAndBuildMessages(ctx, g.rows, buildWith(g.email, g.content))
		messages = append(messages, built...)
		for address, campaignRecipient := range byAddress {
			mailToCampaignRecipient[address] = campaignRecipient
		}
		if err != nil {
			// the languages after this one stay due, like the rows not reached
			buildErr = err
			break
		}
	}
	buildErr = errors.Join(holdErr, buildErr)
	// the messages built before the build stopped are claimed, so they are sent
	// and their results saved before the error is returned
	if buildErr != nil && !errors.Is(buildErr, repository.ErrClaimLocked) {
		c.Logger.Errorw("building messages stopped, the rows not reached stay due", "error", buildErr)
	}
	// every row was cancelled, changed after the batch was read or failed to build
	if len(messages) == 0 {
		return errs.Wrap(buildErr)
	}

	// send the messages
	// the client sends all the messages and ensure that all messages are sent
	// in the same connection
	var mc *mail.Client

	// Try different authentication methods based on configuration
	// If username is provided, use authentication; otherwise try without auth first
	if un := username.String(); len(un) > 0 {
		// Try CRAM-MD5 first when credentials are provided
		emailOptionsCRAM5 := append(emailOptions, mail.WithSMTPAuth(mail.SMTPAuthCramMD5))
		mc, _ = mail.NewClient(smtpHost.String(), emailOptionsCRAM5...)
		mc.SetLogger(log.NewGoMailLoggerAdapter(c.Logger))
		mc.SetDebugLog(true)
		if build.Flags.Production {
			mc.SetTLSPolicy(mail.TLSMandatory)
		} else {
			mc.SetTLSPolicy(mail.TLSOpportunistic)
		}
		err = mc.DialAndSendWithContext(ctx, messages...)

		// Check if it's an authentication error and try PLAIN auth
		if err != nil && (strings.Contains(err.Error(), "535 ") ||
			strings.Contains(err.Error(), "534 ") ||
			strings.Contains(err.Error(), "538 ") ||
			strings.Contains(err.Error(), "CRAM-MD5") ||
			strings.Contains(err.Error(), "authentication failed")) {
			c.Logger.Debugf("CRAM-MD5 authentication failed, trying PLAIN auth", "error", err)
			emailOptionsBasic := emailOptions
			emailOptionsBasic = append(emailOptions, mail.WithSMTPAuth(mail.SMTPAuthPlain))
			mc, _ = mail.NewClient(smtpHost.String(), emailOptionsBasic...)
			mc.SetLogger(log.NewGoMailLoggerAdapter(c.Logger))
			mc.SetDebugLog(true)
			if build.Flags.Production {
				mc.SetTLSPolicy(mail.TLSMandatory)
			} else {
				mc.SetTLSPolicy(mail.TLSOpportunistic)
			}
			err = mc.DialAndSendWithContext(ctx, messages...)
		}
	} else {
		// No credentials provided, try without authentication (e.g., local postfix)
		mc, _ = mail.NewClient(smtpHost.String(), emailOptions...)
		mc.SetLogger(log.NewGoMailLoggerAdapter(c.Logger))
		mc.SetDebugLog(true)
		if build.Flags.Production {
			mc.SetTLSPolicy(mail.TLSMandatory)
		} else {
			mc.SetTLSPolicy(mail.TLSOpportunistic)
		}
		err = mc.DialAndSendWithContext(ctx, messages...)

		// If no-auth fails and we get an auth-related error, log it appropriately
		if err != nil && (strings.Contains(err.Error(), "530 ") ||
			strings.Contains(err.Error(), "535 ") ||
			strings.Contains(err.Error(), "authentication required") ||
			strings.Contains(err.Error(), "AUTH")) {
			c.Logger.Warnw("Server requires authentication but no credentials provided", "error", err)
		}
	}
	if err != nil {
		c.Logger.Errorw("failed to send test email", "error", err)
	}
	// check each message if has been sent and save the result for each
	for _, m := range messages {
		var sendError error = nil
		if m.HasSendError() {
			sendError = m.SendError()
		} else if !m.IsDelivered() {
			// the server never took the message, for example it could not be
			// reached or refused the login, so the client gives no error on the
			// message itself. It is not sent.
			sendError = smtpNotDeliveredError(err)
		}
		// deref 0 as only a single recipient in each mail
		to := m.GetToString()[0]
		campaignRecipient := mailToCampaignRecipient[to]
		// only a message the server accepted has its Message-ID stored
		if m.IsDelivered() {
			if crID, crErr := campaignRecipient.ID.Get(); crErr == nil {
				c.storeMessageID(ctx, &crID, sentMessageID(m, smtpConfig.Headers))
			}
		}
		err := c.saveSendingResult(
			ctx,
			campaignRecipient,
			sendError,
		)
		if err != nil {
			c.Logger.Errorw("failed to save sending result", "error", err)
		}
	}
	// check if most notable event
	err = c.setMostNotableCampaignEvent(
		ctx,
		campaign,
		data.EVENT_CAMPAIGN_ACTIVE,
	)
	if err != nil {
		// err is logged in method call
		return errs.Wrap(errors.Join(err, buildErr))
	}
	return errs.Wrap(buildErr)
}

// buildFailureLimit is how many rows in a row may fail to build before the
// rest of the group is left for a later send. A failure on every row is most
// likely not about the person, for example a missing attachment file or a
// device code service that is down, so only a few rows are failed and the
// campaign rests, see SendNextBatch.
const buildFailureLimit = 3

// claimAndBuildMessages claims each row and builds its message. A row is
// claimed before its message is built, so a row whose message can not be built,
// for example a device code that Microsoft refuses, is already marked as tried.
// It gets a failed send event with the reason and is not tried again, and the
// other rows are still built. After buildFailureLimit failures in a row, or when
// a row can not be claimed, it stops and returns the error together with the
// messages built so far. Those rows are claimed, so the caller must still send
// them; the rows not reached stay due.
func (c *Campaign) claimAndBuildMessages(
	ctx context.Context,
	campaignRecipients []*model.CampaignRecipient,
	build func(campaignRecipient *model.CampaignRecipient) (*mail.Msg, error),
) ([]*mail.Msg, map[string]*model.CampaignRecipient, error) {
	messages := []*mail.Msg{}
	mailToCampaignRecipient := make(map[string]*model.CampaignRecipient, len(campaignRecipients))
	failuresInARow := 0
	for _, campaignRecipient := range campaignRecipients {
		claimed, err := c.claimForSending(ctx, campaignRecipient)
		if err != nil {
			return messages, mailToCampaignRecipient, err
		}
		if !claimed {
			continue
		}
		m, buildErr := build(campaignRecipient)
		if buildErr != nil {
			c.Logger.Errorw("failed to build message, the send is saved as failed",
				"campaignRecipientID", campaignRecipient.ID.MustGet().String(),
				"error", buildErr,
			)
			// a failed save is only logged, as after the send, so the messages
			// already built are still sent
			if err := c.saveSendingResult(ctx, campaignRecipient, buildErr); err != nil {
				c.Logger.Errorw("failed to save sending result", "error", err)
			}
			failuresInARow++
			if failuresInARow >= buildFailureLimit {
				return messages, mailToCampaignRecipient, fmt.Errorf(
					"%d messages in a row failed to build, last error: %w", failuresInARow, buildErr,
				)
			}
			continue
		}
		failuresInARow = 0
		// map the recipient address to the row so the result of each message
		// can be saved after the send
		mailToCampaignRecipient[m.GetToString()[0]] = campaignRecipient
		messages = append(messages, m)
	}
	return messages, mailToCampaignRecipient, nil
}

// claimForSending marks a row of the batch as tried and reports whether it may
// be sent. The batch is read before any of its campaigns are sent, so a row
// can be cancelled, sent, paused or lose its recipient while the campaigns
// before it are sent. Such a row is not claimed and is skipped. The last
// attempt time keeps a row from being sent again if a panic or an error in a
// third party library stops the send. A row with no recipient loaded is
// cancelled, it can not be sent.
func (c *Campaign) claimForSending(
	ctx context.Context,
	campaignRecipient *model.CampaignRecipient,
) (bool, error) {
	campaignRecipientID := campaignRecipient.ID.MustGet()
	if campaignRecipient.Recipient == nil {
		if err := c.CampaignRecipientRepository.Cancel(ctx, []*uuid.UUID{&campaignRecipientID}); err != nil {
			return false, errs.Wrap(fmt.Errorf("failed to cancel campaign recipient with no recipient: %w", err))
		}
		c.Logger.Infow("campaign recipient has no recipient, cancelled",
			"campaignRecipientID", campaignRecipientID.String(),
		)
		return false, nil
	}
	now := time.Now()
	claimed, err := c.CampaignRecipientRepository.ClaimForSending(ctx, &campaignRecipientID, now)
	if errors.Is(err, repository.ErrClaimLocked) {
		// the rest of the campaign is left for the next batch, see
		// campaignSendFailed
		c.Logger.Debugw("campaign recipient is locked by another writer, left for the next batch",
			"campaignRecipientID", campaignRecipientID.String(),
		)
		return false, err
	}
	if err != nil {
		c.Logger.Errorw("CRITICAL - failed to update last attempted at - aborting",
			"error", err,
		)
		return false, fmt.Errorf("failed to update last attempted at: %s \nThis is critical for sending, aborting...", err)
	}
	if !claimed {
		c.Logger.Debugw("campaign recipient changed after the batch was read, not sent",
			"campaignRecipientID", campaignRecipientID.String(),
		)
		return false, nil
	}
	campaignRecipient.LastAttemptAt = nullable.NewNullableWithValue(now)
	return true, nil
}

// saveSendingResult saves a result from a send campaign atttempts
// smtpNotDeliveredError is the reason stored for a message the SMTP server
// never took, with the error of the whole send when there is one
func smtpNotDeliveredError(sendErr error) error {
	if sendErr != nil {
		return fmt.Errorf("message not delivered: %w", sendErr)
	}
	return errors.New("message not delivered")
}

func (c *Campaign) saveSendingResult(
	ctx context.Context,
	campaignRecipient *model.CampaignRecipient,
	sendError error,
) error {
	var err error
	// only the sent time is written. The row was read before the send, and
	// writing it all back would undo what others changed meanwhile, such as a
	// cancel, a recipient delete or an anonymize. A failed send keeps the last
	// attempt time set when the row was claimed.
	if sendError == nil {
		now := time.Now()
		campaignRecipient.SentAt = nullable.NewNullableWithValue(now)
		campaignRecipientID := campaignRecipient.ID.MustGet()
		err = c.CampaignRecipientRepository.SetSentAtByID(ctx, &campaignRecipientID, now)
		if err != nil {
			c.Logger.Errorw("failed to update campaign recipient by id", "error", err)
		}
	}
	// persist the event
	id := uuid.New()
	eventName := data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT
	if sendError != nil {
		eventName = data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_FAILED
	}
	eventID := cache.EventIDByName[eventName]
	data := vo.NewEmptyOptionalString1MB()
	if sendError != nil {
		data, err = vo.NewOptionalString1MB(sendError.Error())
		if err != nil {
			return errs.Wrap(fmt.Errorf("failed to create reason: %s", err))
		}
	}
	campaignID := campaignRecipient.CampaignID.MustGet()
	recipientID := campaignRecipient.RecipientID.MustGet()
	campaignEvent := &model.CampaignEvent{
		ID:          &id,
		CampaignID:  &campaignID,
		RecipientID: &recipientID,
		IP:          vo.NewOptionalString64Must(""),
		UserAgent:   vo.NewOptionalString255Must(""),
		EventID:     eventID,
		Data:        data,
		Metadata:    vo.NewEmptyOptionalString1MB(),
	}
	// a send failure reason can contain the recipient address, so an anonymous
	// campaign must not keep it. Anonymize blanks the data along with identity. a real
	// anonymous recipient always carries a pseudonym here (assigned at materialization),
	// and the helper strips on that regardless of the flag; the flag only covers the
	// unexpected case where a pseudonym is missing, so on a lookup error default to not
	// anonymous to avoid stripping a normal campaign's send event.
	sendIsAnon, anonErr := c.CampaignRepository.IsAnonymousByID(ctx, &campaignID)
	if anonErr != nil {
		c.Logger.Errorw("failed to check campaign anonymity for send result event", "error", anonErr)
		sendIsAnon = false
	}
	anonymizeEventForRecipient(sendIsAnon, campaignRecipient, campaignEvent)
	err = c.CampaignRepository.SaveEvent(ctx, campaignEvent)
	if err != nil {
		return fmt.Errorf("failed to save event: %s", err)
	}
	// handle most notable event
	err = c.SetNotableCampaignRecipientEvent(
		ctx,
		campaignRecipient,
		cache.EventNameByID[eventID.String()],
	)
	if err != nil {
		// logging was done in the previous call
		return errs.Wrap(err)
	}
	// handle webhooks
	err = c.HandleWebhooks(
		ctx,
		&campaignID,
		&recipientID,
		eventName,
		nil,
	)
	if err != nil {
		return errs.Wrap(err)
	}
	return nil
}

// saveEventCampaignClose saves an event about closing a campaign
func (c *Campaign) saveEventCampaignClose(
	ctx context.Context,
	campaignID *uuid.UUID,
	reason string,
) error {
	// persist the event
	id := uuid.New()
	r, err := vo.NewOptionalString1MB(reason)
	if err != nil {
		return errs.Wrap(err)
	}
	campaignEvent := &model.CampaignEvent{
		ID:          &id,
		CampaignID:  campaignID,
		RecipientID: nil,
		IP:          vo.NewOptionalString64Must(""),
		UserAgent:   vo.NewOptionalString255Must(""),
		EventID:     cache.EventIDByName[data.EVENT_CAMPAIGN_CLOSED],
		Data:        r,
		Metadata:    vo.NewEmptyOptionalString1MB(),
	}
	err = c.CampaignRepository.SaveEvent(ctx, campaignEvent)
	if err != nil {
		return fmt.Errorf("failed to save event: %s", err)
	}
	// handle webhooks
	err = c.HandleWebhooks(
		ctx,
		campaignID,
		nil,
		data.EVENT_CAMPAIGN_CLOSED,
		nil,
	)
	if err != nil {
		return errs.Wrap(err)
	}
	return nil
}

// HandleCloseCampaigns closes campaigns that are past their end time
func (c *Campaign) HandleCloseCampaigns(
	ctx context.Context,
	session *model.Session,
) error {
	ae := NewAuditEvent("Campaign.HandleCloseCampaigns", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// get all campaigns that are past their end time
	// and not yet closed
	campaigns, err := c.CampaignRepository.GetAllReadyToClose(
		ctx,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get closed campaigns", "error", err)
		return errs.Wrap(err)
	}
	// close the campaigns
	closedCampaignIDs := []string{}
	failedCampaignIDs := []string{}
	// only a campaign that really closed is audited as closed
	recordClose := func(id uuid.UUID, err error) {
		switch {
		case err == nil:
			closedCampaignIDs = append(closedCampaignIDs, id.String())
		case !errors.Is(err, errs.ErrCampaignAlreadyClosed):
			failedCampaignIDs = append(failedCampaignIDs, id.String())
		}
	}
	for _, campaign := range campaigns.Rows {
		campaignID := campaign.ID.MustGet()
		c.Logger.Debugw("closing campaign with id", "campaignID", campaignID)
		var err error
		// if there is no campaign template closing is due to missing template.
		// the first template only picks the close reason, the campaign closes
		// either way.
		campaignTemplateID, err := campaign.TemplateID.Get()
		if err != nil {
			err = c.closeCampaign(
				ctx,
				session,
				&campaignID,
				campaign,
				"Campaign closed due to missing campaign template",
			)
			// one failed close must not hold up the other campaigns due now
			c.handleCloseError(err, &campaignID)
			recordClose(campaignID, err)
			continue
		}
		// check if the template is unusable
		cTemplate, err := c.CampaignTemplateService.GetByID(
			ctx,
			session,
			&campaignTemplateID,
			&repository.CampaignTemplateOption{},
		)
		if cTemplate == nil || err != nil {
			err = c.closeCampaign(
				ctx,
				session,
				&campaignID,
				campaign,
				"Campaign closed due to unusable template",
			)
			c.handleCloseError(err, &campaignID)
			recordClose(campaignID, err)
			continue
		}
		err = c.closeCampaign(
			ctx,
			session,
			&campaignID,
			campaign,
			"Campaign closed due to over close time",
		)
		c.handleCloseError(err, &campaignID)
		recordClose(campaignID, err)
	}
	// written only when a campaign was closed. A campaign that keeps failing is
	// retried on every run and is in the error log, an event per run would
	// fill the audit log
	if len(closedCampaignIDs) > 0 {
		ae.Details["closedCampaignIds"] = closedCampaignIDs
		if len(failedCampaignIDs) > 0 {
			ae.Details["failedCampaignIds"] = failedCampaignIDs
		}
		c.AuditLogAuthorized(ae)
	}
	return nil
}

func (c *Campaign) handleCloseError(err error, campaignID *uuid.UUID) {
	if err != nil && !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
		c.Logger.Errorw("failed to close campaign by id", "error", err)
		return
	}
	if go_errors.Is(err, errs.ErrCampaignAlreadyClosed) {
		c.Logger.Debugw("campaign already closed", "error", err)
		return
	}
	c.Logger.Debugw("closed campaign with id", "campaignID", campaignID)
}

// HandleAnonymizeCampaigns anonymizes campaigns are ready for anonymization
func (c *Campaign) HandleAnonymizeCampaigns(
	ctx context.Context,
	session *model.Session,
) error {
	ae := NewAuditEvent("Campaign.HandleAnonymizeCampaigns", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// get all campaigns that are past their end time
	// and not yet closed
	campaigns, err := c.CampaignRepository.GetReadyToAnonymize(
		ctx,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get ready to anonymize campaigns", "error", err)
		return errs.Wrap(err)
	}
	// close and anonymize the campaigns
	anonymizedIDs := []string{}
	failedIDs := []string{}
	for _, campaign := range campaigns.Rows {
		campaignID := campaign.ID.MustGet()
		c.Logger.Debugw("anonymizing campaign with id", "campaignID", campaignID)
		err = c.anonymizeByID(ctx, session, &campaignID, true)

		if errors.Is(err, errAnonymizeNotDue) {
			c.Logger.Debugw("campaign anonymize date changed, not anonymized", "campaignID", campaignID)
			continue
		}
		if errors.Is(err, errs.ErrCampaignAlreadyAnonymized) {
			c.Logger.Debugw("campaign already anonymized", "error", err)
			continue
		}
		if errors.Is(err, errs.ErrCampaignAlreadyClosed) {
			// the campaign is closed by another run, it is anonymized on a later run
			c.Logger.Debugw("campaign closed elsewhere, not anonymized in this run", "campaignID", campaignID)
			continue
		}
		if err != nil {
			c.Logger.Errorw("failed to anonymize campaign by id", "error", err)
			failedIDs = append(failedIDs, campaignID.String())
			continue
		}
		anonymizedIDs = append(anonymizedIDs, campaignID.String())
		c.Logger.Debugw("anonymized campaign with id", "campaignID", campaignID)
	}
	// written only when a campaign was anonymized, see HandleCloseCampaigns
	if len(anonymizedIDs) > 0 {
		ae.Details["anonymizedCampaignIds"] = anonymizedIDs
		if len(failedIDs) > 0 {
			ae.Details["failedCampaignIds"] = failedIDs
		}
		c.AuditLogAuthorized(ae)
	}
	return nil
}

// HandleDataAnonymizeCampaigns anonymizes the submitted data of campaigns that
// are ready for data anonymization
func (c *Campaign) HandleDataAnonymizeCampaigns(
	ctx context.Context,
	session *model.Session,
) error {
	ae := NewAuditEvent("Campaign.HandleDataAnonymizeCampaigns", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// get all campaigns that are ready to have their submitted data anonymized
	campaigns, err := c.CampaignRepository.GetReadyToDataAnonymize(
		ctx,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get ready to data anonymize campaigns", "error", err)
		return errs.Wrap(err)
	}
	// anonymize the submitted data of the campaigns
	anonymizedIDs := []string{}
	failedIDs := []string{}
	for _, campaign := range campaigns.Rows {
		campaignID := campaign.ID.MustGet()
		c.Logger.Debugw("anonymizing campaign data with id", "campaignID", campaignID)
		err = c.anonymizeDataByID(ctx, session, &campaignID, true)
		if errors.Is(err, errAnonymizeNotDue) {
			c.Logger.Debugw("campaign data anonymize date changed, not anonymized", "campaignID", campaignID)
			continue
		}
		if errors.Is(err, errs.ErrCampaignDataAlreadyAnonymized) {
			c.Logger.Debugw("campaign data already anonymized", "error", err)
			continue
		}
		if err != nil {
			c.Logger.Errorw("failed to anonymize campaign data by id", "error", err)
			failedIDs = append(failedIDs, campaignID.String())
			continue
		}
		anonymizedIDs = append(anonymizedIDs, campaignID.String())
		c.Logger.Debugw("anonymized campaign data with id", "campaignID", campaignID)
	}
	// written only when a campaign was anonymized, see HandleCloseCampaigns
	if len(anonymizedIDs) > 0 {
		ae.Details["dataAnonymizedCampaignIds"] = anonymizedIDs
		if len(failedIDs) > 0 {
			ae.Details["failedCampaignIds"] = failedIDs
		}
		c.AuditLogAuthorized(ae)
	}
	return nil
}

// SchedulePendingCampaigns is called by the task runner. It finds all campaigns
// whose schedule_at time has passed and triggers schedule() for each.
func (c *Campaign) SchedulePendingCampaigns(
	ctx context.Context,
	session *model.Session,
) error {
	ae := NewAuditEvent("Campaign.SchedulePendingCampaigns", session)
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	pending, err := c.CampaignRepository.GetReadyToLateSchedule(
		ctx,
		&repository.CampaignOption{
			WithRecipientGroups: true,
			WithAllowDeny:       true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaigns ready for late scheduling", "error", err)
		return errs.Wrap(err)
	}
	scheduledIDs := []string{}
	failedIDs := []string{}
	for _, campaign := range pending.Rows {
		campaignID := campaign.ID.MustGet()
		// Clear schedule_at BEFORE calling schedule() so that a concurrent task runner tick
		// or a second server instance cannot pick up the same campaign and double-schedule it.
		// If schedule() subsequently fails the campaign will remain in pending_schedule state
		// with a null schedule_at; an operator can re-set schedule_at to retry.
		clearScheduleAt := model.Campaign{}
		clearScheduleAt.ScheduleAt.SetNull()
		if err := c.CampaignRepository.UpdateByID(ctx, &campaignID, &clearScheduleAt); err != nil {
			c.Logger.Errorw("failed to clear schedule_at before late-scheduling, skipping campaign", "campaignID", campaignID, "error", err)
			// skip this campaign, better to retry next tick than to risk a double-schedule
			continue
		}
		// Jitter is loaded from the DB columns (persisted at creation/update time).
		if err := c.schedule(ctx, session, campaign); err != nil {
			c.Logger.Errorw("failed to late-schedule campaign", "campaignID", campaignID, "error", err)
			failedIDs = append(failedIDs, campaignID.String())
			// a language whose content can not be sent closes the campaign with
			// the reason, as the sender does, so it does not wait unseen
			var contentErr languageContentError
			if go_errors.As(err, &contentErr) {
				c.closeUnschedulable(ctx, session, &campaignID, campaign, contentErr)
			}
			// continue to next, don't abort the whole run
			continue
		}
		scheduledIDs = append(scheduledIDs, campaignID.String())
		// Clear persisted jitter now that scheduling is done, it is no longer needed.
		clearJitter := model.Campaign{}
		clearJitter.JitterMin.SetNull()
		clearJitter.JitterMax.SetNull()
		if err := c.CampaignRepository.UpdateByID(ctx, &campaignID, &clearJitter); err != nil {
			c.Logger.Errorw("failed to clear jitter after late-scheduling", "campaignID", campaignID, "error", err)
			// non-fatal, jitter columns being non-null is harmless after scheduling
		}
		c.Logger.Infow("late-scheduled campaign", "campaignID", campaignID)
	}
	// a campaign is taken off the pending list before it is scheduled, so a
	// failure is not retried and is written once
	if len(scheduledIDs) > 0 || len(failedIDs) > 0 {
		ae.Details["scheduledCampaignIds"] = scheduledIDs
		if len(failedIDs) > 0 {
			ae.Details["failedCampaignIds"] = failedIDs
		}
		if len(scheduledIDs) == 0 {
			c.AuditLogFailed(ae, errs.NewCustomError(errors.New("no campaign scheduled")))
		} else {
			c.AuditLogAuthorized(ae)
		}
	}
	return nil
}

// CloseCampaignByID closes a campaign by id
// DeleteDeviceCodesByCampaignID deletes all device codes for a campaign so every recipient
// gets a fresh code (and picks up any proxy change) on their next page visit.
func (c *Campaign) DeleteDeviceCodesByCampaignID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("Campaign.DeleteDeviceCodesByCampaignID", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.Wrap(errs.ErrAuthorizationFailed)
	}
	campaign, err := c.CampaignRepository.GetByID(ctx, id, &repository.CampaignOption{})
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	if c.MicrosoftDeviceCodeRepository == nil {
		return nil
	}
	if err := c.MicrosoftDeviceCodeRepository.DeleteByCampaignID(ctx, id); err != nil {
		c.Logger.Errorw("failed to delete device codes for campaign", "error", err, "campaignID", id.String())
		return errs.Wrap(err)
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// PauseCampaignByID pauses the sending of a campaign. Only the delivery of
// remaining recipients stops: the landing page and event recording stay live,
// so this is distinct from closing. A paused campaign is resumed with a fresh
// delivery window.
//
// Pause applies to a campaign, started or not yet started, that still has
// recipients to send to and is not self managed, since a self managed campaign
// has no scheduled sending to pause.
func (c *Campaign) PauseCampaignByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("Campaign.PauseCampaignByID", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.Wrap(errs.ErrAuthorizationFailed)
	}
	campaign, err := c.CampaignRepository.GetByID(ctx, id, &repository.CampaignOption{})
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	// a closed campaign has no sending left to pause
	if campaign.ClosedAt.IsSpecified() && !campaign.ClosedAt.IsNull() {
		return errs.Wrap(errs.ErrCampaignAlreadyClosed)
	}
	if campaign.IsPaused() {
		return errs.Wrap(errs.ErrCampaignAlreadyPaused)
	}
	// self managed campaigns send on manual action, there is no schedule to pause
	if campaign.IsSelfManaged() {
		return errs.Wrap(errs.ErrCampaignCannotPause)
	}
	// nothing to pause if every recipient is already sent, cancelled or attempted
	remaining, err := c.CampaignRecipientRepository.GetUnsendRecipients(
		ctx,
		id,
		repository.NO_LIMIT,
		&repository.CampaignRecipientOption{},
	)
	if err != nil && !go_errors.Is(err, gorm.ErrRecordNotFound) {
		c.Logger.Errorw("failed to get unsent recipients", "error", err)
		return errs.Wrap(err)
	}
	if len(remaining) == 0 {
		return errs.Wrap(errs.ErrCampaignNothingToSend)
	}
	if err := c.CampaignRepository.SetPausedByID(ctx, id); err != nil {
		c.Logger.Errorw("failed to pause campaign", "error", err)
		return errs.Wrap(err)
	}
	if err := c.saveCampaignEvent(ctx, id, data.EVENT_CAMPAIGN_PAUSED, "Sending paused"); err != nil {
		c.Logger.Errorw("failed to save campaign paused event", "error", err)
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// ResumeCampaignByID resumes a paused campaign. The remaining recipients are
// spread evenly, with jitter, over the new delivery window supplied in the
// request. The old send times are in the past, so resuming without rescheduling
// would send everything at once.
//
// The campaign's original send start and end are left as they were, so it keeps
// its place in the active list and its planned window as a record. The resume
// window drives only the recipients' new send times. If a close date is set and
// would fall on or before the resume window, resume is rejected so the automatic
// close does not cancel the sending that was just rescheduled.
func (c *Campaign) ResumeCampaignByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	req *model.Campaign,
) (err error) {
	ae := NewAuditEvent("Campaign.ResumeCampaignByID", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.Wrap(errs.ErrAuthorizationFailed)
	}
	campaign, err := c.CampaignRepository.GetByID(ctx, id, &repository.CampaignOption{})
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	if campaign.ClosedAt.IsSpecified() && !campaign.ClosedAt.IsNull() {
		return errs.Wrap(errs.ErrCampaignAlreadyClosed)
	}
	if !campaign.IsPaused() {
		return errs.Wrap(errs.ErrCampaignNotPaused)
	}
	// validate the new delivery window
	if err := req.ValidateSendTimesSet(); err != nil {
		return errs.Wrap(err)
	}
	startAt := req.SendStartAt.MustGet().Truncate(time.Minute)
	endAt := req.SendEndAt.MustGet().Truncate(time.Minute)
	if !endAt.After(startAt) {
		return validate.WrapErrorWithField(errors.New("send end time must be after start time"), "sendEndAt")
	}
	if !endAt.After(time.Now()) {
		return validate.WrapErrorWithField(errors.New("send end time must be in the future"), "sendEndAt")
	}
	// a scheduled date that closes the campaign on or before the resume window would
	// cancel the sends we are about to reschedule. both the close sweep (close at)
	// and the anonymize sweep (anonymize at, which closes before it anonymizes) do
	// this. a started campaign cannot have these dates edited, so the resume window
	// must finish before whichever is set.
	if v, err := campaign.CloseAt.Get(); err == nil {
		if !v.After(endAt) {
			return validate.WrapErrorWithField(
				fmt.Errorf("the delivery finish must be before the campaign close date (%s)", utils.RFC3339UTC(v)),
				"sendEndAt",
			)
		}
	}
	if v, err := campaign.AnonymizeAt.Get(); err == nil {
		if !v.After(endAt) {
			return validate.WrapErrorWithField(
				fmt.Errorf("the delivery finish must be before the campaign anonymize date (%s)", utils.RFC3339UTC(v)),
				"sendEndAt",
			)
		}
	}
	// Daily Slots mode: the request carries week day and daily time constraints that
	// the reschedule must honor, the same options as the campaign scheduler. Validate
	// them before any recipient is touched so an invalid schedule fails fast.
	useConstraints := req.ConstraintWeekDays.IsSpecified() && !req.ConstraintWeekDays.IsNull()
	if useConstraints {
		if err := req.ValidateScheduledTimes(); err != nil {
			return errs.Wrap(err)
		}
		if err := model.ValidateDailySlotRange(startAt, endAt); err != nil {
			return errs.Wrap(err)
		}
		cStart := req.ConstraintStartTime.MustGet()
		cEnd := req.ConstraintEndTime.MustGet()
		if cStart.IsAfter(cEnd) || cStart.IsEqual(cEnd) {
			return validate.WrapErrorWithField(errors.New("daily end time must be after start time"), "constraintEndTime")
		}
		wd := req.ConstraintWeekDays.MustGet()
		if wd.Count() == 0 {
			return validate.WrapErrorWithField(errors.New("must have at least one day selected"), "constraintWeekDays")
		}
		if req.DailySlotTimeZone() == nil {
			if !wd.IsWithin(&startAt, &endAt) {
				return validate.WrapErrorWithField(errors.New("selected week days must be within the delivery window"), "constraintWeekDays")
			}
		} else if err := model.ValidateDailySlotWeekDays(startAt, endAt, wd, cStart, cEnd, req.DailySlotTimeZone()); err != nil {
			return errs.Wrap(err)
		}
	}
	// read jitter from the request, both or neither
	jitterMin := 0
	jitterMax := 0
	if v, err := req.JitterMin.Get(); err == nil {
		jitterMin = v
	}
	if v, err := req.JitterMax.Get(); err == nil {
		jitterMax = v
	}
	// the remaining recipients: not sent, not cancelled, not attempted
	remaining, err := c.CampaignRecipientRepository.GetUnsendRecipients(
		ctx,
		id,
		repository.NO_LIMIT,
		&repository.CampaignRecipientOption{},
	)
	if err != nil && !go_errors.Is(err, gorm.ErrRecordNotFound) {
		c.Logger.Errorw("failed to get unsent recipients", "error", err)
		return errs.Wrap(err)
	}
	if len(remaining) == 0 {
		return errs.Wrap(errs.ErrCampaignNothingToSend)
	}
	// keep the original intended order so the earliest planned recipients still go
	// first in the new window
	sort.SliceStable(remaining, func(i, j int) bool {
		a, aErr := remaining[i].SendAt.Get()
		b, bErr := remaining[j].SendAt.Get()
		if aErr != nil {
			return false
		}
		if bErr != nil {
			return true
		}
		return a.Before(b)
	})
	var times []time.Time
	if useConstraints {
		slots, err := model.DailySlots(
			startAt,
			endAt,
			req.ConstraintWeekDays.MustGet().AsSlice(),
			req.ConstraintStartTime.MustGet(),
			req.ConstraintEndTime.MustGet(),
			req.DailySlotTimeZone(),
		)
		if err != nil {
			return errs.Wrap(err)
		}
		times = constrainedSendTimes(len(remaining), startAt, endAt, slots, jitterMin, jitterMax)
	} else {
		times = spreadSendTimes(len(remaining), startAt, endAt, jitterMin, jitterMax)
	}
	// reschedule every remaining recipient in one transaction before clearing the
	// paused flag, so a failure leaves the campaign paused and safe to retry rather
	// than half resumed and sending, and a large campaign is one commit not one
	// fsync per row.
	items := make([]repository.RecipientSendAt, 0, len(remaining))
	for i, cr := range remaining {
		crID := cr.ID.MustGet()
		items = append(items, repository.RecipientSendAt{ID: &crID, SendAt: times[i]})
	}
	if err := c.CampaignRecipientRepository.SetSendAtBatch(ctx, items); err != nil {
		c.Logger.Errorw("failed to reschedule recipients on resume", "error", err, "campaignID", id.String())
		return errs.Wrap(err)
	}
	if err := c.CampaignRepository.ClearPausedByID(ctx, id); err != nil {
		c.Logger.Errorw("failed to clear paused state on resume", "error", err)
		return errs.Wrap(err)
	}
	if err := c.saveCampaignEvent(ctx, id, data.EVENT_CAMPAIGN_RESUMED, "Sending resumed"); err != nil {
		c.Logger.Errorw("failed to save campaign resumed event", "error", err)
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// spreadSendTimes returns count send times spread evenly between startAt and
// endAt with jitter applied, clamped to the window. It mirrors the even
// distribution branch of schedule(), but resume reschedules recipients that
// already exist, so the time computation is kept separate from the row writing.
func spreadSendTimes(count int, startAt, endAt time.Time, jitterMin, jitterMax int) []time.Time {
	times := make([]time.Time, count)
	if count <= 0 {
		return times
	}
	if count == 1 {
		times[0] = applyJitter(startAt, jitterMin, jitterMax, startAt, endAt)
		return times
	}
	duration := endAt.Sub(startAt)
	interval := time.Duration(duration.Nanoseconds() / int64(count-1))
	for i := 0; i < count; i++ {
		baseTime := startAt.Add(time.Duration(i) * interval)
		times[i] = applyJitter(baseTime, jitterMin, jitterMax, startAt, endAt)
	}
	return times
}

// constrainedSendTimes returns count send times for the Daily Slots schedule:
// recipients are placed only on the selected week days and inside the daily time
// window, spread evenly across the total available minutes with jitter. It
// mirrors the constraint branch of schedule(), kept separate so resume can
// recompute times for recipients that already exist. A degenerate window (no
// matching day, or an empty daily slot) falls back to an even spread so it can
// never divide by zero or loop forever. The first day's slots are clamped to
// startAt so nothing lands before the chosen start.
func constrainedSendTimes(
	count int,
	startAt, endAt time.Time,
	slots []model.DailySlot,
	jitterMin, jitterMax int,
) []time.Time {
	times := make([]time.Time, 0, count)
	if count <= 0 {
		return times
	}
	// total sendable minutes across the delivery days in the range
	campaignDuration := time.Duration(0)
	for _, slot := range slots {
		campaignDuration += slot.End.Sub(slot.Start)
	}
	if campaignDuration <= 0 {
		return spreadSendTimes(count, startAt, endAt, jitterMin, jitterMax)
	}
	interval := time.Minute
	if count > 1 {
		interval = time.Duration(campaignDuration.Nanoseconds() / int64(count-1))
	}
	if interval <= 0 {
		interval = time.Minute
	}
	for _, slot := range slots {
		if len(times) >= count {
			break
		}
		// clamp the day to the resume window so nothing lands before the start or
		// after the end, which the close and anonymize checks rely on
		dayEnd := slot.End
		if dayEnd.After(endAt) {
			dayEnd = endAt
		}
		lower := slot.Start
		if lower.Before(startAt) {
			lower = startAt
		}
		if dayEnd.Before(lower) {
			continue
		}
		for cur := lower; !cur.After(dayEnd) && len(times) < count; cur = cur.Add(interval) {
			times = append(times, applyJitter(cur, jitterMin, jitterMax, lower, dayEnd))
		}
	}
	// if the window could not fit everyone (rare, e.g. an API caller passes a mid
	// day start that shortens the first day), put the rest on the last valid slot so
	// they still land inside a daily window rather than at end of day
	last := endAt
	if len(times) > 0 {
		last = times[len(times)-1]
	}
	for len(times) < count {
		times = append(times, last)
	}
	return times
}

// saveCampaignEvent records a campaign level timeline event with a short reason.
// Used for lifecycle actions such as pause and resume. It does not fire webhooks
// or change the most notable event, those are reserved for risk events.
func (c *Campaign) saveCampaignEvent(
	ctx context.Context,
	campaignID *uuid.UUID,
	eventName string,
	reason string,
) error {
	eventID := cache.EventIDByName[eventName]
	if eventID == nil {
		return fmt.Errorf("unknown event %q", eventName)
	}
	id := uuid.New()
	r, err := vo.NewOptionalString1MB(reason)
	if err != nil {
		return errs.Wrap(err)
	}
	campaignEvent := &model.CampaignEvent{
		ID:          &id,
		CampaignID:  campaignID,
		RecipientID: nil,
		IP:          vo.NewOptionalString64Must(""),
		UserAgent:   vo.NewOptionalString255Must(""),
		EventID:     eventID,
		Data:        r,
		Metadata:    vo.NewEmptyOptionalString1MB(),
	}
	if err := c.CampaignRepository.SaveEvent(ctx, campaignEvent); err != nil {
		return fmt.Errorf("failed to save event: %s", err)
	}
	return nil
}

func (c *Campaign) CloseCampaignByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("Campaign.CloseCampaignByID", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.Wrap(errs.ErrAuthorizationFailed)
	}
	// get the campaign
	campaign, err := c.CampaignRepository.GetByID(
		ctx,
		id,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id: %s", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	err = c.closeCampaign(ctx, session, id, campaign, "Manually closed")
	if err != nil {
		c.Logger.Errorw("failed to close campaign by id", "error", err)
		return errs.Wrap(err)
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// closeUnschedulable closes a late scheduled campaign that can not be
// scheduled because a language can not be sent. An anonymous campaign gets a
// reason without the language and template names.
func (c *Campaign) closeUnschedulable(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	campaign *model.Campaign,
	cause languageContentError,
) {
	reason := "Campaign could not be scheduled: a language of the template can not be sent"
	if !campaignAnonymous(campaign) {
		reason = "Campaign could not be scheduled: " + cause.reason
	}
	if err := alreadyClosedIsDone(c.closeCampaign(ctx, session, id, campaign, reason)); err != nil {
		c.Logger.Errorw("failed to close campaign that could not be scheduled", "campaignID", id.String(), "error", err)
	}
}

// alreadyClosedIsDone returns nil for a close that another call made first.
// A sender that closes with a model read before that close has nothing left
// to do, the campaign is closed.
func alreadyClosedIsDone(err error) error {
	if errors.Is(err, errs.ErrCampaignAlreadyClosed) {
		return nil
	}
	return err
}

// closeCampaign closes a campaign
func (c *Campaign) closeCampaign(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	campaign *model.Campaign,
	reason string,
) error {
	if campaign == nil {
		return errs.NewCustomError(errors.New("campaign is nil"))
	}
	c.Logger.Debugw("closing campaign with id", "id", id.String())
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		return errs.ErrAuthorizationFailed
	}
	// find all recipients that are not sent and cancel them for this campaign
	campaignRecipients, err := c.CampaignRecipientRepository.GetUnsendRecipients(
		ctx,
		id,
		repository.NO_LIMIT,
		&repository.CampaignRecipientOption{},
	)
	c.Logger.Debugw("found unsent recipients to cancel for campaign", "count", len(campaignRecipients), "campaignID", id.String())
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		c.Logger.Errorw("failed to get unsent recipients", "error", err)
		return errs.Wrap(err)
	}
	campaignRecipientUUIDs := []*uuid.UUID{}
	for _, cr := range campaignRecipients {
		// a send of a program the sender took may have gone out before
		// sent_at was written, so it keeps its row as it is
		if campaign.IsProgramManaged() && cr.LastAttemptAt.IsSpecified() && !cr.LastAttemptAt.IsNull() {
			continue
		}
		campaignRecipientID := cr.ID.MustGet()
		campaignRecipientUUIDs = append(campaignRecipientUUIDs, &campaignRecipientID)
	}
	err = c.CampaignRecipientRepository.CancelNotStarted(ctx, campaignRecipientUUIDs)
	if err != nil {
		c.Logger.Errorw("failed to cancel recipients", "error", err)
		return errs.Wrap(err)
	}
	err = campaign.Closed()
	if go_errors.Is(err, errs.ErrCampaignAlreadyClosed) {
		c.Logger.Debugw("campaign already closed", "error", err)
		return errs.Wrap(err)
	}
	if err != nil {
		c.Logger.Errorw("failed to close campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// only the close time is written, the campaign may have been loaded before
	// other changes such as a template delete
	err = c.CampaignRepository.SetClosedAtByID(ctx, id, campaign.ClosedAt.MustGet())
	if go_errors.Is(err, errs.ErrCampaignAlreadyClosed) {
		// another close won, it writes the close event and the stats
		c.Logger.Debugw("campaign closed by another call", "campaignID", id.String())
		return errs.Wrap(err)
	}
	if err != nil {
		c.Logger.Errorw("failed to close campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// the remote browser sessions are ended after the close time is stored,
	// a session that starts from here on sees the campaign as closed
	if c.RemoteBrowserService != nil {
		c.RemoteBrowserService.TerminateByCampaignID(*id)
	}
	// a victim still in a proxy session writes nothing more into the campaign
	c.clearProxySessions(id)
	// the people of a running program whose sends were cancelled are planned
	// again once the campaign is closed, the next send of the step then goes
	// to a new campaign, so no template is lost to them
	if campaign.IsProgramManaged() && c.ProgramService != nil {
		c.ProgramService.replanCancelledCampaignSends(ctx, campaign, campaignRecipients)
	}
	// a closed campaign is never left paused. clearing it keeps the state clean so
	// pause and resume only ever apply to a campaign that is still open.
	if err := c.CampaignRepository.ClearPausedByID(ctx, id); err != nil {
		c.Logger.Errorw("failed to clear paused state on close", "error", err)
		return errs.Wrap(err)
	}
	err = c.saveEventCampaignClose(
		ctx,
		id,
		reason,
	)
	if err != nil {
		c.Logger.Errorw("failed to save event about closing campaign", "error", err)
	}
	err = c.setMostNotableCampaignEvent(
		ctx,
		campaign,
		data.EVENT_CAMPAIGN_CLOSED,
	)
	if err != nil {
		// err is logged in method call
		return errs.Wrap(err)
	}

	// Generate campaign statistics when closing (skip test campaigns and the
	// hidden campaigns of a program, which report through the program)
	if !campaign.IsTest.MustGet() && !campaign.IsProgramManaged() {
		c.Logger.Debugf("generating campaign statistics", "campaignID", id.String())
		err = c.GenerateCampaignStats(ctx, session, id)
		if err != nil {
			c.Logger.Errorw("failed to generate campaign statistics", "error", err, "campaignID", id.String())
			// Don't fail the close operation if stats generation fails
		} else {
			c.Logger.Debugf("successfully generated campaign statistics", "campaignID", id.String())
		}
	} else {
		c.Logger.Debugf("skipping stats generation for test campaign", "campaignID", id.String())
	}

	// delete all microsoft device codes for this campaign, the important data is already
	// saved in the campaign events
	if c.MicrosoftDeviceCodeRepository != nil {
		if err := c.MicrosoftDeviceCodeRepository.DeleteByCampaignID(ctx, id); err != nil {
			c.Logger.Errorw("failed to delete microsoft device codes for campaign", "error", err, "campaignID", id.String())
			// non-fatal, continue
		}
	}

	// an anonymous campaign severs its recipient relation at close so no identity is
	// retained after it ends. best effort here; the anonymize sweep (GetReadyToAnonymize)
	// is the fallback that retries if this fails. skip if already anonymized, e.g. when
	// AnonymizeByID drove this close.
	if campaignAnonymous(campaign) {
		alreadyAnonymized := campaign.AnonymizedAt.IsSpecified() && !campaign.AnonymizedAt.IsNull()
		if !alreadyAnonymized {
			if err := c.anonymizeCampaignRecipients(ctx, id); err != nil {
				c.Logger.Errorw("failed to anonymize recipients at close, sweep will retry", "error", err, "campaignID", id.String())
			}
		}
	}

	// automatic report delivery when the company has opted in. a test campaign
	// is not sent, SendCampaignReport records the skip in the delivery log.
	// rendering the PDF and sending mail can take seconds, so it runs in the
	// background with its own context to avoid blocking the close path and the
	// sender loop. failures are logged and a panic is recovered so it can never
	// crash the process. a program's hidden campaigns get no report of their own.
	if !campaign.IsProgramManaged() {
		go c.sendCloseReport(session, *id, false)
	}

	return nil
}

// closeReportBrowserWait is how long the automatic report of a closed campaign
// waits for a report browser before it gives up
var closeReportBrowserWait = 30 * time.Minute

// closeReportRetryAfter is how long a close report that found no report
// browser waits before its one more try
var closeReportRetryAfter = time.Hour

// closeReportMaxRetries is the most close reports that wait to try again at
// once. A report past it is dropped at once.
const closeReportMaxRetries = 50

// closeReportReserve reserves a report browser for a close report
var closeReportReserve = remotebrowser.ReserveOneSession

// closeReportNeedsBrowser reports whether the automatic report of a closed
// campaign will be built, see closeReportReady
var closeReportNeedsBrowser = (*Campaign).closeReportReady

// closeReportReady reports whether the automatic report of a closed campaign
// will be built: the campaign is not a test, PDF reports are on, and the
// company of the campaign has report delivery on with send on close and a
// complete config, as SendCampaignReport checks. A read that fails reports
// true, so the report call handles it.
func (c *Campaign) closeReportReady(campaignID uuid.UUID) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	opt, _ := c.OptionService.GetOptionWithoutAuth(ctx, data.OptionKeyReportPDFEnabled)
	if opt == nil || opt.Value.String() != "true" {
		return false
	}
	campaign, err := c.CampaignRepository.GetByID(ctx, &campaignID, &repository.CampaignOption{})
	if err != nil {
		return true
	}
	if isTest, err := campaign.IsTest.Get(); err == nil && isTest {
		return false
	}
	var companyID *uuid.UUID
	if cid, err := campaign.CompanyID.Get(); err == nil {
		companyID = &cid
	}
	companyConfig, err := c.CompanyReportConfigRepository.GetByCompanyID(ctx, companyID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false
	}
	if err != nil {
		return true
	}
	if !companyConfig.Enabled || !companyConfig.SendOnFinish {
		return false
	}
	globalConfig, err := c.CompanyReportConfigRepository.GetByCompanyID(ctx, nil)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return true
	}
	if err != nil {
		globalConfig = nil
	}
	return resolveEffectiveReportConfig(companyConfig, globalConfig).Validate() == nil
}

// closeReportState is the state of the automatic close reports
type closeReportState struct {
	// retries counts the reports that wait to try again or try again now
	retries atomic.Int32
	// audit holds back repeated drop events
	audit     *auditThrottle
	auditOnce sync.Once
}

// sendCloseReport sends the automatic report of a closed campaign. It waits
// in line for a report browser first, so a busy browser queues the report
// instead of using up its time limit. The wait is bounded so a stuck browser
// can not pile up waiting reports. A report that finds no browser tries once
// more after closeReportRetryAfter, while fewer than closeReportMaxRetries
// wait, and is otherwise dropped, see dropCloseReport. The slot is given back
// once the report browser closes, before the email is sent. A panic is
// recovered so it can never crash the process.
func (c *Campaign) sendCloseReport(session *model.Session, campaignID uuid.UUID, retry bool) {
	defer func() {
		if r := recover(); r != nil {
			c.Logger.Errorw("recovered from panic during automatic report delivery", "panic", r, "campaignID", campaignID.String())
		}
	}()
	// a campaign whose company has no complete report delivery set up for a
	// close needs no report browser. The report call still runs, so it skips
	// or logs the incomplete config as it does for any close, without waiting
	// for a browser held by others
	if !closeReportNeedsBrowser(c, campaignID) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := c.SendCampaignReport(ctx, session, &campaignID, false); err != nil {
			c.Logger.Errorw("failed to send automatic campaign report", "error", err, "campaignID", campaignID.String())
		}
		return
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), closeReportBrowserWait)
	defer cancelWait()
	slotCtx, releaseSlot, err := closeReportReserve(waitCtx)
	if err != nil {
		if !retry {
			if c.closeReports.retries.Add(1) <= closeReportMaxRetries {
				c.Logger.Warnw("no report browser for the automatic report, trying again later",
					"error", err, "wait", closeReportBrowserWait.String(), "retryAfter", closeReportRetryAfter.String(),
					"campaignID", campaignID.String())
				time.AfterFunc(closeReportRetryAfter, func() {
					defer c.closeReports.retries.Add(-1)
					c.sendCloseReport(session, campaignID, true)
				})
				return
			}
			c.closeReports.retries.Add(-1)
		}
		c.dropCloseReport(campaignID, err)
		return
	}
	defer releaseSlot()
	// the render time limit starts now and does not end with the wait
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(slotCtx), 5*time.Minute)
	defer cancel()
	if err := c.SendCampaignReport(bgCtx, session, &campaignID, false); err != nil {
		c.Logger.Errorw("failed to send automatic campaign report", "error", err, "campaignID", campaignID.String())
	}
}

// dropCloseReport logs and audits an automatic close report that is not sent
// as no report browser was free. The audit event names the system as the
// actor and is written at most once per closeReportDropAuditEvery, with how
// many were held back in between.
func (c *Campaign) dropCloseReport(campaignID uuid.UUID, err error) {
	c.Logger.Errorw("gave up waiting for the report browser, the automatic report is not sent",
		"error", err, "wait", closeReportBrowserWait.String(), "campaignID", campaignID.String())
	st := &c.closeReports
	st.auditOnce.Do(func() {
		if st.audit == nil {
			st.audit = newAuditThrottle(closeReportDropAuditEvery)
		}
	})
	write, suppressed, _ := st.audit.allow("closeReport", "")
	if !write {
		return
	}
	ae := NewAuditEvent("Campaign.SendCloseReport", nil)
	ae.system = true
	ae.Details["actor"] = "system"
	ae.Details["campaignId"] = campaignID.String()
	ae.Details["reason"] = "no report browser was free"
	if suppressed > 0 {
		ae.Details["suppressed"] = suppressed
	}
	c.AuditLogFailed(ae, err)
}

// closeReportDropAuditEvery is how often a dropped close report is written to
// the audit log
const closeReportDropAuditEvery = time.Hour

// GetCampaignEmailBody returns the rendered email for a self managed campaign recipient
func (c *Campaign) GetCampaignEmailBody(
	ctx context.Context,
	session *model.Session,
	campaignRecipientID *uuid.UUID,
) (string, error) {
	ae := NewAuditEvent("Campaign.GetCampaignEmailBody", session)
	ae.Details["campaignRecipientId"] = campaignRecipientID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return "", errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return "", errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaignRecipient(ctx, campaignRecipientID); err != nil {
		return "", err
	}
	// check recipient is in a active campaign
	campaignRecipient, err := c.CampaignRecipientRepository.GetByID(
		ctx,
		campaignRecipientID,
		&repository.CampaignRecipientOption{
			WithRecipient: true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign recipient by id", "error", err)
		return "", errs.Wrap(err)
	}
	if campaignRecipient.RecipientID.IsNull() {
		return "", errs.NewCustomError(
			errors.New("recipient is anonymized"),
		)
	}
	campaignID := campaignRecipient.CampaignID.MustGet()
	campaign, err := c.CampaignRepository.GetByID(
		ctx,
		&campaignID,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return "", errs.Wrap(err)
	}
	// the email shows which template and language the person got
	if hidden, err := c.recipientContentHidden(ctx, campaign); err != nil || hidden {
		if err != nil {
			c.Logger.Errorw("failed to check campaign template and language use", "error", err)
			return "", errs.Wrap(err)
		}
		return "", errRecipientContentHidden
	}
	templateID, err := campaignRecipient.EffectiveTemplateID(campaign)
	if err != nil {
		c.Logger.Errorw("failed to get template from campaign, has no template", "error", err)
		return "", errs.Wrap(err)
	}
	// the email of the recipient's stamped language
	cTemplate, err := c.CampaignTemplateService.GetByIDForLanguage(
		ctx,
		session,
		&templateID,
		campaignRecipient.StampedLanguage(),
		&repository.CampaignTemplateOption{
			WithIdentifier:         true,
			WithBeforeLandingProxy: true,
			WithLandingProxy:       true,
		},
	)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", errs.NewValidationError(
			errors.New("the recipient's campaign template no longer exists"),
		)
	}
	if errors.Is(err, repository.ErrTemplateLanguageUnavailable) {
		return "", errs.NewValidationError(
			errors.New("the recipient's language is no longer usable in the campaign template"),
		)
	}
	if err != nil {
		c.Logger.Errorw("failed to get campaign template", "error", err)
		return "", errs.Wrap(err)
	}
	emailID, err := cTemplate.EmailID.Get()
	if err != nil {
		c.Logger.Infow("failed email from template - template ID", "templateID", templateID)
		return "", errs.NewValidationError(
			errors.New("Campaign template has no email"),
		)
	}
	// get the email
	// get campaign's company context for attachment filtering
	var campaignCompanyID *uuid.UUID
	if campaign.CompanyID.IsSpecified() && !campaign.CompanyID.IsNull() {
		companyID := campaign.CompanyID.MustGet()
		campaignCompanyID = &companyID
	}

	email, err := c.MailService.GetByID(
		ctx,
		session,
		&emailID,
		campaignCompanyID,
	)
	if err != nil {
		c.Logger.Errorw("failed to get message by id", "error", err)
		return "", errs.Wrap(err)
	}
	urlIdentifier := cTemplate.URLIdentifier
	if urlIdentifier == nil {
		return "", errors.New("url identifier is nil")
	}

	// get template domain for assets and tracking pixel
	domainID, err := cTemplate.DomainID.Get()
	if err != nil {
		c.Logger.Infow("failed domain from template - template ID", "templateID", templateID)
		return "", errs.NewValidationError(
			errors.New("Campaign template has no domain"),
		)
	}
	domain, err := c.DomainService.GetByID(
		ctx,
		session,
		&domainID,
		&repository.DomainOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get domain by id", "error", err)
		return "", errs.Wrap(err)
	}
	urlPath := cTemplate.URLPath.MustGet().String()

	// generate custom campaign URL if first page is MITM
	customCampaignURL, err := c.lureURLByCampaignRecipientID(ctx, session, campaignRecipientID, false)
	if err != nil {
		c.Logger.Errorw("failed to get campaign url", "error", err)
		return "", errs.Wrap(err)
	}

	// no audit on read
	return c.TemplateService.CreateMailBodyWithCustomURL(
		ctx,
		urlIdentifier.Name.MustGet(),
		urlPath,
		domain,
		campaignRecipient,
		email,
		nil, // no api sender for preview
		customCampaignURL,
		campaignCompanyID,
	)
}

// GetLandingPageURLByCampaignRecipientID returns the landing page URL of a
// campaign recipient for a client request
func (c *Campaign) GetLandingPageURLByCampaignRecipientID(
	ctx context.Context,
	session *model.Session,
	campaignRecipientID *uuid.UUID,
) (string, error) {
	// the permission is checked before the recipient is read, so the answer
	// does not tell whether a recipient exists
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return "", errs.Wrap(err)
	}
	if !isAuthorized {
		ae := NewAuditEvent("Campaign.GetLandingPageURLByCampaignRecipientID", session)
		ae.Details["campaignRecipientId"] = campaignRecipientID.String()
		c.AuditLogNotAuthorized(ae)
		return "", errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaignRecipient(ctx, campaignRecipientID); err != nil {
		return "", err
	}
	return c.lureURLByCampaignRecipientID(ctx, session, campaignRecipientID, true)
}

// rejectProgramCampaign returns not found for a campaign a program owns
func (c *Campaign) rejectProgramCampaign(ctx context.Context, campaignID *uuid.UUID) error {
	campaign, err := c.CampaignRepository.GetByID(ctx, campaignID, &repository.CampaignOption{})
	if err != nil {
		return errs.Wrap(err)
	}
	if campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	return nil
}

// rejectProgramCampaignRecipient returns not found for a recipient of a
// campaign a program owns
func (c *Campaign) rejectProgramCampaignRecipient(ctx context.Context, campaignRecipientID *uuid.UUID) error {
	cr, err := c.CampaignRecipientRepository.GetByID(ctx, campaignRecipientID, &repository.CampaignRecipientOption{
		WithCampaign: true,
	})
	if err != nil {
		return errs.Wrap(err)
	}
	if cr.Campaign != nil && cr.Campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	return nil
}

// lureURLByCampaignRecipientID generates the lure URL for a campaign recipient.
// With checkHidden set it refuses when the URL would show an admin which template
// a person got on an anonymous campaign. Sending passes false, as the URL goes
// only into the email.
func (c *Campaign) lureURLByCampaignRecipientID(
	ctx context.Context,
	session *model.Session,
	campaignRecipientID *uuid.UUID,
	checkHidden bool,
) (string, error) {
	ae := NewAuditEvent("Campaign.GetLandingPageURLByCampaignRecipientID", session)
	ae.Details["campaignRecipientId"] = campaignRecipientID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return "", errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return "", errs.ErrAuthorizationFailed
	}
	campaignRecipient, err := c.CampaignRecipientRepository.GetByID(
		ctx,
		campaignRecipientID,
		&repository.CampaignRecipientOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign recipient by id", "error", err)
		return "", errs.Wrap(err)
	}
	campaignID := campaignRecipient.CampaignID.MustGet()
	campaign, err := c.CampaignRepository.GetByID(
		ctx,
		&campaignID,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return "", errs.Wrap(err)
	}
	if checkHidden {
		if hidden, err := c.recipientTemplateHidden(ctx, campaign); err != nil || hidden {
			if err != nil {
				c.Logger.Errorw("failed to check campaign template use", "error", err)
				return "", errs.Wrap(err)
			}
			return "", errRecipientTemplateHidden
		}
	}
	templateID, err := campaignRecipient.EffectiveTemplateID(campaign)
	if err != nil {
		c.Logger.Errorw("failed to get campaign template, campaign has no template", "error", err)
		return "", errs.Wrap(err)
	}
	cTemplate, err := c.CampaignTemplateService.GetByID(
		ctx,
		session,
		&templateID,
		&repository.CampaignTemplateOption{
			WithIdentifier:         true,
			WithBeforeLandingProxy: true,
			WithLandingProxy:       true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign template", "error", err)
		return "", errs.Wrap(err)
	}
	return c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
}

// landingPageURL builds the lure URL for a campaign recipient from its template.
// The template must be loaded with its identifier and proxies.
func (c *Campaign) landingPageURL(
	ctx context.Context,
	session *model.Session,
	cTemplate *model.CampaignTemplate,
	campaignRecipient *model.CampaignRecipient,
) (string, error) {
	templateID, _ := cTemplate.ID.Get()
	// determine if we should use mitm domain for first page
	var baseURL string
	var urlPath string
	idIdentifier := cTemplate.URLIdentifier.Name.MustGet()

	// check if first page is a mitm proxy
	firstPageProxy := c.getFirstPageProxy(cTemplate)
	if firstPageProxy != nil {
		// get the phishing domain for this proxy
		phishingDomain, err := c.getPhishingDomainForProxy(ctx, firstPageProxy)
		if err != nil {
			c.Logger.Errorw("failed to get phishing domain for first page proxy", "error", err)
			// fallback to template domain
			firstPageProxy = nil
		} else {
			// use phishing domain directly
			baseURL = "https://" + phishingDomain
			// use template url path if set, otherwise root, the real start url path is an
			// internal proxy detail and must never appear in a lure url sent to a victim
			if templateURLPath, err := cTemplate.URLPath.Get(); err == nil && templateURLPath.String() != "" {
				urlPath = templateURLPath.String()
			} else {
				urlPath = "/"
			}
		}
	}

	if firstPageProxy == nil {
		// use template domain (current behavior)
		domainID, err := cTemplate.DomainID.Get()
		if err != nil {
			c.Logger.Infow("failed email from template - template ID", "templateID", templateID)
			return "", errs.NewValidationError(
				errors.New("Campaign template has no email"),
			)
		}
		domain, err := c.DomainService.GetByID(
			ctx,
			session,
			&domainID,
			&repository.DomainOption{},
		)
		if err != nil {
			c.Logger.Errorw("failed to get domain by id", err)
			return "", errs.Wrap(err)
		}
		urlPath = cTemplate.URLPath.MustGet().String()
		baseURL = "https://" + domain.Name.MustGet().String()
	}

	// build final url
	// no audit on read
	// the lure code is read again, so a code set or released after this row was
	// loaded, such as during a long send batch, is the one used
	if rid, err := campaignRecipient.ID.Get(); err == nil {
		fresh, err := c.CampaignRecipientRepository.GetByID(ctx, &rid, &repository.CampaignRecipientOption{})
		if err != nil {
			return "", errs.Wrap(err)
		}
		campaignRecipient = fresh
	}
	return BuildLureURL(baseURL, urlPath, idIdentifier, campaignRecipient), nil
}

// BuildLureURL assembles the URL delivered to a recipient.
//
// Holding a code is signal enough for the path form without consulting the
// campaign: a generated code exists only for a path mode campaign, and an
// operator set code is a deliberate request for that exact link. A recipient
// with no code gets the query form carrying the campaign recipient UUID.
func BuildLureURL(
	baseURL string,
	urlPath string,
	urlIdentifier string,
	campaignRecipient *model.CampaignRecipient,
) string {
	if code, err := campaignRecipient.LureCode.Get(); err == nil && code != "" {
		return strings.TrimSuffix(baseURL+urlPath, "/") + "/" + code
	}
	return fmt.Sprintf(
		"%s%s?%s=%s",
		baseURL,
		urlPath,
		urlIdentifier,
		campaignRecipient.ID.MustGet().String(),
	)
}

// getFirstPageProxy returns the proxy for the first page in the campaign flow
// returns nil if the first page is not a proxy
func (c *Campaign) getFirstPageProxy(template *model.CampaignTemplate) *model.Proxy {
	if template.BeforeLandingPageID.IsNull() != true {
		return nil
	}
	if template.BeforeLandingProxyID.IsNull() != true {
		return template.BeforeLandingProxy
	}
	if template.LandingPageID.IsNull() != true {
		return nil
	}
	if template.LandingProxyID.IsNull() != true {
		return template.LandingProxy
	}
	if template.AfterLandingPageID.IsNull() != true {
		return nil
	}
	if template.AfterLandingProxyID.IsNull() != true {
		return template.AfterLandingProxy
	}
	return nil
}

// getPhishingDomainForProxy finds the phishing domain that maps to the proxy's start url
func (c *Campaign) getPhishingDomainForProxy(ctx context.Context, proxy *model.Proxy) (string, error) {
	startURL, err := proxy.StartURL.Get()
	if err != nil {
		return "", fmt.Errorf("failed to get start url from proxy: %w", err)
	}

	proxyConfig, err := proxy.ProxyConfig.Get()
	if err != nil {
		return "", fmt.Errorf("failed to get proxy config: %w", err)
	}

	// parse the proxy configuration to find domain mappings
	var rawConfig map[string]interface{}
	err = yaml.Unmarshal([]byte(proxyConfig.String()), &rawConfig)
	if err != nil {
		return "", fmt.Errorf("failed to parse proxy config yaml: %w", err)
	}

	// parse the start URL to get the target domain
	parsedStartURL, err := url.Parse(startURL.String())
	if err != nil {
		return "", fmt.Errorf("failed to parse start url: %w", err)
	}
	startDomain := parsedStartURL.Host

	// find the phishing domain mapping for the start URL domain
	for originalHost, domainData := range rawConfig {
		if originalHost == "proxy" || originalHost == "global" {
			continue
		}
		if originalHost == startDomain {
			if domainMap, ok := domainData.(map[string]interface{}); ok {
				if to, exists := domainMap["to"]; exists {
					if toStr, ok := to.(string); ok {
						return toStr, nil
					}
				}
			}
		}
	}

	return "", fmt.Errorf("no phishing domain mapping found for start url domain: %s", startDomain)
}

// SetSentAtByCampaignRecipientID sets the sent at time for a recipient
// ErrLureCodeTaken is returned when the code is already claimed by a recipient
// whose code has not been released.
var ErrLureCodeTaken = errors.New("lure code is already in use")

// companyIDsEqual reports whether two optional company references point at the
// same company, treating both unset as the global scope.
func companyIDsEqual(a nullable.Nullable[uuid.UUID], b nullable.Nullable[uuid.UUID]) bool {
	aID, aErr := a.Get()
	bID, bErr := b.Get()
	if aErr != nil && bErr != nil {
		return true
	}
	if aErr != nil || bErr != nil {
		return false
	}
	return aID == bID
}

// LureCodeConflict describes who currently holds a requested code, so the
// operator can decide whether to reclaim it.
type LureCodeConflict struct {
	CampaignID   string `json:"campaignID"`
	CampaignName string `json:"campaignName"`
	IsClosed     bool   `json:"isClosed"`
}

// SetLureCodeByCampaignRecipientID assigns an operator chosen code to a single
// recipient.
//
// A custom code has close to no entropy, so anyone guessing it reaches the
// landing page rendered for that recipient. That is the trade for a link that
// has to be read aloud or typed, and why this is a per recipient action rather
// than a campaign wide setting.
//
// A code held by another recipient fails with a conflict describing the owner.
// Passing reclaim releases that older code first, so anyone still holding the
// old link resolves into this campaign instead.
func (c *Campaign) SetLureCodeByCampaignRecipientID(
	ctx context.Context,
	session *model.Session,
	campaignRecipientID *uuid.UUID,
	code string,
	reclaim bool,
) (_ *LureCodeConflict, err error) {
	ae := NewAuditEvent("Campaign.SetLureCodeByCampaignRecipientID", session)
	defer c.auditDone(ae, &err)
	ae.Details["campaignRecipientId"] = campaignRecipientID.String()
	ae.Details["lureCode"] = code
	ae.Details["reclaim"] = fmt.Sprintf("%t", reclaim)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	if !lure.IsValidCustom(code) {
		return nil, errs.NewValidationError(
			go_errors.Errorf(
				"lure URL must be 1 to %d characters, cannot be . or contain .. and cannot contain spaces or %s",
				lure.MaxCustomLength,
				lure.DisallowedCustomCharacters,
			),
		)
	}
	campaignRecipient, err := c.CampaignRecipientRepository.GetByID(
		ctx,
		campaignRecipientID,
		&repository.CampaignRecipientOption{
			WithCampaign: true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign recipient by id", "error", err)
		return nil, errs.Wrap(err)
	}
	campaign := campaignRecipient.Campaign
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign != nil && campaign.IsProgramManaged() {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	if campaign == nil || !campaign.IsActive() {
		return nil, errs.NewValidationError(errors.New("campaign is closed"))
	}
	if _, err := campaignRecipient.RecipientID.Get(); err != nil {
		return nil, errs.NewValidationError(errors.New("recipient is not available"))
	}

	newCode := lure.NewCustomCode(code)
	// the same code again is a no op rather than a self conflict
	if current, err := campaignRecipient.LureCode.Get(); err == nil && current == newCode.Display {
		c.AuditLogAuthorized(ae)
		return nil, nil
	}

	holder, err := c.CampaignRecipientRepository.GetActiveByLureCode(ctx, newCode.Display)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		c.Logger.Errorw("failed to check lure code owner", "error", err)
		return nil, errs.Wrap(err)
	}
	if holder != nil {
		// a program send keeps its code until the program closes and is only
		// changed through the program. Its conflict is the plain one, with no
		// details, as the holder may belong to another company or to an
		// anonymous program, and its code is never reclaimed here.
		heldByProgram := holder.Campaign != nil && holder.Campaign.IsProgramManaged()
		conflict := &LureCodeConflict{}
		if heldByProgram && !reclaim {
			ae.skip()
			return conflict, ErrLureCodeTaken
		}
		if heldByProgram {
			ae.Details["reason"] = "lure code held by a program send"
			return nil, errs.NewValidationError(errors.New("lure code is in use and can not be reclaimed"))
		}
		if holder.Campaign != nil {
			// codes are unique instance wide, so the holder may belong to another
			// company. naming it would disclose that company's campaign to someone
			// who only guessed a code, so only a shared company gets details.
			if companyIDsEqual(campaign.CompanyID, holder.Campaign.CompanyID) {
				holderCampaignID := holder.Campaign.ID.MustGet()
				conflict.CampaignID = holderCampaignID.String()
				if name, err := holder.Campaign.Name.Get(); err == nil {
					conflict.CampaignName = name.String()
				}
				conflict.IsClosed = !holder.Campaign.IsActive()
			}
		}
		if !reclaim {
			// the user is asked to reclaim, that answer is the audited action
			ae.skip()
			return conflict, ErrLureCodeTaken
		}
		holderID := holder.ID.MustGet()
		if err := c.CampaignRecipientRepository.ReleaseLureCodeByID(ctx, &holderID); err != nil {
			c.Logger.Errorw("failed to release lure code from previous owner", "error", err)
			return nil, errs.Wrap(err)
		}
		ae.Details["reclaimedFromCampaignRecipientId"] = holderID.String()
	}

	if err := c.CampaignRecipientRepository.SetLureCodeByID(
		ctx,
		campaignRecipientID,
		newCode.Display,
	); err != nil {
		c.Logger.Errorw("failed to set lure code", "error", err)
		return nil, errs.Wrap(err)
	}
	c.AuditLogAuthorized(ae)
	return nil, nil
}

func (c *Campaign) SetSentAtByCampaignRecipientID(
	ctx context.Context,
	session *model.Session,
	campaignRecipientID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("Campaign.SetSentAtByCampaignRecipientID", session)
	defer c.auditDone(ae, &err)
	ae.Details["campaignRecipientId"] = campaignRecipientID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// get campaignRecipient
	campaignRecipient, err := c.CampaignRecipientRepository.GetByID(
		ctx,
		campaignRecipientID,
		&repository.CampaignRecipientOption{
			WithCampaign: true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign recipient by id", "error", err)
		return errs.Wrap(err)
	}
	campaign := campaignRecipient.Campaign
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign != nil && campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	// check if the campaign recipient is in a active campaign
	if !campaign.IsActive() {
		c.Logger.Debugw("failed to cancel campaign recipient by id: campaign is inactive",
			"campaignID", campaign.ID.MustGet().String(),
		)
		return errors.New("campaign is inactive")
	}

	if !campaignRecipient.CancelledAt.IsNull() &&
		campaignRecipient.CancelledAt.MustGet().Before(time.Now()) {
		c.Logger.Debugw("failed to cancel campaign recipient by id: already cancelled",
			"campaignrecipientID", campaignRecipientID.String(),
		)
		return errors.New("campaign recipient already cancelled")
	}
	sentAt := time.Now()
	campaignRecipient.SentAt = nullable.NewNullableWithValue(sentAt)
	err = c.CampaignRecipientRepository.SetSentAtByID(ctx, campaignRecipientID, sentAt)
	if err != nil {
		c.Logger.Errorw("wailed to cancel campaign recipient by recipient id", "error", err)
		return errs.Wrap(err)
	}
	// create an event for the sent email
	id := uuid.New()
	campaignID := campaignRecipient.CampaignID.MustGet()
	recipientID := campaignRecipient.RecipientID.MustGet()

	details := vo.NewOptionalString1MBMust("manually set as sent")
	campaignEvent := &model.CampaignEvent{
		ID:          &id,
		CampaignID:  &campaignID,
		RecipientID: &recipientID,
		IP:          vo.NewOptionalString64Must(""),
		UserAgent:   vo.NewOptionalString255Must(""),
		EventID:     cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT],
		Data:        details,
		Metadata:    vo.NewEmptyOptionalString1MB(),
	}
	anonymizeEventForRecipient(campaignAnonymous(campaign), campaignRecipient, campaignEvent)

	err = c.CampaignRepository.SaveEvent(ctx, campaignEvent)
	if err != nil {
		return errs.Wrap(err)
	}
	c.AuditLogAuthorized(ae)
	// handle webhooks
	err = c.HandleWebhooks(
		ctx,
		&campaignID,
		&recipientID,
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT,
		nil,
	)
	if err != nil {
		return errs.Wrap(err)
	}
	return nil
}

// HandleWebhooks handles multiple webhooks for a campaign event
// webhookLimiter caps the scripts and webhooks of one kind of event of one
// recipient of one campaign
var webhookLimiter = repository.NewEventLimiter()

func (c *Campaign) HandleWebhooks(
	ctx context.Context,
	campaignID *uuid.UUID,
	recipientID *uuid.UUID,
	eventName string,
	capturedData map[string]interface{},
) error {
	// the same cap as for saved events: a flood of one kind of event of one
	// recipient stops running scripts and calling webhooks
	if key := repository.EventLimitKey(campaignID, recipientID, eventName); key != "" && !webhookLimiter.Allow(key) {
		return nil
	}
	// run scripts from the same seam so every event that fires a webhook can
	// also run a script. Skipped when this call originates from a script
	// write back, which breaks the emitEvent recursion. Script failures never
	// fail the webhook path.
	if !isScriptOrigin(ctx) {
		if err := c.handleScripts(ctx, campaignID, recipientID, eventName, capturedData); err != nil {
			c.Logger.Errorw("failed to handle scripts", "error", err)
		}
	}

	// get campaign webhooks from junction table
	webhooks, err := c.CampaignRepository.GetCampaignWebhooks(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to get campaign webhooks", "error", err)
		return errs.Wrap(err)
	}

	// if no webhooks in new format, check for old single webhook (backward compatibility)
	if len(webhooks) == 0 {
		campaign, err := c.CampaignRepository.GetByID(ctx, campaignID, &repository.CampaignOption{})
		if err != nil {
			return errs.Wrap(err)
		}
		// check if old webhook_id is set
		if campaign.WebhookID.IsSpecified() && !campaign.WebhookID.IsNull() {
			webhookID := campaign.WebhookID.MustGet()
			// use old webhook fields for backward compatibility
			webhookIncludeData := model.WebhookDataLevelFull
			if level, err := campaign.WebhookIncludeData.Get(); err == nil {
				webhookIncludeData = level
			}
			webhookEvents := 0
			if events, err := campaign.WebhookEvents.Get(); err == nil {
				webhookEvents = events
			}
			webhooks = []*model.CampaignWebhook{{
				WebhookID:          nullable.NewNullableWithValue(webhookID),
				WebhookIncludeData: nullable.NewNullableWithValue(webhookIncludeData),
				WebhookEvents:      nullable.NewNullableWithValue(webhookEvents),
			}}
		}
	}

	if len(webhooks) == 0 {
		return nil
	}

	// get campaign name once for all webhooks, a program send is named after
	// its program and never by its hidden campaign name
	displayName, err := c.CampaignRepository.GetDisplayNameByID(ctx, campaignID)
	if err != nil {
		return errs.Wrap(err)
	}
	campaignName := displayName.Name
	programID := ""
	if displayName.ProgramID != nil {
		programID = displayName.ProgramID.String()
	}

	// an anonymous campaign must never send identity or captured data off box, so
	// the effective webhook level is capped and email and data are withheld
	// regardless of each webhook's configured level.
	isAnon, err := c.CampaignRepository.IsAnonymousByID(ctx, campaignID)
	if err != nil {
		return errs.Wrap(err)
	}

	// an anonymous campaign must not push per recipient events to a webhook: even
	// without identity, one delivery per recipient action at its exact instant
	// reinstates the timing the recipient view deliberately coarsens, which in a
	// small campaign can single out who acted. campaign level events (recipientID
	// nil, e.g. campaign closed) still fire.
	if isAnon && recipientID != nil {
		return nil
	}

	// get email once for all webhooks
	var email *vo.Email
	if recipientID != nil && !isAnon {
		email, err = c.RecipientRepository.GetEmailByID(ctx, recipientID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return errs.Wrap(err)
		}
	}

	// batch-fetch all webhook details in one query to avoid N+1 db calls
	webhookIDs := make([]*uuid.UUID, 0, len(webhooks))
	for _, wc := range webhooks {
		id := wc.WebhookID.MustGet()
		webhookIDs = append(webhookIDs, &id)
	}
	webhookDetails, err := c.WebhookRepository.GetByIDs(ctx, webhookIDs)
	if err != nil {
		c.Logger.Errorw("failed to batch-fetch webhook details", "error", err)
		return errs.Wrap(err)
	}
	// index fetched webhooks by id for O(1) lookup inside the loop
	webhookByID := make(map[string]*model.Webhook, len(webhookDetails))
	for _, wd := range webhookDetails {
		webhookByID[wd.ID.MustGet().String()] = wd
	}

	// send to each configured webhook
	for _, webhookConfig := range webhooks {
		webhookID := webhookConfig.WebhookID.MustGet()
		webhookEvents := webhookConfig.GetWebhookEventsOrDefault()
		dataLevel := webhookConfig.GetWebhookIncludeDataOrDefault()
		// cap the level for an anonymous campaign: basic still names the campaign
		// but carries no email and no captured data; full would leak both.
		if isAnon && dataLevel == model.WebhookDataLevelFull {
			dataLevel = model.WebhookDataLevelBasic
		}

		// check if this event should trigger this webhook
		if !model.IsWebhookEventEnabled(webhookEvents, eventName) {
			continue
		}

		webhook, ok := webhookByID[webhookID.String()]
		if !ok {
			c.Logger.Errorw("webhook not found in batch result", "webhookID", webhookID.String())
			continue
		}

		now := time.Now()
		webhookReq := WebhookRequest{
			Time:  &now,
			Event: eventName,
		}

		// apply data level filters
		switch dataLevel {
		case model.WebhookDataLevelNone:
			// only time and event - no campaign name, no email, no data
		case model.WebhookDataLevelBasic:
			// include campaign name but no email or captured data
			webhookReq.CampaignName = campaignName
			webhookReq.ProgramName = displayName.ProgramName
			webhookReq.ProgramID = programID
		case model.WebhookDataLevelFull:
			// include everything
			webhookReq.CampaignName = campaignName
			webhookReq.ProgramName = displayName.ProgramName
			webhookReq.ProgramID = programID
			webhookReq.Data = capturedData
			if email != nil {
				webhookReq.Email = email.String()
			}
		}

		// use context.Background() so a cancelled request context does not
		// abort the send - the goroutine outlives the originating request
		go func(wh *model.Webhook, req *WebhookRequest) {
			// a panic in a background send must never take down the server
			defer func() {
				if r := recover(); r != nil {
					c.Logger.Errorw("recovered from panic while sending webhook", "panic", r)
				}
			}()
			c.Logger.Debugw("sending webhook", "url", wh.URL.MustGet().String())
			_, err := c.WebhookService.Send(context.Background(), wh, req)
			if err != nil {
				c.Logger.Errorw("failed to send webhook", "error", err)
			}
			c.Logger.Debugw("sending webhook completed", "url", wh.URL.MustGet().String())
		}(webhook, &webhookReq)
	}

	return nil
}

// HandleWebhook handles a single webhook (deprecated - kept for backward compatibility)
func (c *Campaign) HandleWebhook(
	ctx context.Context,
	webhookID *uuid.UUID,
	campaignID *uuid.UUID,
	recipientID *uuid.UUID,
	eventName string,
	capturedData map[string]interface{},
) error {
	// for backward compatibility, delegate to HandleWebhooks
	return c.HandleWebhooks(ctx, campaignID, recipientID, eventName, capturedData)
}

// scriptOriginKey marks a context whose event came from a script
// write back, so HandleWebhooks does not run scripts again for it.
type scriptOriginKey struct{}

func withScriptOrigin(ctx context.Context) context.Context {
	return context.WithValue(ctx, scriptOriginKey{}, true)
}

func isScriptOrigin(ctx context.Context) bool {
	v, _ := ctx.Value(scriptOriginKey{}).(bool)
	return v
}

// handleScripts enqueues scripts subscribed to a campaign event.
// It mirrors the webhook gating: the same event bitmask, the same none/basic/full
// data level, the same anonymization guard (no per recipient dispatch for an
// anonymous campaign, full capped to basic). The payload is filtered here so a
// script never receives more than its configuration and the campaign's anonymity
// allow.
func (c *Campaign) handleScripts(
	ctx context.Context,
	campaignID *uuid.UUID,
	recipientID *uuid.UUID,
	eventName string,
	capturedData map[string]interface{},
) error {
	// feature disabled: no dispatcher wired
	if c.ScriptDispatcher == nil {
		return nil
	}
	scripts, err := c.CampaignRepository.GetCampaignScripts(ctx, campaignID)
	if err != nil {
		return errs.Wrap(err)
	}
	if len(scripts) == 0 {
		return nil
	}

	isAnon, err := c.CampaignRepository.IsAnonymousByID(ctx, campaignID)
	if err != nil {
		return errs.Wrap(err)
	}
	// same privacy rule as webhooks: an anonymous campaign must not push per
	// recipient events, the exact timing can single out who acted. Campaign level
	// events (recipientID nil) still run.
	if isAnon && recipientID != nil {
		return nil
	}

	// a program send is named after its program
	displayName, err := c.CampaignRepository.GetDisplayNameByID(ctx, campaignID)
	if err != nil {
		return errs.Wrap(err)
	}
	campaignName := displayName.Name

	var email string
	if recipientID != nil && !isAnon {
		if e, err := c.RecipientRepository.GetEmailByID(ctx, recipientID); err == nil && e != nil {
			email = e.String()
		}
	}

	// batch fetch the scripts in one query
	scriptIDs := make([]*uuid.UUID, 0, len(scripts))
	for _, ac := range scripts {
		id := ac.ScriptID.MustGet()
		scriptIDs = append(scriptIDs, &id)
	}
	details, err := c.ScriptRepository.GetByIDs(ctx, scriptIDs)
	if err != nil {
		return errs.Wrap(err)
	}
	byID := make(map[string]*model.Script, len(details))
	for _, d := range details {
		byID[d.ID.MustGet().String()] = d
	}

	for _, ac := range scripts {
		scriptID := ac.ScriptID.MustGet()
		events := ac.GetScriptEventsOrDefault()
		if !model.IsWebhookEventEnabled(events, eventName) {
			continue
		}
		detail, ok := byID[scriptID.String()]
		if !ok {
			continue
		}
		source, err := detail.Script.Get()
		if err != nil {
			continue
		}

		dataLevel := ac.GetScriptIncludeDataOrDefault()
		// cap the level for an anonymous campaign, matching webhooks
		if isAnon && dataLevel == model.WebhookDataLevelFull {
			dataLevel = model.WebhookDataLevelBasic
		}

		evCtx := script.EventContext{
			CampaignID: campaignID.String(),
			Event:      eventName,
		}
		if recipientID != nil {
			evCtx.RecipientID = recipientID.String()
		}
		switch dataLevel {
		case model.WebhookDataLevelNone:
			// only the event name
		case model.WebhookDataLevelBasic:
			evCtx.CampaignName = campaignName
		case model.WebhookDataLevelFull:
			evCtx.CampaignName = campaignName
			evCtx.Data = capturedData
			evCtx.Email = email
		}

		// bind the write back callback to this campaign and recipient so a script
		// cannot target another recipient or company
		cid := *campaignID
		var rid *uuid.UUID
		if recipientID != nil {
			r := *recipientID
			rid = &r
		}
		aid := scriptID.String()
		job := script.Job{
			ScriptID: aid,
			Script:   source.String(),
			Event:    evCtx,
			Emit: func(name string, d map[string]interface{}) error {
				// bound the write back so a stuck database cannot pin the worker
				// slot indefinitely (the run itself is already out of band)
				emitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				return c.emitScriptEvent(emitCtx, &cid, rid, name, d)
			},
		}
		if !c.ScriptDispatcher.Enqueue(job) {
			c.Logger.Warnw("script job dropped, queue full",
				"campaignID", cid.String(),
				"scriptID", aid,
				"event", eventName,
			)
		}
	}

	return nil
}

// emitScriptEvent creates a campaign event from a script. It
// funnels through the same chokepoint as native capture: submitted data is
// stored only when the campaign allows it, the event is anonymized for an
// anonymous campaign, and webhooks fire while scripts do not (the context
// origin flag breaks the emitEvent recursion).
func (c *Campaign) emitScriptEvent(
	ctx context.Context,
	campaignID *uuid.UUID,
	recipientID *uuid.UUID,
	eventName string,
	dataMap map[string]interface{},
) error {
	eventID, ok := cache.EventIDByName[eventName]
	if !ok {
		return errs.Wrap(errors.New("unknown script event name"))
	}
	// defense in depth: a script may only author its own data events, never
	// fabricate a server-detected outcome. The script binding enforces this too.
	if eventName != data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA &&
		eventName != data.EVENT_CAMPAIGN_RECIPIENT_INFO {
		return errs.Wrap(errors.New("script may not create event: " + eventName))
	}
	campaign, err := c.CampaignRepository.GetByID(ctx, campaignID, &repository.CampaignOption{})
	if err != nil {
		return errs.Wrap(err)
	}
	if !campaign.IsActive() {
		return nil
	}

	// load the campaign recipient so the event can be anonymized against its
	// pseudonym when the campaign is anonymous
	var campaignRecipient *model.CampaignRecipient
	if recipientID != nil {
		campaignRecipient, err = c.CampaignRecipientRepository.GetByCampaignAndRecipientID(
			ctx,
			campaignID,
			recipientID,
			&repository.CampaignRecipientOption{},
		)
		if err != nil {
			return errs.Wrap(err)
		}
	}

	// store submitted data only when the campaign is configured to keep it,
	// matching the native capture paths. Anonymization strips it regardless.
	dataVO := vo.NewEmptyOptionalString1MB()
	saveData := false
	if sd, err := campaign.SaveSubmittedData.Get(); err == nil && sd {
		saveData = true
	}
	if saveData && len(dataMap) > 0 {
		b, err := json.Marshal(dataMap)
		if err != nil {
			return errs.Wrap(err)
		}
		// script controlled data: use the non panicking constructor so a payload
		// over the 1MB cap fails as a clean error, not a panic
		d, err := vo.NewOptionalString1MB(string(b))
		if err != nil {
			return errs.Wrap(err)
		}
		dataVO = d
	}

	newEventID := uuid.New()
	campaignEvent := &model.CampaignEvent{
		ID:          &newEventID,
		CampaignID:  campaignID,
		RecipientID: recipientID,
		IP:          vo.NewEmptyOptionalString64(),
		UserAgent:   vo.NewEmptyOptionalString255(),
		EventID:     eventID,
		Data:        dataVO,
	}
	anonymizeEventForRecipient(campaignAnonymous(campaign), campaignRecipient, campaignEvent)
	if err := c.CampaignRepository.SaveEventIfOpen(ctx, campaignEvent); err != nil {
		// a campaign closed since the check above takes no event
		if errors.Is(err, repository.ErrEventCampaignClosed) {
			return nil
		}
		return errs.Wrap(err)
	}

	// fire webhooks for the new event, but not scripts: the origin flag makes
	// HandleWebhooks skip the script dispatch so a script cannot loop.
	return c.HandleWebhooks(withScriptOrigin(ctx), campaignID, recipientID, eventName, dataMap)
}

// anonymizeCampaignRecipients severs the recipient relation for a campaign and
// finalizes anonymization. Each recipient keeps its existing pseudonym (an
// anonymous campaign assigned one at materialization) or is given a fresh one and
// has its events rewritten (a normal campaign anonymized at close). Lure codes are
// released, also on rows whose person link is already gone, recipient group links
// dropped, recipient ids removed, and anonymized_at stamped. The rows are written
// in paced chunks without being loaded. The campaign must already be closed, and
// the program lifecycle lock must not be held. Safe to run more than once: a
// second run finds nothing left to write.
func (c *Campaign) anonymizeCampaignRecipients(ctx context.Context, id *uuid.UUID) error {
	// the close cleared the proxy sessions, a campaign closed before that is
	// cleared here too
	c.clearProxySessions(id)
	if err := c.CampaignRecipientRepository.AnonymizeRowsOfCampaign(ctx, id); err != nil {
		c.Logger.Errorw("failed to anonymize campaign recipients", "error", err)
		return errs.Wrap(err)
	}
	// delete the relation between the campaign and the recipient groups
	if err := c.CampaignRepository.RemoveCampaignRecipientGroups(ctx, id); err != nil {
		c.Logger.Errorw("failed to delete campaign recipient groups by campaign id", "error", err)
		return errs.Wrap(err)
	}
	// finally add a timestamp to the campaign to indicate when it was anonymized
	if err := c.CampaignRepository.AddAnonymizedAt(ctx, id); err != nil {
		c.Logger.Errorw("failed to add anonymized at to campaign", "error", err)
		return errs.Wrap(err)
	}
	return nil
}

// clearProxySessions ends the AiTM proxy sessions of a campaign
func (c *Campaign) clearProxySessions(id *uuid.UUID) {
	if c.ProxySessionManager == nil || id == nil {
		return
	}
	c.ProxySessionManager.ClearSessionsForCampaign(*id)
}

// AnonymizeByID anonymizes a campaign including the events
func (c *Campaign) AnonymizeByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
) error {
	return c.anonymizeByID(ctx, session, id, false)
}

// anonymizeByID is AnonymizeByID, or the anonymize task when fromTask is set.
// The task may include campaigns a program owns, and only anonymizes a
// campaign that is still due when it is read here, so a date cleared or moved
// after the task listed the campaign is kept.
func (c *Campaign) anonymizeByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	fromTask bool,
) (err error) {
	ae := NewAuditEvent("Campaign.AnonymizeByID", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		return errs.ErrAuthorizationFailed
	}
	// get campaign to check it exists and etc
	campaign, err := c.CampaignRepository.GetByID(
		ctx,
		id,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, only the anonymize task may touch them
	if !fromTask && campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	if fromTask && !campaignAnonymizeDue(campaign, time.Now()) {
		return errs.Wrap(errAnonymizeNotDue)
	}
	// check if campaign is active, cause then it should be closed before continueing.
	// A close that another call made first is fine, the campaign is closed
	if campaign.IsActive() {
		err = c.closeCampaign(
			ctx,
			session,
			id,
			campaign,
			"campaign is not active",
		)
		if err != nil && !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
			c.Logger.Errorw("failed to close campaign by id before anonymization", "error", err)
			return errs.Wrap(err)
		}
	}
	if err := c.anonymizeCampaignRecipients(ctx, id); err != nil {
		return errs.Wrap(err)
	}
	c.AuditLogAuthorized(ae)

	return nil
}

// AnonymizeDataByID anonymizes the submitted data, user agent, ip address and
// browser metadata of a campaign while keeping the recipient relation intact
func (c *Campaign) AnonymizeDataByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
) error {
	return c.anonymizeDataByID(ctx, session, id, false)
}

// anonymizeDataByID is AnonymizeDataByID, or the data anonymize task when
// fromTask is set. The task may include campaigns a program owns, and only
// runs on a campaign whose data anonymize date is still due when it is read
// here, so a date cleared or moved after the task listed the campaign is kept.
func (c *Campaign) anonymizeDataByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	fromTask bool,
) (err error) {
	ae := NewAuditEvent("Campaign.AnonymizeDataByID", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// get campaign to check it exists and its anonymization state
	campaign, err := c.CampaignRepository.GetByID(
		ctx,
		id,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, only the anonymize task may touch them
	if !fromTask && campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	// a fully anonymized campaign has already had its data scrubbed
	if campaign.AnonymizedAt.IsSpecified() && !campaign.AnonymizedAt.IsNull() {
		return errs.Wrap(errs.ErrCampaignAlreadyAnonymized)
	}
	// once the campaign is closed and its data was anonymized after the close
	// there is no new data to scrub. While it is open, or when the last run was
	// before the close, it can run again to scrub newer events.
	if campaignDataRanAfterClose(campaign) {
		return errs.Wrap(errs.ErrCampaignDataAlreadyAnonymized)
	}
	if fromTask && !campaignDataDatePending(campaign, time.Now()) {
		return errs.Wrap(errAnonymizeNotDue)
	}
	// scrub the submitted data, user agent, ip and browser metadata of all events
	// while keeping the recipient relation intact
	err = c.CampaignRepository.AnonymizeCampaignEventData(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to anonymize campaign event data", "error", err)
		return errs.Wrap(err)
	}
	// the captured tokens of a device code are submitted data too. An earlier
	// version kept them on the device code entry until the campaign closed,
	// so they are removed here.
	if c.MicrosoftDeviceCodeRepository != nil {
		if err = c.MicrosoftDeviceCodeRepository.ClearTokensByCampaignID(ctx, id); err != nil {
			c.Logger.Errorw("failed to remove the device code tokens of the campaign", "error", err)
			return errs.Wrap(err)
		}
	}
	// add a timestamp to the campaign to indicate when the data was anonymized
	err = c.CampaignRepository.AddDataAnonymizedAt(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to add data anonymized at to campaign", "error", err)
		return errs.Wrap(err)
	}
	c.AuditLogAuthorized(ae)

	return nil
}

// anonymizeScheduleMax is how far ahead an anonymize date of a closed
// campaign can be set
const anonymizeScheduleMax = 5 * 365 * 24 * time.Hour

// ScheduleAnonymizeByID sets when Anonymize All runs on a closed campaign, or
// clears the date when at is nil. The anonymize task runs it when the date
// has passed.
func (c *Campaign) ScheduleAnonymizeByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	at *time.Time,
) error {
	return c.scheduleAnonymize(ctx, session, id, at, false)
}

// ScheduleDataAnonymizeByID sets when Anonymize Data runs on a closed
// campaign, or clears the date when at is nil, see ScheduleAnonymizeByID
func (c *Campaign) ScheduleDataAnonymizeByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	at *time.Time,
) error {
	return c.scheduleAnonymize(ctx, session, id, at, true)
}

// scheduleAnonymize is ScheduleAnonymizeByID, or ScheduleDataAnonymizeByID
// when onlyData is set. Only a closed campaign takes a date here: the date of an
// open campaign is set when it is created or edited, and the resume of a
// paused campaign is checked against it. The date is not checked against the
// close date, a campaign closed by hand keeps the later close date it had.
func (c *Campaign) scheduleAnonymize(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	at *time.Time,
	onlyData bool,
) (err error) {
	action := "Campaign.ScheduleAnonymizeByID"
	if onlyData {
		action = "Campaign.ScheduleDataAnonymizeByID"
	}
	ae := NewAuditEvent(action, session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	campaign, err := c.CampaignRepository.GetByID(ctx, id, &repository.CampaignOption{})
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	if campaign.ClosedAt.IsNull() || !campaign.ClosedAt.IsSpecified() {
		return validate.WrapErrorWithField(
			errors.New("only a closed campaign can have its anonymize date set here, edit the campaign instead"),
			"at",
		)
	}
	if campaign.AnonymizedAt.IsSpecified() && !campaign.AnonymizedAt.IsNull() {
		return validate.WrapErrorWithField(errors.New("the campaign is already anonymized"), "at")
	}
	previous := campaign.AnonymizeAt
	if onlyData {
		previous = campaign.DataAnonymizeAt
	}
	if v, err := previous.Get(); err == nil {
		ae.Details["previousAt"] = utils.RFC3339UTC(v)
	}
	if at != nil {
		// an anonymous campaign is anonymized when it closes
		if !onlyData && campaignAnonymous(campaign) {
			return validate.WrapErrorWithField(errors.New("an anonymous campaign is anonymized when it closes"), "at")
		}
		// the data was scrubbed after the close, there is nothing left to scrub
		if onlyData && campaignDataRanAfterClose(campaign) {
			return validate.WrapErrorWithField(errors.New("the data was already anonymized after the campaign closed"), "at")
		}
		v := at.UTC().Truncate(time.Minute)
		now := time.Now()
		if !v.After(now) {
			return validate.WrapErrorWithField(errors.New("the date must be in the future"), "at")
		}
		if v.After(now.Add(anonymizeScheduleMax)) {
			return validate.WrapErrorWithField(errors.New("the date must be within 5 years"), "at")
		}
		at = &v
		ae.Details["at"] = utils.RFC3339UTC(v)
	}
	write := c.CampaignRepository.SetAnonymizeAtByID
	if onlyData {
		write = c.CampaignRepository.SetDataAnonymizeAtByID
	}
	written, err := write(ctx, id, at)
	if err != nil {
		c.Logger.Errorw("failed to set anonymize date", "error", err)
		return errs.Wrap(err)
	}
	// the campaign was anonymized after it was read
	if !written {
		return validate.WrapErrorWithField(errors.New("the campaign is already anonymized"), "at")
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// errAnonymizeNotDue is returned to the anonymize tasks for a campaign whose
// date was cleared or moved after the task listed it
var errAnonymizeNotDue = errors.New("campaign anonymize date is not due")

// campaignAnonymizeDue reports whether Anonymize All is due on a campaign,
// the campaigns GetReadyToAnonymize returns: not anonymized, and its
// anonymize date has passed or it is anonymous and closed
func campaignAnonymizeDue(campaign *model.Campaign, now time.Time) bool {
	if campaign.AnonymizedAt.IsSpecified() && !campaign.AnonymizedAt.IsNull() {
		return false
	}
	if at, err := campaign.AnonymizeAt.Get(); err == nil && !at.After(now) {
		return true
	}
	closed := campaign.ClosedAt.IsSpecified() && !campaign.ClosedAt.IsNull()
	return closed && campaignAnonymous(campaign)
}

// campaignDataRanAfterClose reports whether a closed campaign had its data
// anonymized at or after it closed, so no newer data can exist
func campaignDataRanAfterClose(campaign *model.Campaign) bool {
	ran, err := campaign.DataAnonymizedAt.Get()
	if err != nil {
		return false
	}
	return dataRanAfterClose(campaign.ClosedAt, &ran)
}

// campaignDataDatePending reports whether the data anonymize date of a
// campaign has passed and its data was not anonymized since, the campaigns
// GetReadyToDataAnonymize returns
func campaignDataDatePending(campaign *model.Campaign, now time.Time) bool {
	at, err := campaign.DataAnonymizeAt.Get()
	if err != nil || at.After(now) {
		return false
	}
	ran, err := campaign.DataAnonymizedAt.Get()
	return err != nil || ran.Before(at)
}

// SendEmailByCampaignRecipientID sends an email to a specific campaign recipient
// Multiple sends to the same recipient are allowed to support retry scenarios and follow-ups.
func (c *Campaign) SendEmailByCampaignRecipientID(
	ctx context.Context,
	session *model.Session,
	campaignRecipientID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("Campaign.SendEmailByCampaignRecipientID", session)
	defer c.auditDone(ae, &err)
	ae.Details["campaignRecipientId"] = campaignRecipientID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}

	// get campaign recipient
	campaignRecipient, err := c.CampaignRecipientRepository.GetByID(
		ctx,
		campaignRecipientID,
		&repository.CampaignRecipientOption{
			WithRecipient: true,
			WithCampaign:  true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign recipient by id", "error", err)
		return errs.Wrap(err)
	}

	if err := manualSendAllowed(campaignRecipient); err != nil {
		return err
	}
	campaign := campaignRecipient.Campaign
	// a program owns its hidden campaigns, they are only changed through the program
	if campaign.IsProgramManaged() {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}

	campaignID := campaign.ID.MustGet()

	// add resend information to audit log
	isResend := !campaignRecipient.SentAt.IsNull()
	ae.Details["isResend"] = isResend
	if isResend {
		ae.Details["previouslySentAt"] = campaignRecipient.SentAt.MustGet().Format(time.RFC3339)
	}

	// send the email using existing logic from sendCampaignMessages
	// under the lock the recipient is read again, so a template change that
	// finished while waiting is the one used
	campaignRecipient, err = c.sendUnderTemplateLock(ctx, session, campaignID, campaignRecipientID)
	if err != nil {
		// the failure is already logged in the campaign event with reason
		c.Logger.Warnw("failed to send campaign message", "reason", err)
		// the reason can name the recipient's template, language, sender or
		// domain
		if hidden, hiddenErr := c.recipientContentHidden(ctx, campaign); hiddenErr != nil || hidden {
			return errors.New("the message could not be sent")
		}
		// don't wrap error, return as-is so controller can handle it as bad request
		return errs.Wrap(err)
	}

	c.AuditLogAuthorized(ae)
	return nil
}

// sendSingleCampaignMessage sends an email to a single campaign recipient
func (c *Campaign) sendSingleCampaignMessage(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
	campaignRecipient *model.CampaignRecipient,
) error {
	// get campaign template details - similar logic from sendCampaignMessages
	campaign, err := c.CampaignRepository.GetByID(
		ctx,
		campaignID,
		&repository.CampaignOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get campaign by id", "error", err)
		return errs.Wrap(err)
	}

	templateID, err := campaignRecipient.EffectiveTemplateID(campaign)
	if err != nil {
		return errors.New("campaign has no template")
	}

	// the email of the recipient's stamped language
	cTemplate, err := c.CampaignTemplateService.GetByIDForLanguage(
		ctx,
		session,
		&templateID,
		campaignRecipient.StampedLanguage(),
		&repository.CampaignTemplateOption{
			WithDomain:             true,
			WithSMTPConfiguration:  true,
			WithAPISender:          true,
			WithIdentifier:         true,
			WithBeforeLandingProxy: true,
			WithLandingProxy:       true,
		},
	)
	if errors.Is(err, repository.ErrTemplateLanguageUnavailable) {
		return errors.New("the recipient's language is not usable in the campaign template")
	}
	if err != nil {
		c.Logger.Errorw("failed to get campaign template by id", "error", err)
		return errs.Wrap(err)
	}

	// check domain
	domain := cTemplate.Domain
	if domain == nil {
		return errors.New("campaign template has no domain")
	}

	// get email details
	emailID, err := cTemplate.EmailID.Get()
	if err != nil {
		return errors.New("campaign template has no email")
	}

	// get campaign's company context for attachment filtering
	var campaignCompanyID *uuid.UUID
	if campaign.CompanyID.IsSpecified() && !campaign.CompanyID.IsNull() {
		companyID := campaign.CompanyID.MustGet()
		campaignCompanyID = &companyID
	}

	email, err := c.MailService.GetByID(ctx, session, &emailID, campaignCompanyID)
	if err != nil {
		c.Logger.Errorw("failed to get email by id", "error", err)
		return errs.Wrap(err)
	}

	// update last attempt timestamp
	campaignRecipientID := campaignRecipient.ID.MustGet()
	lastAttemptAt := time.Now()
	campaignRecipient.LastAttemptAt = nullable.NewNullableWithValue(lastAttemptAt)
	err = c.CampaignRecipientRepository.SetLastAttemptAtByID(ctx, &campaignRecipientID, lastAttemptAt)
	if err != nil {
		c.Logger.Errorw("failed to update last attempted at", "error", err)
		return errs.Wrap(err)
	}

	// prepare template for rendering
	content, err := email.Content.Get()
	if err != nil {
		return errors.New("failed to get email content")
	}

	// validate parseability with company funcs; execution uses per recipient device code funcs
	t := template.New("email")
	t = t.Funcs(c.TemplateService.TemplateFuncsWithCompany(ctx, campaignCompanyID))
	_, err = t.Parse(content.String())
	if err != nil {
		return errs.Wrap(err)
	}

	// check sending method
	isSmtpCampaign := cTemplate.SMTPConfigurationID.IsSpecified() && !cTemplate.SMTPConfigurationID.IsNull()
	isAPISenderCampaign := cTemplate.APISenderID.IsSpecified() && !cTemplate.APISenderID.IsNull()

	if !isSmtpCampaign && !isAPISenderCampaign {
		return errors.New("campaign template has no SMTP configuration or API sender")
	}

	if isAPISenderCampaign {
		// generate custom campaign URL if first page is MITM
		customCampaignURL, urlErr := c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
		if urlErr != nil {
			c.Logger.Errorw("failed to get campaign url for API sender", "error", urlErr)
			customCampaignURL = ""
		}

		// send via API with custom URL (domain and template stay the same for assets).
		// SendWithCustomURL derives the recipient id from campaignRecipient.ID internally,
		// so fix that by passing the actual recipient id via a wrapper that sets it correctly.
		// the actual recipient id is extracted inside APISenderService from campaignRecipient.RecipientID.
		err = c.APISenderService.SendWithCustomURL(
			ctx,
			session,
			cTemplate,
			campaignRecipient,
			domain,
			content.String(),
			email,
			customCampaignURL,
			campaignCompanyID,
			*campaignID,
		)
	} else {
		// send via SMTP
		err = c.sendSingleEmailSMTP(ctx, session, cTemplate, campaignRecipient, domain, content.String(), email, campaignCompanyID, *campaignID)
	}

	// save sending result
	saveErr := c.saveSendingResult(ctx, campaignRecipient, err)
	if saveErr != nil {
		c.Logger.Errorw("failed to save sending result", "error", saveErr)
		return errs.Wrap(saveErr)
	}

	// if there was a sending error, log it as info since it's expected (e.g., invalid recipient)
	if err != nil {
		c.Logger.Infow("campaign message delivery failed", "reason", err.Error())
	}

	return err
}

// sendSingleEmailSMTP sends an email to a single recipient via SMTP
func (c *Campaign) sendSingleEmailSMTP(
	ctx context.Context,
	session *model.Session,
	cTemplate *model.CampaignTemplate,
	campaignRecipient *model.CampaignRecipient,
	domain *model.Domain,
	emailContent string,
	email *model.Email,
	campaignCompanyID *uuid.UUID,
	campaignID uuid.UUID,
) error {
	// get SMTP configuration
	smtpConfigID, err := cTemplate.SMTPConfigurationID.Get()
	if err != nil {
		return errors.New("failed to get SMTP configuration from template")
	}

	smtpConfig, err := c.SMTPConfigService.GetByID(
		ctx,
		session, // use the actual session passed to the method
		&smtpConfigID,
		&repository.SMTPConfigurationOption{
			WithHeaders: true,
		},
	)
	if err != nil {
		c.Logger.Errorw("smtp configuration did not load", "error", err)
		return errs.Wrap(err)
	}

	smtpPort, err := smtpConfig.Port.Get()
	if err != nil {
		return errs.Wrap(err)
	}

	smtpHost, err := smtpConfig.Host.Get()
	if err != nil {
		return errs.Wrap(err)
	}

	smtpIgnoreCertErrors, err := smtpConfig.IgnoreCertErrors.Get()
	if err != nil {
		return errs.Wrap(err)
	}

	// setup SMTP client options
	emailOptions := []mail.Option{
		mail.WithPort(smtpPort.Int()),
		mail.WithTLSConfig(
			&tls.Config{
				ServerName:         smtpHost.String(),
				InsecureSkipVerify: smtpIgnoreCertErrors,
			},
		),
	}

	// port 465 speaks implicit TLS (SMTPS): the connection is wrapped in
	// TLS on connect instead of being upgraded later via STARTTLS. go-mail
	// ignores the TLS policy while SSL is on.
	if smtpPort.Int() == 465 {
		emailOptions = append(emailOptions, mail.WithSSL())
	}

	// use a custom HELO/EHLO hostname when set, otherwise go-mail
	// falls back to the machine hostname
	if helo, err := smtpConfig.Helo.Get(); err == nil {
		if h := helo.String(); len(h) > 0 {
			emailOptions = append(emailOptions, mail.WithHELO(h))
		}
	}

	// setup authentication if provided
	username, err := smtpConfig.Username.Get()
	if err != nil {
		return errs.Wrap(err)
	}
	password, err := smtpConfig.Password.Get()
	if err != nil {
		return errs.Wrap(err)
	}

	if un := username.String(); len(un) > 0 {
		emailOptions = append(emailOptions, mail.WithUsername(un))
		if pw := password.String(); len(pw) > 0 {
			emailOptions = append(emailOptions, mail.WithPassword(pw))
		}
	}

	// create message
	messageOptions := []mail.MsgOption{
		mail.WithNoDefaultUserAgent(),
	}
	m := mail.NewMsg(messageOptions...)

	// set envelope from
	err = m.EnvelopeFrom(email.MailEnvelopeFrom.MustGet().String())
	if err != nil {
		c.Logger.Errorw("failed to set envelope from", "error", err)
		return errs.Wrap(err)
	}
	// message id from the sending domain so the host is not leaked
	setMessageIDFromAddress(m, email.MailEnvelopeFrom.MustGet().String())

	// set headers
	err = m.From(email.MailHeaderFrom.MustGet().String())
	if err != nil {
		c.Logger.Errorw("failed to set mail header 'From'", "error", err)
		return errs.Wrap(err)
	}

	recpEmail := campaignRecipient.Recipient.Email.MustGet().String()
	err = m.To(recpEmail)
	if err != nil {
		c.Logger.Errorw("failed to set mail header 'To'", "error", err)
		return errs.Wrap(err)
	}

	// build per recipient template funcs so that {{MicrosoftDeviceCode}} resolves correctly.
	// use the actual recipient id (not the campaign recipient row id) so the
	// lookup key matches what the landing page path uses.
	actualRecipientID := campaignRecipient.RecipientID.MustGet()
	recipientDeviceFuncs := c.TemplateService.TemplateFuncsWithDeviceCode(ctx, &campaignID, &actualRecipientID)

	// setup template variables
	urlIdentifier := cTemplate.URLIdentifier
	if urlIdentifier == nil {
		return errors.New("url identifier must be loaded for the campaign template")
	}

	// get template domain for assets and tracking pixel
	domainName, err := domain.Name.Get()
	if err != nil {
		return errs.Wrap(err)
	}
	urlPath := cTemplate.URLPath.MustGet().String()

	// generate custom campaign URL if first page is MITM
	customCampaignURL, err := c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
	if err != nil {
		c.Logger.Errorw("failed to get campaign url", "error", err)
		return errs.Wrap(err)
	}

	t := c.TemplateService.CreateMail(
		ctx,
		domainName.String(),
		urlIdentifier.Name.MustGet(),
		urlPath,
		campaignRecipient,
		email,
		nil,
		campaignCompanyID,
		NewFlowContext(cTemplate, campaignID),
	)

	// the only builder that knows about proxy first pages and path mode codes
	(*t)["URL"] = customCampaignURL

	// custom headers support the same per recipient variables as the subject and body
	applyCustomSMTPHeaders(m, smtpConfig.Headers, t, recipientDeviceFuncs, c.Logger)

	// process subject through template
	subjectTemplate, err := template.New("subject").Funcs(recipientDeviceFuncs).Parse(email.MailHeaderSubject.MustGet().String())
	if err != nil {
		c.Logger.Errorw("failed to parse subject template", "error", err)
		return errs.Wrap(err)
	}
	var subjectBuffer bytes.Buffer
	err = subjectTemplate.Execute(&subjectBuffer, t)
	if err != nil {
		c.Logger.Errorw("failed to execute subject template", "error", err)
		return errs.Wrap(err)
	}
	m.Subject(subjectBuffer.String())

	// parse and execute body with per recipient device code funcs
	recipientMailTmpl, err := template.New("email").Funcs(recipientDeviceFuncs).Parse(emailContent)
	if err != nil {
		c.Logger.Errorw("failed to parse per recipient mail template", "error", err)
		return errs.Wrap(err)
	}
	var bodyBuffer bytes.Buffer
	err = recipientMailTmpl.Execute(&bodyBuffer, t)
	if err != nil {
		c.Logger.Errorw("failed to execute mail template", "error", err)
		return errs.Wrap(err)
	}
	m.SetBodyString("text/html", bodyBuffer.String())

	// handle attachments
	attachments := email.Attachments
	for _, emailAttachment := range attachments {
		attachment := emailAttachment.Attachment
		p, err := c.MailService.AttachmentService.GetPath(attachment)
		if err != nil {
			return fmt.Errorf("failed to get attachment path: %s", err)
		}

		// check if attachment should be inline (for cid: references)
		if emailAttachment.IsInline {
			// inline attachment - embedded in email body, can be referenced via cid:filename
			if !attachment.EmbeddedContent.MustGet() {
				// simple inline image - no template processing needed
				m.EmbedFile(p)
			} else {
				// inline image with template processing
				attachmentContent, err := os.ReadFile(p)
				if err != nil {
					return errs.Wrap(err)
				}
				// setup attachment for executing as email template
				attachmentAsEmail := model.Email{
					ID:                email.ID,
					CreatedAt:         email.CreatedAt,
					UpdatedAt:         email.UpdatedAt,
					Name:              email.Name,
					MailEnvelopeFrom:  email.MailEnvelopeFrom,
					MailHeaderFrom:    email.MailHeaderFrom,
					MailHeaderSubject: email.MailHeaderSubject,
					Content:           email.Content,
					AddTrackingPixel:  email.AddTrackingPixel,
					CompanyID:         email.CompanyID,
					Attachments:       email.Attachments,
					Company:           email.Company,
				}
				attachmentAsEmail.Content = nullable.NewNullableWithValue(
					*vo.NewUnsafeOptionalString1MB(string(attachmentContent)),
				)
				// generate custom campaign URL for attachment
				customCampaignURL, err := c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
				if err != nil {
					c.Logger.Errorw("failed to get campaign url for attachment", "error", err)
					return errs.Wrap(err)
				}

				attachmentStr, err := c.TemplateService.CreateMailBodyWithCustomURLAndRecipient(
					ctx,
					urlIdentifier.Name.MustGet(),
					urlPath,
					domain,
					campaignRecipient,
					&attachmentAsEmail,
					nil,
					customCampaignURL,
					campaignCompanyID,
					&campaignID,
					&actualRecipientID,
					NewFlowContext(cTemplate, campaignID),
				)
				if err != nil {
					return errs.Wrap(fmt.Errorf("failed to setup attachment with embedded content: %s", err))
				}
				// use EmbedReader for inline images - sets Content-Disposition: inline and Content-ID header
				// the filename becomes the Content-ID, so use <img src="cid:filename.jpg"> in HTML
				m.EmbedReader(
					filepath.Base(p),
					strings.NewReader(attachmentStr),
				)
			}
		} else if !attachment.EmbeddedContent.MustGet() {
			if attachment.SendAsCalendar.MustGet() && isCalendarAttachment(p) {
				// calendar invitation parsed natively by Outlook, raw file content
				icsContent, err := os.ReadFile(p)
				if err != nil {
					return fmt.Errorf("failed to read calendar file: %s", err)
				}
				m.AddAlternativeString(calendarContentType, string(icsContent))
			} else {
				// regular attachment - shows in attachment list
				m.AttachFile(p)
			}
		} else {
			// regular attachment with template processing
			attachmentContent, err := os.ReadFile(p)
			if err != nil {
				return errs.Wrap(err)
			}
			// setup attachment for executing as email template
			attachmentAsEmail := model.Email{
				ID:                email.ID,
				CreatedAt:         email.CreatedAt,
				UpdatedAt:         email.UpdatedAt,
				Name:              email.Name,
				MailEnvelopeFrom:  email.MailEnvelopeFrom,
				MailHeaderFrom:    email.MailHeaderFrom,
				MailHeaderSubject: email.MailHeaderSubject,
				Content:           email.Content,
				AddTrackingPixel:  email.AddTrackingPixel,
				CompanyID:         email.CompanyID,
				Attachments:       email.Attachments,
				Company:           email.Company,
			}
			attachmentAsEmail.Content = nullable.NewNullableWithValue(
				*vo.NewUnsafeOptionalString1MB(string(attachmentContent)),
			)
			// generate custom campaign URL for attachment
			customCampaignURL, err := c.landingPageURL(ctx, session, cTemplate, campaignRecipient)
			if err != nil {
				c.Logger.Errorw("failed to get campaign url for attachment", "error", err)
				return errs.Wrap(err)
			}

			attachmentStr, err := c.TemplateService.CreateMailBodyWithCustomURLAndRecipient(
				ctx,
				urlIdentifier.Name.MustGet(),
				urlPath,
				domain,
				campaignRecipient,
				&attachmentAsEmail,
				nil,
				customCampaignURL,
				campaignCompanyID,
				&campaignID,
				&actualRecipientID,
				NewFlowContext(cTemplate, campaignID),
			)
			if err != nil {
				return errs.Wrap(fmt.Errorf("failed to setup attachment with embedded content: %s", err))
			}
			if attachment.SendAsCalendar.MustGet() && isCalendarAttachment(p) {
				// calendar invitation parsed natively by Outlook, with rendered variables
				m.AddAlternativeString(calendarContentType, attachmentStr)
			} else {
				m.AttachReadSeeker(
					filepath.Base(p),
					strings.NewReader(attachmentStr),
				)
			}
		}
	}

	// send the email
	var mc *mail.Client

	// try different authentication methods
	if un := username.String(); len(un) > 0 {
		// try CRAM-MD5 first when credentials are provided
		emailOptionsCRAM5 := append(emailOptions, mail.WithSMTPAuth(mail.SMTPAuthCramMD5))
		mc, _ = mail.NewClient(smtpHost.String(), emailOptionsCRAM5...)
		mc.SetLogger(log.NewGoMailLoggerAdapter(c.Logger))
		mc.SetDebugLog(true)
		if build.Flags.Production {
			mc.SetTLSPolicy(mail.TLSMandatory)
		} else {
			mc.SetTLSPolicy(mail.TLSOpportunistic)
		}
		err = mc.DialAndSendWithContext(ctx, m)

		// check if it's an authentication error and try PLAIN auth
		if err != nil && (strings.Contains(err.Error(), "535 ") ||
			strings.Contains(err.Error(), "534 ") ||
			strings.Contains(err.Error(), "538 ") ||
			strings.Contains(err.Error(), "CRAM-MD5") ||
			strings.Contains(err.Error(), "authentication failed")) {
			c.Logger.Debugf("CRAM-MD5 authentication failed, trying PLAIN auth", "error", err)
			emailOptionsBasic := emailOptions
			emailOptionsBasic = append(emailOptions, mail.WithSMTPAuth(mail.SMTPAuthPlain))
			mc, _ = mail.NewClient(smtpHost.String(), emailOptionsBasic...)
			mc.SetLogger(log.NewGoMailLoggerAdapter(c.Logger))
			mc.SetDebugLog(true)
			if build.Flags.Production {
				mc.SetTLSPolicy(mail.TLSMandatory)
			} else {
				mc.SetTLSPolicy(mail.TLSOpportunistic)
			}
			err = mc.DialAndSendWithContext(ctx, m)
		}
	} else {
		// no credentials provided, try without authentication
		mc, _ = mail.NewClient(smtpHost.String(), emailOptions...)
		mc.SetLogger(log.NewGoMailLoggerAdapter(c.Logger))
		mc.SetDebugLog(true)
		if build.Flags.Production {
			mc.SetTLSPolicy(mail.TLSMandatory)
		} else {
			mc.SetTLSPolicy(mail.TLSOpportunistic)
		}
		err = mc.DialAndSendWithContext(ctx, m)

		// if no-auth fails and we get an auth-related error, log it appropriately
		if err != nil && (strings.Contains(err.Error(), "530 ") ||
			strings.Contains(err.Error(), "535 ") ||
			strings.Contains(err.Error(), "authentication required") ||
			strings.Contains(err.Error(), "AUTH")) {
			c.Logger.Warnw("Server requires authentication but no credentials provided", "error", err)
		}
	}

	if err != nil {
		c.Logger.Errorw("failed to send email", "error", err)
		return errs.Wrap(err)
	}
	if crID, crErr := campaignRecipient.ID.Get(); crErr == nil {
		c.storeMessageID(ctx, &crID, sentMessageID(m, smtpConfig.Headers))
	}

	return nil
}

// SetNotableCampaignEvent checks and update if most notable event for a campaign
func (c *Campaign) setMostNotableCampaignEvent(
	ctx context.Context,
	campaign *model.Campaign,
	eventName string,
) error {
	currentEventID, _ := campaign.NotableEventID.Get()
	notableEventID, _ := cache.EventIDByName[eventName]
	if cache.IsMoreNotableCampaignRecipientEventID(
		&currentEventID,
		notableEventID,
	) {
		campaign.NotableEventID.Set(*notableEventID)
		cid := campaign.ID.MustGet()
		// only the event is written, the campaign may have been loaded before
		// other changes such as a template delete
		err := c.CampaignRepository.SetNotableEventByID(ctx, &cid, notableEventID)
		if err != nil {
			c.Logger.Errorw("failed to update notable campaign event", "error", err)
			return errs.Wrap(err)
		}
	}
	return nil
}

// SetNotableCampaignRecipientEvent checks and update if most notable event for campaign recipient
func (c *Campaign) SetNotableCampaignRecipientEvent(
	ctx context.Context,
	campaignRecipient *model.CampaignRecipient,
	eventName string,
) error {
	currentNotableEventID, _ := campaignRecipient.NotableEventID.Get()
	notableEventID, _ := cache.EventIDByName[eventName]
	if cache.IsMoreNotableCampaignRecipientEventID(
		&currentNotableEventID,
		notableEventID,
	) {
		campaignRecipient.NotableEventID.Set(*notableEventID)
		crid := campaignRecipient.ID.MustGet()
		// only the notable event is written, not the whole row as it was loaded,
		// so a change made meanwhile, such as an anonymize, is never undone
		err := c.CampaignRecipientRepository.UpdateNotableEventByID(ctx, &crid, notableEventID)
		if err != nil {
			c.Logger.Errorw("failed to save updating notable campaign recipient event", "error", err)
			return errs.Wrap(err)
		}
	}
	return nil
}

// GenerateCampaignStats generates and stores campaign statistics when a campaign is closed
func (c *Campaign) GenerateCampaignStats(ctx context.Context, session *model.Session, campaignID *uuid.UUID) error {
	c.Logger.Debugw("starting campaign stats generation", "campaignID", campaignID.String())

	// Check if stats already exist for this campaign to prevent duplicates
	existingStats, err := c.CampaignRepository.GetCampaignStats(ctx, campaignID)
	if err == nil && existingStats != nil {
		c.Logger.Debugw("campaign stats already exist, skipping generation", "campaignID", campaignID.String())
		return nil
	}
	// Continue if record not found or table doesn't exist (which is expected for new stats)
	c.Logger.Debugw("no existing stats found, proceeding with generation", "campaignID", campaignID.String(), "checkError", err)

	// Get the campaign without joins to avoid SQL ambiguity
	campaign, err := c.CampaignRepository.GetByID(ctx, campaignID, &repository.CampaignOption{})
	if err != nil {
		c.Logger.Errorw("failed to get campaign for stats", "error", err, "campaignID", campaignID.String())
		return errs.Wrap(err)
	}

	campaignName := campaign.Name.MustGet().String()
	c.Logger.Debugf("retrieved campaign for stats", "campaignID", campaignID.String(), "campaignName", campaignName)

	// Get campaign result stats (existing method)
	resultStats, err := c.CampaignRepository.GetResultStats(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to get result stats", "error", err, "campaignID", campaignID.String())
		return errs.Wrap(err)
	}
	c.Logger.Debugf("retrieved result stats", "campaignID", campaignID.String(), "recipients", resultStats.Recipients)

	// Determine campaign type
	campaignType := "scheduled"
	if campaign.SendStartAt == nil && campaign.SendEndAt == nil {
		campaignType = "self-managed"
	}

	isTrainingCampaign := false
	if v, err := campaign.IsTraining.Get(); err == nil {
		isTrainingCampaign = v
	}

	// the names of the templates recipients were given, including ones since
	// removed from the pool or deleted
	templateName := ""
	if names, err := c.CampaignRepository.GetUsedTemplateNames(ctx, campaignID, model.MaxCampaignTemplates); err == nil {
		templateName = strings.Join(names, ", ")
	} else {
		c.Logger.Errorw("failed to get template names for campaign stats", "error", err)
	}
	// a campaign without recipients is named by its own template
	if templateName == "" {
		if tid, err := campaign.TemplateID.Get(); err == nil {
			names, err := c.CampaignRepository.GetTemplateNamesByIDs(ctx, []*uuid.UUID{&tid})
			if err != nil {
				c.Logger.Errorw("failed to get template name for campaign stats", "error", err)
			}
			templateName = names[tid]
		}
	}

	// Create time pointers
	now := time.Now()

	var companyID *uuid.UUID
	if !campaign.CompanyID.IsNull() {
		id := campaign.CompanyID.MustGet()
		companyID = &id
	}
	// companyID can be nil for global campaigns

	var sendStartAt *time.Time
	if !campaign.SendStartAt.IsNull() {
		t := campaign.SendStartAt.MustGet()
		sendStartAt = &t
	}

	var sendEndAt *time.Time
	if !campaign.SendEndAt.IsNull() {
		t := campaign.SendEndAt.MustGet()
		sendEndAt = &t
	}

	var closedAt *time.Time
	if !campaign.ClosedAt.IsNull() {
		t := campaign.ClosedAt.MustGet()
		closedAt = &t
	}

	// Create campaign stats record
	id := uuid.New()
	stats := &database.CampaignStats{
		ID:                  &id,
		CampaignID:          campaignID,
		CampaignName:        campaignName,
		CompanyID:           companyID,
		CampaignStartDate:   sendStartAt,
		CampaignEndDate:     sendEndAt,
		CampaignClosedAt:    closedAt,
		TotalRecipients:     int(resultStats.Recipients),
		TotalEvents:         0, // Will be calculated from events
		EmailsSent:          int(resultStats.EmailsSent),
		TrackingPixelLoaded: int(resultStats.TrackingPixelLoaded),
		WebsiteVisits:       int(resultStats.WebsiteLoaded),
		DataSubmissions:     int(resultStats.SubmittedData),
		Reported:            int(resultStats.Reported),
		TrainingStarted:     int(resultStats.TrainingStarted),
		TrainingCompleted:   int(resultStats.TrainingCompleted),

		TemplateName: templateName,
		CampaignType: campaignType,
		IsTraining:   isTrainingCampaign,
		CreatedAt:    &now,
		UpdatedAt:    &now,
	}

	// Insert the stats
	c.Logger.Debugf("inserting campaign stats", "campaignID", campaignID.String(), "statsID", stats.ID.String())
	err = c.CampaignRepository.InsertCampaignStats(ctx, stats)
	if err != nil {
		c.Logger.Errorw("failed to insert campaign stats", "error", err, "campaignID", campaignID.String())
		return errs.Wrap(err)
	}

	c.Logger.Debugf("successfully inserted campaign stats", "campaignID", campaignID.String(), "statsID", stats.ID.String())
	return nil
}

// GetCampaignStats retrieves campaign statistics by campaign ID
func (c *Campaign) GetCampaignStats(ctx context.Context, session *model.Session, campaignID *uuid.UUID) (*database.CampaignStats, error) {
	// Check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		return nil, errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns are read through the program
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return nil, err
	}

	return c.CampaignRepository.GetCampaignStats(ctx, campaignID)
}

// GetAllCampaignStats retrieves all campaign statistics
func (c *Campaign) GetAllCampaignStats(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	since *time.Time,
) (*model.Result[database.CampaignStats], error) {
	result := model.NewEmptyResult[database.CampaignStats]()

	// Check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		return result, errs.ErrAuthorizationFailed
	}

	// Get the data
	stats, err := c.CampaignRepository.GetAllCampaignStats(ctx, companyID, since)
	if err != nil {
		return result, errs.Wrap(err)
	}

	// Convert to result format with pointers
	rows := make([]*database.CampaignStats, len(stats))
	for i := range stats {
		rows[i] = &stats[i]
	}

	result.Rows = rows
	result.HasNextPage = false

	return result, nil
}

// CreateManualCampaignStats creates campaign statistics manually without requiring a campaign
func (c *Campaign) CreateManualCampaignStats(ctx context.Context, session *model.Session, req *database.CampaignStats) (_ *database.CampaignStats, err error) {
	ae := NewAuditEvent("Campaign.CreateManualCampaignStats", session)
	defer c.auditDone(ae, &err)
	// Check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}

	// Set up the stats record
	id := uuid.New()
	now := time.Now()

	// Set required fields
	req.ID = &id
	req.CreatedAt = &now
	req.UpdatedAt = &now
	req.CampaignID = nil // No campaign reference for manual stats
	unlockCompany, err := refuseDeletingCompany(ctx, c.CompanyRepository, req.CompanyID)
	if err != nil {
		return nil, err
	}
	defer unlockCompany()

	// Calculate total events
	req.TotalEvents = req.EmailsSent + req.TrackingPixelLoaded + req.WebsiteVisits + req.DataSubmissions + req.Reported

	// Insert the stats
	c.Logger.Debugf("inserting manual campaign stats", "statsID", req.ID.String())
	err = c.CampaignRepository.InsertCampaignStats(ctx, req)
	if err != nil {
		c.Logger.Errorw("failed to insert manual campaign stats", "error", err, "statsID", req.ID.String())
		return nil, errs.Wrap(err)
	}

	c.Logger.Debugf("successfully inserted manual campaign stats", "statsID", req.ID.String())
	ae.Details["id"] = req.ID.String()
	if req.CompanyID != nil {
		ae.Details["companyId"] = req.CompanyID.String()
	}
	c.AuditLogAuthorized(ae)
	return req, nil
}

// GetManualCampaignStats retrieves manual campaign statistics (those without campaignID)
func (c *Campaign) GetManualCampaignStats(ctx context.Context, session *model.Session, companyID *uuid.UUID) (*model.Result[database.CampaignStats], error) {
	result := model.NewEmptyResult[database.CampaignStats]()

	// Check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		return result, errs.ErrAuthorizationFailed
	}

	// Get manual stats (those with null campaignID)
	stats, err := c.CampaignRepository.GetManualCampaignStats(ctx, companyID)
	if err != nil {
		return result, errs.Wrap(err)
	}

	// Convert to result format with pointers
	rows := make([]*database.CampaignStats, len(stats))
	for i := range stats {
		rows[i] = &stats[i]
	}

	result.Rows = rows
	result.HasNextPage = false

	return result, nil
}

// UpdateManualCampaignStats updates manual campaign statistics
func (c *Campaign) UpdateManualCampaignStats(ctx context.Context, session *model.Session, req *database.CampaignStats) (_ *database.CampaignStats, err error) {
	ae := NewAuditEvent("Campaign.UpdateManualCampaignStats", session)
	defer c.auditDone(ae, &err)
	if req != nil && req.ID != nil {
		ae.Details["id"] = req.ID.String()
	}
	if req != nil && req.CompanyID != nil {
		ae.Details["companyId"] = req.CompanyID.String()
	}
	// Check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}

	// Get existing stats to ensure it's manual (no campaignID)
	existingStats, err := c.CampaignRepository.GetCampaignStatsByID(ctx, req.ID)
	if err != nil {
		return nil, errs.Wrap(err)
	}

	// Ensure this is a manual stat (no campaignID)
	if existingStats.CampaignID != nil {
		return nil, errs.Wrap(errors.New("cannot update system-generated campaign stats"))
	}
	// neither the company the stats belong to nor the one they move to may be
	// being deleted
	unlockCompanies := []func(){}
	defer func() {
		for _, unlock := range unlockCompanies {
			unlock()
		}
	}()
	for _, companyID := range []*uuid.UUID{existingStats.CompanyID, req.CompanyID} {
		unlock, err := refuseDeletingCompany(ctx, c.CompanyRepository, companyID)
		if err != nil {
			return nil, err
		}
		unlockCompanies = append(unlockCompanies, unlock)
	}

	// Set updated timestamp
	now := time.Now()
	req.UpdatedAt = &now
	req.CampaignID = nil // Ensure it remains manual

	// Calculate total events
	req.TotalEvents = req.EmailsSent + req.TrackingPixelLoaded + req.WebsiteVisits + req.DataSubmissions + req.Reported

	// Prepare update data
	updateData := map[string]interface{}{
		"updated_at":            req.UpdatedAt,
		"campaign_name":         req.CampaignName,
		"company_id":            req.CompanyID,
		"campaign_start_date":   req.CampaignStartDate,
		"campaign_end_date":     req.CampaignEndDate,
		"campaign_closed_at":    req.CampaignClosedAt,
		"total_recipients":      req.TotalRecipients,
		"total_events":          req.TotalEvents,
		"emails_sent":           req.EmailsSent,
		"tracking_pixel_loaded": req.TrackingPixelLoaded,
		"website_visits":        req.WebsiteVisits,
		"data_submissions":      req.DataSubmissions,
		"reported":              req.Reported,
		"template_name":         req.TemplateName,
		"campaign_type":         req.CampaignType,
	}

	// Update the stats
	err = c.CampaignRepository.UpdateCampaignStats(ctx, req.ID, updateData)
	if err != nil {
		c.Logger.Errorw("failed to update manual campaign stats", "error", err, "statsID", req.ID.String())
		return nil, errs.Wrap(err)
	}

	c.Logger.Debugf("successfully updated manual campaign stats", "statsID", req.ID.String())
	c.AuditLogAuthorized(ae)
	return req, nil
}

// DeleteManualCampaignStats deletes manual campaign statistics by ID
func (c *Campaign) DeleteManualCampaignStats(ctx context.Context, session *model.Session, statsID *uuid.UUID) (err error) {
	ae := NewAuditEvent("Campaign.DeleteManualCampaignStats", session)
	defer c.auditDone(ae, &err)
	if statsID != nil {
		ae.Details["id"] = statsID.String()
	}
	// Check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}

	// Get existing stats to ensure it's manual (no campaignID)
	existingStats, err := c.CampaignRepository.GetCampaignStatsByID(ctx, statsID)
	if err != nil {
		return errs.Wrap(err)
	}

	// Ensure this is a manual stat (no campaignID)
	if existingStats.CampaignID != nil {
		return errs.Wrap(errors.New("cannot delete system-generated campaign stats"))
	}

	// Delete the stats
	err = c.CampaignRepository.DeleteCampaignStatsByID(ctx, statsID)
	if err != nil {
		c.Logger.Errorw("failed to delete manual campaign stats", "error", err, "statsID", statsID.String())
		return errs.Wrap(err)
	}

	c.Logger.Debugf("successfully deleted manual campaign stats", "statsID", statsID.String())
	c.AuditLogAuthorized(ae)
	return nil
}

// recordReportedEvent records a report on a campaign recipient at reportedAt and
// raises its notable event. It returns false when the recipient already has a
// report on the campaign. An anonymous campaign's events carry the pseudonym
// rather than a recipient id, so the duplicate check uses that.
func (c *Campaign) recordReportedEvent(
	ctx context.Context,
	campaign *model.Campaign,
	campaignRecipient *model.CampaignRecipient,
	reportedAt time.Time,
) (bool, error) {
	campaignID := campaign.ID.MustGet()
	reportedEventID := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_REPORTED]
	var recipientID *uuid.UUID
	if rid, err := campaignRecipient.RecipientID.Get(); err == nil {
		recipientID = &rid
	}
	alreadyReported := false
	if aid, aErr := campaignRecipient.AnonymizedID.Get(); aErr == nil {
		has, err := c.CampaignRepository.HasEventByAnonymizedID(ctx, &campaignID, &aid, reportedEventID)
		if err != nil {
			return false, errs.Wrap(err)
		}
		alreadyReported = has
	} else if recipientID != nil {
		has, err := c.CampaignRepository.HasEvent(ctx, &campaignID, recipientID, reportedEventID)
		if err != nil {
			return false, errs.Wrap(err)
		}
		alreadyReported = has
	} else {
		// no identity left to tie a report to
		return false, nil
	}
	if alreadyReported {
		return false, nil
	}
	eventID := uuid.New()
	campaignEvent := &model.CampaignEvent{
		ID:          &eventID,
		CampaignID:  &campaignID,
		RecipientID: recipientID,
		IP:          vo.NewEmptyOptionalString64(),
		UserAgent:   vo.NewEmptyOptionalString255(),
		EventID:     reportedEventID,
		Data:        vo.NewEmptyOptionalString1MB(),
		Metadata:    vo.NewEmptyOptionalString1MB(),
	}
	anonymizeEventForRecipient(campaignAnonymous(campaign), campaignRecipient, campaignEvent)
	if err := c.saveReportedEvent(campaignEvent, reportedAt); err != nil {
		return false, errs.Wrap(err)
	}
	if err := c.SetNotableCampaignRecipientEvent(
		ctx,
		campaignRecipient,
		data.EVENT_CAMPAIGN_RECIPIENT_REPORTED,
	); err != nil {
		c.Logger.Errorw("failed to update notable event", "error", err)
	}
	return true, nil
}

// saveReportedEvent saves a reported event with custom timestamp
func (c *Campaign) saveReportedEvent(
	campaignEvent *model.CampaignEvent,
	customTime time.Time,
) error {
	row := map[string]any{
		"id":          campaignEvent.ID.String(),
		"event_id":    campaignEvent.EventID.String(),
		"campaign_id": campaignEvent.CampaignID.String(),
		"ip_address":  campaignEvent.IP.String(),
		"user_agent":  campaignEvent.UserAgent.String(),
		"data":        campaignEvent.Data.String(),
		"created_at":  utils.RFC3339UTC(customTime),
		"updated_at":  utils.NowRFC3339UTC(),
	}
	if campaignEvent.RecipientID != nil {
		row["recipient_id"] = campaignEvent.RecipientID.String()
	}
	if campaignEvent.AnonymizedID != nil {
		row["anonymized_id"] = campaignEvent.AnonymizedID.String()
	}

	res := c.CampaignRepository.DB.Model(&database.CampaignEvent{}).Create(row)
	if res.Error != nil {
		return res.Error
	}
	return nil
}

// BuildReportPDF renders the report PDF for a campaign using the resolved
// report template (company specific, then global, then built in default) and
// returns it with its filename. The screenshots and the PDF share one browser
// launch.
func (c *Campaign) BuildReportPDF(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
) (pdf []byte, filename string, err error) {
	rb := newReportBrowser(ctx, c.RemoteBrowserExecPath, c.Logger)
	defer rb.close()
	htmlContent, _, _, err := c.buildReportHTMLWithData(ctx, session, campaignID, rb)
	if err != nil {
		return nil, "", err
	}
	pdf, err = rb.renderPDF(htmlContent)
	if err != nil {
		c.Logger.Errorw("failed to render report PDF", "error", err)
		return nil, "", err
	}
	return pdf, reportPDFFilename(htmlContent, ""), nil
}

// buildReportHTMLWithData renders the report HTML and also returns the report data
// context, so callers like the delivery email can render with the same variables
// and template functions the report template uses.
func (c *Campaign) buildReportHTMLWithData(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
	rb *reportBrowser,
) (htmlContent string, reportData *model.ReportData, campaignName string, err error) {
	ae := NewAuditEvent("Campaign.BuildReportHTML", session)
	ae.Details["campaignId"] = campaignID.String()
	isAuthorized, authErr := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if authErr != nil && !errors.Is(authErr, errs.ErrAuthorizationFailed) {
		c.LogAuthError(authErr)
		return "", nil, "", errs.Wrap(authErr)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return "", nil, "", errs.ErrAuthorizationFailed
	}

	campaign, err := c.CampaignRepository.GetByID(ctx, campaignID, &repository.CampaignOption{WithCompany: true})
	if err != nil {
		return "", nil, "", errs.Wrap(err)
	}
	// a program's hidden campaigns report through the program only
	if campaign.IsProgramManaged() {
		return "", nil, "", errs.Wrap(gorm.ErrRecordNotFound)
	}

	stats, err := c.CampaignRepository.GetResultStats(ctx, campaignID)
	if err != nil {
		c.Logger.Errorw("failed to get campaign result stats for report", "error", err)
		return "", nil, "", errs.Wrap(err)
	}

	var companyID *uuid.UUID
	if cid, cErr := campaign.CompanyID.Get(); cErr == nil {
		companyID = &cid
	}
	if rb != nil {
		rb.useAssets(loadReportAssets(ctx, c.DomainService, companyID, c.Logger))
	}

	isTrainingCampaign := false
	if v, err := campaign.IsTraining.Get(); err == nil {
		isTrainingCampaign = v
	}

	reportTmpl, tmplErr := c.ReportTemplateRepository.GetForCampaign(ctx, companyID, isTrainingCampaign)
	if tmplErr != nil {
		c.Logger.Errorw("failed to fetch report template", "error", tmplErr)
		return "", nil, "", errs.Wrap(tmplErr)
	}
	templateContentVO, cErr := reportTmpl.Content.Get()
	if cErr != nil {
		return "", nil, "", errs.Wrap(cErr)
	}
	templateContent := templateContentVO.String()

	name := ""
	if n, nErr := campaign.Name.Get(); nErr == nil {
		name = n.String()
	}
	companyName := ""
	if campaign.Company != nil {
		if n, nErr := campaign.Company.Name.Get(); nErr == nil {
			companyName = n.String()
		}
	}

	// the per recipient table exposes identity, so it is omitted for an anonymous
	// campaign (even while live, before the anonymization sweep sets AnonymizedAt)
	// and for any campaign that has already been anonymized.
	var recipients []model.ReportRecipient
	isAnon := campaignAnonymous(campaign)
	isAnonymized := campaign.AnonymizedAt.IsSpecified() && !campaign.AnonymizedAt.IsNull()
	if !isAnon && !isAnonymized {
		recipients, err = c.CampaignRepository.GetReportRecipients(ctx, campaignID)
		if err != nil {
			c.Logger.Warnw("failed to get report recipients, continuing without detail table", "error", err)
			recipients = nil
		}
	}

	// breakdown for every campaign. default to department when present, else
	// position; both dimensions are exposed so a template can render either.
	var groups, departmentGroups, positionGroups []model.CampaignGroupStat
	groupsBy := "Department"
	if raw, gErr := c.CampaignRepository.GetGroupedResultStats(ctx, campaignID, "department"); gErr != nil {
		c.Logger.Warnw("failed to get department grouped stats for report", "error", gErr)
	} else {
		departmentGroups = groupStats(raw, isAnon || isAnonymized)
	}
	if raw, gErr := c.CampaignRepository.GetGroupedResultStats(ctx, campaignID, "position"); gErr != nil {
		c.Logger.Warnw("failed to get position grouped stats for report", "error", gErr)
	} else {
		positionGroups = groupStats(raw, isAnon || isAnonymized)
	}
	if hasNamedGroups(departmentGroups) {
		groups, groupsBy = departmentGroups, "Department"
	} else if hasNamedGroups(positionGroups) {
		groups, groupsBy = positionGroups, "Position"
	} else {
		// the recipients carry no department or position, so there is nothing to
		// group by. leave the default breakdown empty so the report omits the group
		// page rather than showing a single unlabeled bucket.
		groups = nil
	}

	rd := buildReportData(name, companyName, campaign, stats, recipients, groups, groupsBy, departmentGroups, positionGroups)
	rd.LanguageGroups = toReportGroupStats(c.reportLanguageGroups(ctx, campaignID, isAnon || isAnonymized))
	rd.Anonymous = isAnon || isAnonymized

	// the templates, their domain, sender and subject. A failure is logged and
	// leaves them empty, the report is still made
	c.attachReportTemplates(ctx, session, campaign, rd)
	// screenshots are a best effort addition: any failure here is logged and
	// leaves the corresponding field empty, the report is still made
	c.attachReportScreenshots(ctx, session, campaign, templateContent, rd, rb)

	var buf bytes.Buffer
	tmpl, err := template.New("report").Funcs(TemplateFuncs()).Parse(templateContent)
	if err != nil {
		c.Logger.Errorw("failed to parse report template", "error", err)
		return "", nil, "", errs.Wrap(err)
	}
	// the report HTML is rendered by a browser, so escape untrusted strings; the
	// raw rd is returned for plain text consumers such as the email subject.
	if err := tmpl.Execute(&buf, htmlEscapeReportData(rd)); err != nil {
		c.Logger.Errorw("failed to execute report template", "error", err)
		return "", nil, "", errs.Wrap(err)
	}
	// no audit on read
	return buf.String(), rd, name, nil
}

// limits for the screenshots in a campaign report
const (
	reportScreenshotTimeout   = 15 * time.Second
	reportScreenshotMaxHeight = 2000
	// a page is captured in a desktop window of this size, and an email
	// grows up to reportEmailMaxWidth wide when its content is wider than 600
	reportPageWidth     = 1280
	reportPageHeight    = 800
	reportEmailMaxWidth = 1000
	// reportScreenshotBudget is the time all captures of a report share, and
	// reportScreenshotBudgetPerTemplate is added for each template after the
	// first one
	reportScreenshotBudget            = 60 * time.Second
	reportScreenshotBudgetPerTemplate = 10 * time.Second
	reportScreenshotMaxBudget         = reportScreenshotBudget + (reportScreenshotMaxTemplates-1)*reportScreenshotBudgetPerTemplate
	// reportScreenshotMaxBytes caps the screenshots in one report, so the
	// report PDF stays small enough to send by email
	reportScreenshotMaxBytes = 8 << 20
	// reportScreenshotMaxTemplates is the most pool templates captured
	reportScreenshotMaxTemplates = 10
	// reportScreenshotParallel is the most screenshots taken at the same
	// time, each in its own tab
	reportScreenshotParallel = 4
)

// reportScreenshotWait is the extra wait of a page screenshot from the
// install option, 0 when it is not set or not valid
func (c *Campaign) reportScreenshotWait(ctx context.Context) time.Duration {
	if c.OptionService == nil {
		return 0
	}
	opt, err := c.OptionService.GetOptionWithoutAuth(ctx, data.OptionKeyReportScreenshotWait)
	if err != nil || opt == nil {
		return 0
	}
	n, err := strconv.Atoi(opt.Value.String())
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(min(n, data.ReportScreenshotWaitMaxSeconds)) * time.Second
}

// reportScreenshotWants is the set of screenshots a capture takes.
type reportScreenshotWants struct {
	email, before, landing, after bool
}

func (w reportScreenshotWants) any() bool {
	return w.email || w.before || w.landing || w.after
}

func (w reportScreenshotWants) or(o reportScreenshotWants) reportScreenshotWants {
	return reportScreenshotWants{
		email:   w.email || o.email,
		before:  w.before || o.before,
		landing: w.landing || o.landing,
		after:   w.after || o.after,
	}
}

// reportListStagePattern matches the stage fields of a TemplateScreenshots
// entry. The word end keeps ".Email" from matching ".EmailScreenshot".
var reportListStagePattern = regexp.MustCompile(`\.(Email|BeforeLandingPage|LandingPage|AfterLandingPage)\b`)

// reportScreenshotsWanted reads which screenshots a report template uses.
// single is the four fields filled from the first template, matched with
// their leading dot so ".LandingPageScreenshot" does not match inside
// ".BeforeLandingPageScreenshot". listUsed tells whether the template uses
// .TemplateScreenshots, and list is the stages it reads from its entries.
func reportScreenshotsWanted(content string) (single reportScreenshotWants, list reportScreenshotWants, listUsed bool) {
	single = reportScreenshotWants{
		email:   strings.Contains(content, ".EmailScreenshot"),
		before:  strings.Contains(content, ".BeforeLandingPageScreenshot"),
		landing: strings.Contains(content, ".LandingPageScreenshot"),
		after:   strings.Contains(content, ".AfterLandingPageScreenshot"),
	}
	if !strings.Contains(content, ".TemplateScreenshots") {
		return single, list, false
	}
	for _, m := range reportListStagePattern.FindAllStringSubmatch(content, -1) {
		switch m[1] {
		case "Email":
			list.email = true
		case "BeforeLandingPage":
			list.before = true
		case "LandingPage":
			list.landing = true
		case "AfterLandingPage":
			list.after = true
		}
	}
	return single, list, true
}

// reportScreenshotsFor returns the screenshots to take of the pool template
// at index i, and false when that template is not captured at all. The first
// template serves the single fields and the list, every later one only the
// list, and no more than reportScreenshotMaxTemplates are captured.
func reportScreenshotsFor(i int, single reportScreenshotWants, list reportScreenshotWants, listUsed bool) (reportScreenshotWants, bool) {
	if i >= reportScreenshotMaxTemplates {
		return reportScreenshotWants{}, false
	}
	if i == 0 {
		want := single.or(list)
		return want, want.any() || listUsed
	}
	return list, listUsed
}

// reportCaptureJob is one screenshot of a report, uri is its JPEG data URI
// once taken.
type reportCaptureJob struct {
	what string
	html string
	opts remotebrowser.CaptureOptions
	uri  string
}

var errReportScreenshotBudget = errors.New("time budget used up")

// runReportCaptures takes the screenshots of jobs with capture, up to parallel
// at a time. No capture starts once the screenshots taken reach maxBytes, so
// at most maxBytes and the captures running are held in memory. Then maxBytes
// is applied again in job order, which leaves out a screenshot that finished
// past it. When the limit is reached, which jobs started before it depends on
// the order the captures finished in. A job that is skipped or fails keeps an
// empty uri.
func runReportCaptures(
	jobs []*reportCaptureJob,
	parallel int,
	maxBytes int,
	logger *zap.SugaredLogger,
	capture func(job *reportCaptureJob) ([]byte, error),
) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	var takenBytes atomic.Int64
	for _, job := range jobs {
		slots <- struct{}{}
		wg.Add(1)
		go func(job *reportCaptureJob) {
			defer wg.Done()
			defer func() { <-slots }()
			if takenBytes.Load() >= int64(maxBytes) {
				logger.Warnw("report screenshot skipped, size limit reached", "capture", job.what)
				return
			}
			jpeg, err := capture(job)
			if err != nil {
				logger.Warnw("report screenshot not taken", "capture", job.what, "error", err)
				return
			}
			job.uri = "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpeg)
			takenBytes.Add(int64(len(job.uri)))
		}(job)
	}
	wg.Wait()

	total := 0
	for _, job := range jobs {
		if job.uri == "" {
			continue
		}
		if total+len(job.uri) > maxBytes {
			logger.Warnw("report screenshot left out, size limit reached", "capture", job.what)
			job.uri = ""
			continue
		}
		total += len(job.uri)
	}
}

// reportTemplateLocation returns the domain and path the links of a campaign
// template point at, example.test when it has no domain
func reportTemplateLocation(tmpl *model.CampaignTemplate) (domainName string, urlPath string) {
	domainName = "example.test"
	if tmpl.Domain != nil {
		if n, err := tmpl.Domain.Name.Get(); err == nil {
			domainName = n.String()
		}
	}
	urlPath = "/"
	if p, err := tmpl.URLPath.Get(); err == nil && p.String() != "" {
		urlPath = p.String()
	}
	return domainName, urlPath
}

// attachReportTemplates fills the templates of the campaign's template pool,
// up to model.MaxCampaignTemplates, with the name, domain, sender and subject
// of each, and the top level Domain, EmailFrom and EmailSubject from the first.
// It reads the database only, so it does not depend on the screenshots. A
// template that can not be read keeps its number with the rest left empty.
func (c *Campaign) attachReportTemplates(
	ctx context.Context,
	session *model.Session,
	campaign *model.Campaign,
	rd *model.ReportData,
) {
	pool, err := c.templatePool(ctx, campaign)
	if err != nil {
		c.Logger.Warnw("failed to load campaign templates for report", "error", err)
		return
	}
	rd.TemplateCount = len(pool)
	if len(pool) > model.MaxCampaignTemplates {
		pool = pool[:model.MaxCampaignTemplates]
	}
	for i, templateID := range pool {
		entry := model.ReportCampaignTemplate{Number: i + 1}
		tmpl, err := c.CampaignTemplateService.GetByID(
			ctx,
			session,
			&templateID,
			&repository.CampaignTemplateOption{WithDomain: true, WithEmail: true},
		)
		if err != nil {
			c.Logger.Warnw("failed to load campaign template for report", "error", err)
			rd.Templates = append(rd.Templates, entry)
			continue
		}
		if n, nErr := tmpl.Name.Get(); nErr == nil {
			entry.Name = n.String()
		}
		domainName, urlPath := reportTemplateLocation(tmpl)
		if tmpl.Domain != nil {
			entry.Domain = domainName
		}
		if tmpl.Email != nil {
			if from, fromErr := tmpl.Email.MailHeaderFrom.Get(); fromErr == nil {
				entry.EmailFrom = from.String()
			}
			subject, subjectErr := c.TemplateService.CreateMailSubjectForReport(tmpl.Email, domainName, urlPath)
			if subjectErr != nil {
				c.Logger.Warnw("failed to render email subject for report", "error", subjectErr)
			} else {
				entry.EmailSubject = subject
			}
		}
		rd.Templates = append(rd.Templates, entry)
	}
	if len(rd.Templates) > 0 {
		rd.Domain = rd.Templates[0].Domain
		rd.EmailFrom = rd.Templates[0].EmailFrom
		rd.EmailSubject = rd.Templates[0].EmailSubject
	}
}

// attachReportScreenshots captures the email and pages of the campaign's
// templates, rendered with a fake recipient, and adds them to rd as JPEG data
// URIs. The first template fills the four single fields, and every template
// in the pool, up to reportScreenshotMaxTemplates, fills TemplateScreenshots.
// Only the screenshots the report template uses are taken, up to
// reportScreenshotParallel at a time, and the browser is only launched when
// there is something to capture.
//
// A stage served by an AiTM proxy is not captured, as it has no content of
// its own and capturing it would mean loading the real site it proxies.
//
// Screenshots are best effort: a missing template, email or page, or a failed
// render or capture, only leaves that screenshot empty, and never fails the
// report.
//
// Each template is shown in its template language only. The email and pages
// of its language rows get no screenshots in v1.
func (c *Campaign) attachReportScreenshots(
	ctx context.Context,
	session *model.Session,
	campaign *model.Campaign,
	reportTemplateContent string,
	rd *model.ReportData,
	rb *reportBrowser,
) {
	single, list, listUsed := reportScreenshotsWanted(reportTemplateContent)
	if !single.any() && !listUsed {
		return
	}

	pool, err := c.templatePool(ctx, campaign)
	if err != nil {
		c.Logger.Warnw("failed to load campaign templates for report screenshots", "error", err)
		return
	}
	var companyID *uuid.UUID
	if id, idErr := campaign.CompanyID.Get(); idErr == nil {
		companyID = &id
	}
	// without the domain list, requests to the campaign domains could not be
	// kept from the live server, so no screenshots are taken
	names, err := c.DomainService.DomainRepository.GetAllNames(ctx)
	if err != nil {
		c.Logger.Warnw("failed to load domains for report screenshots", "error", err)
		return
	}
	assets := newReportAssets(c.DomainService.AssetService.RootFolder, names, companyID)

	// the wanted emails and pages of every template are rendered first, then
	// captured below, up to reportScreenshotParallel at a time
	var jobs []*reportCaptureJob
	// the same content captured the same way is taken once, as templates in
	// a pool often share an email or a page
	jobByKey := map[string]*reportCaptureJob{}
	addJob := func(what string, html string, opts remotebrowser.CaptureOptions) *reportCaptureJob {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d %t\n%s", opts.Width, opts.DisableScripts, html)))
		key := hex.EncodeToString(sum[:])
		if job, ok := jobByKey[key]; ok {
			return job
		}
		job := &reportCaptureJob{what: what, html: html, opts: opts}
		jobByKey[key] = job
		jobs = append(jobs, job)
		return job
	}

	// an email is captured 600px wide like a typical mail client, wider up
	// to reportEmailMaxWidth when its content is, with scripts off as mail
	// clients do not run them, and starts short so a short email is not
	// padded. A page is captured in a desktop window, so it shows its desktop
	// layout, and the report scales it down to fit.
	extraWait := c.reportScreenshotWait(ctx)
	emailCapture := remotebrowser.CaptureOptions{
		Width:          600,
		Height:         150,
		MaxWidth:       reportEmailMaxWidth,
		MaxHeight:      reportScreenshotMaxHeight,
		DisableScripts: true,
	}
	pageCapture := remotebrowser.CaptureOptions{
		Width:     reportPageWidth,
		Height:    reportPageHeight,
		MaxHeight: reportScreenshotMaxHeight,
		ExtraWait: extraWait,
	}
	emailCapture.Local = assets.lookup
	pageCapture.Local = assets.lookup
	emailCapture.LocalHost = assets.isLocalHost
	pageCapture.LocalHost = assets.isLocalHost

	// the capture jobs of one template, nil where a stage is not captured
	type reportTemplateJobs struct {
		number                        int
		name                          string
		loaded                        bool
		email, before, landing, after *reportCaptureJob
	}

	// prepareTemplate renders the wanted email and pages of one template
	prepareTemplate := func(number int, templateID uuid.UUID, want reportScreenshotWants) reportTemplateJobs {
		t := reportTemplateJobs{number: number}
		tmpl, err := c.CampaignTemplateService.GetByID(
			ctx,
			session,
			&templateID,
			&repository.CampaignTemplateOption{
				WithDomain:            true,
				WithEmail:             want.email || want.before || want.landing || want.after,
				WithBeforeLandingPage: want.before,
				WithLandingPage:       want.landing,
				WithAfterLandingPage:  want.after,
			},
		)
		if err != nil {
			c.Logger.Warnw("failed to load campaign template for report screenshots", "error", err)
			return t
		}
		t.loaded = true
		if n, nErr := tmpl.Name.Get(); nErr == nil {
			t.name = n.String()
		}
		// links and asset URLs point at the template domain, and its requests
		// are answered from the asset folder, as the public server serves them
		domainName, urlPath := reportTemplateLocation(tmpl)

		if want.email && tmpl.Email != nil {
			emailHTML, mailErr := c.reportEmailHTML(ctx, session, tmpl.Email, companyID, domainName, urlPath)
			if mailErr != nil {
				c.Logger.Warnw("failed to render email for report screenshot", "error", mailErr)
			} else {
				t.email = addJob(fmt.Sprintf("template %d email", number), emailHTML, emailCapture)
			}
		}
		preparePage := func(name string, wanted bool, page *model.Page) *reportCaptureJob {
			if !wanted || page == nil {
				return nil
			}
			pageBuf, pageErr := c.TemplateService.CreatePageMockForReport(ctx, page, tmpl.Email, domainName, urlPath)
			if pageErr != nil {
				c.Logger.Warnw("failed to render page for report screenshot", "page", name, "error", pageErr)
				return nil
			}
			pageHTML := withBaseURL(pageBuf.String(), "https://"+domainName+urlPath)
			return addJob(fmt.Sprintf("template %d %s", number, name), pageHTML, pageCapture)
		}
		t.before = preparePage("before landing page", want.before, tmpl.BeforeLandingePage)
		t.landing = preparePage("landing page", want.landing, tmpl.LandingPage)
		t.after = preparePage("after landing page", want.after, tmpl.AfterLandingPage)
		return t
	}

	var templates []reportTemplateJobs
	for i, templateID := range pool {
		want, ok := reportScreenshotsFor(i, single, list, listUsed)
		if !ok {
			break
		}
		templates = append(templates, prepareTemplate(i+1, templateID, want))
	}

	// every capture has its own time limit, and all captures together share
	// one budget, so a slow or stuck page can not use up the time the report
	// itself needs. The budget grows with the templates captured.
	budget := reportScreenshotBudget
	if listUsed {
		budget += time.Duration(len(templates)-1) * reportScreenshotBudgetPerTemplate
	}
	// the extra wait of every page, as they run reportScreenshotParallel at a
	// time
	if extraWait > 0 {
		pages := 0
		for _, job := range jobs {
			if job.opts.ExtraWait > 0 {
				pages++
			}
		}
		rounds := (pages + reportScreenshotParallel - 1) / reportScreenshotParallel
		budget += time.Duration(rounds) * extraWait
	}
	// the extra wait never makes a report take longer than the most
	// templates already could, so the PDF still fits the route's time limit
	budget = min(budget, reportScreenshotMaxBudget)
	budgetEnd := time.Now().Add(budget)
	var s *remotebrowser.Session
	if len(jobs) > 0 {
		s = rb.forScreenshots()
	}
	if s != nil {
		runReportCaptures(jobs, reportScreenshotParallel, reportScreenshotMaxBytes, c.Logger, func(job *reportCaptureJob) ([]byte, error) {
			// counted when the capture starts, and leaving room for the
			// capture to close
			remaining := time.Until(budgetEnd) - remotebrowser.CaptureCloseTimeout
			if remaining <= 0 {
				return nil, errReportScreenshotBudget
			}
			opts := job.opts
			opts.Timeout = min(reportScreenshotTimeout+opts.ExtraWait, remaining)
			return s.Capture(job.html, opts)
		})
	}
	uriOf := func(job *reportCaptureJob) string {
		if job == nil {
			return ""
		}
		return job.uri
	}

	for i, t := range templates {
		shots := model.ReportTemplateScreenshots{
			Number:            t.number,
			Name:              t.name,
			Email:             uriOf(t.email),
			BeforeLandingPage: uriOf(t.before),
			LandingPage:       uriOf(t.landing),
			AfterLandingPage:  uriOf(t.after),
		}
		// the domain, sender and subject are read for every template, with or
		// without a screenshot
		if i < len(rd.Templates) {
			shots.Domain = rd.Templates[i].Domain
			shots.EmailFrom = rd.Templates[i].EmailFrom
			shots.EmailSubject = rd.Templates[i].EmailSubject
		}
		if i == 0 && t.loaded {
			if single.email {
				rd.EmailScreenshot = shots.Email
			}
			if single.before {
				rd.BeforeLandingPageScreenshot = shots.BeforeLandingPage
			}
			if single.landing {
				rd.LandingPageScreenshot = shots.LandingPage
			}
			if single.after {
				rd.AfterLandingPageScreenshot = shots.AfterLandingPage
			}
		}
		// a template that failed to load is kept in the list, so the report
		// can tell its screenshots are missing
		if listUsed {
			rd.TemplateScreenshots = append(rd.TemplateScreenshots, shots)
		}
	}
}

// reportEmailHTML renders the email body for a report screenshot with its
// inline attachments shown in place of their cid: references.
func (c *Campaign) reportEmailHTML(
	ctx context.Context,
	session *model.Session,
	email *model.Email,
	companyID *uuid.UUID,
	domainName string,
	urlPath string,
) (string, error) {
	body, err := c.TemplateService.CreateMailBodyForReport(email, domainName, urlPath)
	if err != nil {
		return "", err
	}
	emailID, err := email.ID.Get()
	if err != nil {
		return body, nil
	}
	// loaded the same way sending does, so only attachments the campaign
	// company can use are included
	withAttachments, err := c.MailService.GetByID(ctx, session, &emailID, companyID)
	if err != nil {
		c.Logger.Warnw("failed to load email attachments for report screenshot", "error", err)
		return body, nil
	}
	images := map[string][]byte{}
	for _, ea := range withAttachments.Attachments {
		if !ea.IsInline || ea.Attachment == nil {
			continue
		}
		p, pErr := c.MailService.AttachmentService.GetPath(ea.Attachment)
		if pErr != nil {
			continue
		}
		content, rErr := readFileLimited(p, reportAssetMaxSize)
		if rErr != nil {
			continue
		}
		if embedded, eErr := ea.Attachment.EmbeddedContent.Get(); eErr == nil && embedded {
			// a templated inline attachment is rendered like the body
			asEmail := *email
			asEmail.Content = nullable.NewNullableWithValue(*vo.NewUnsafeOptionalString1MB(string(content)))
			rendered, tErr := c.TemplateService.CreateMailBodyForReport(&asEmail, domainName, urlPath)
			if tErr != nil {
				continue
			}
			content = []byte(rendered)
		}
		images[filepath.Base(p)] = content
	}
	return withInlineImages(body, images), nil
}

// reportSkippedTestCampaign is why the automatic report of a test campaign is
// not sent, shown in the delivery log and the campaign events
const reportSkippedTestCampaign = "test campaigns are only sent with Send Report"

const defaultReportEmailSubject = "Campaign report: {{.CampaignName}}"
const defaultReportEmailBody = "<p>The {{if .IsTraining}}awareness training{{else}}phishing simulation{{end}} report for <strong>{{.CampaignName}}</strong> is attached.</p>"

// renderReportEmailField renders a report email subject or body template with the
// given data. on a parse or execute error it logs and falls back to the default
// template so delivery is never blocked by a malformed custom template.
func renderReportEmailField(c *Campaign, tmplStr string, fallback string, data any) string {
	render := func(s string) (string, error) {
		t, err := template.New("reportEmail").Funcs(TemplateFuncs()).Parse(s)
		if err != nil {
			return "", err
		}
		var b bytes.Buffer
		if err := t.Execute(&b, data); err != nil {
			return "", err
		}
		return b.String(), nil
	}
	out, err := render(tmplStr)
	if err != nil {
		c.Logger.Warnw("failed to render report email template, using default", "error", err)
		if out, err = render(fallback); err != nil {
			return ""
		}
	}
	return out
}

// reportPDFFilename names a report PDF after the <title> of its rendered
// HTML, with suffix added after the title when not empty. A report without a
// title is named report.
func reportPDFFilename(htmlContent, suffix string) string {
	name := sanitizeReportFilenameOr(reportHTMLTitle(htmlContent), "report")
	if suffix != "" {
		name += " " + suffix
	}
	return name + ".pdf"
}

// reportHTMLTitle returns the text of the page <title> of a report, white
// space collapsed. A <title> inside an inline <svg> names the image, not the
// page, so it is skipped.
func reportHTMLTitle(htmlContent string) string {
	z := html.NewTokenizer(strings.NewReader(htmlContent))
	svgDepth := 0
	for {
		switch z.Next() {
		case html.ErrorToken:
			return ""
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "svg" && svgDepth > 0 {
				svgDepth--
			}
		case html.StartTagToken:
			name, _ := z.TagName()
			switch {
			case string(name) == "svg":
				svgDepth++
			case string(name) == "title" && svgDepth == 0:
				// a title holds text only, so the next token is its text
				if z.Next() != html.TextToken {
					return ""
				}
				return strings.Join(strings.Fields(string(z.Text())), " ")
			}
		}
	}
}

// sanitizeReportFilenameOr removes characters that are unsafe in filenames
// and returns fallback for a name left empty
func sanitizeReportFilenameOr(name, fallback string) string {
	replacer := strings.NewReplacer(
		"/", "-", "\\", "-", ":", "-", "*", "-",
		"?", "-", "\"", "-", "<", "-", ">", "-", "|", "-",
	)
	safe := strings.TrimSpace(replacer.Replace(name))
	if safe == "" {
		return fallback
	}
	return safe
}

// resolveEffectiveReportConfig merges a company config with the global default
// config. the enabled and send-on-finish decisions always come from the company
// config; each delivery field uses the company value when set, otherwise the
// global default.
func resolveEffectiveReportConfig(company, global *model.CompanyReportConfig) *model.CompanyReportConfig {
	uuidSet := func(v nullable.Nullable[uuid.UUID]) bool { return v.IsSpecified() && !v.IsNull() }
	emailSet := func(v nullable.Nullable[vo.Email]) bool { return v.IsSpecified() && !v.IsNull() }
	strSet := func(v nullable.Nullable[string]) bool {
		return v.IsSpecified() && !v.IsNull() && strings.TrimSpace(v.MustGet()) != ""
	}

	eff := &model.CompanyReportConfig{
		Enabled:             company.Enabled,
		SendOnFinish:        company.SendOnFinish,
		RecipientGroupID:    company.RecipientGroupID,
		SMTPConfigurationID: company.SMTPConfigurationID,
		SenderEmail:         company.SenderEmail,
		EmailSubject:        company.EmailSubject,
		EmailBody:           company.EmailBody,
	}
	if global == nil {
		return eff
	}
	if !uuidSet(eff.RecipientGroupID) {
		eff.RecipientGroupID = global.RecipientGroupID
	}
	if !uuidSet(eff.SMTPConfigurationID) {
		eff.SMTPConfigurationID = global.SMTPConfigurationID
	}
	if !emailSet(eff.SenderEmail) {
		eff.SenderEmail = global.SenderEmail
	}
	if !strSet(eff.EmailSubject) {
		eff.EmailSubject = global.EmailSubject
	}
	if !strSet(eff.EmailBody) {
		eff.EmailBody = global.EmailBody
	}
	return eff
}

// SendCampaignReport renders the campaign report PDF and emails it to the
// company's configured recipient group using the configured SMTP. when onDemand
// is false the send is treated as the automatic on close delivery and silently
// skips when the company has not enabled it; when onDemand is true the caller
// receives an error explaining why delivery is not possible. a test campaign
// is never sent on close, the skip is written to the delivery log and the
// campaign events.
func (c *Campaign) SendCampaignReport(
	ctx context.Context,
	session *model.Session,
	campaignID *uuid.UUID,
	onDemand bool,
) (err error) {
	ae := NewAuditEvent("Campaign.SendCampaignReport", session)
	defer c.auditDone(ae, &err)
	ae.Details["campaignId"] = campaignID.String()
	isAuthorized, authErr := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if authErr != nil && !errors.Is(authErr, errs.ErrAuthorizationFailed) {
		c.LogAuthError(authErr)
		return errs.Wrap(authErr)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// a program's hidden campaigns report through the program only
	if err := c.rejectProgramCampaign(ctx, campaignID); err != nil {
		return err
	}
	// global PDF report generation must be enabled
	opt, _ := c.OptionService.GetOptionWithoutAuth(ctx, data.OptionKeyReportPDFEnabled)
	if opt == nil || opt.Value.String() != "true" {
		if onDemand {
			return errs.NewCustomError(errors.New("PDF report generation is not enabled"))
		}
		return nil
	}
	// load the campaign to resolve its company
	campaign, err := c.CampaignRepository.GetByID(ctx, campaignID, &repository.CampaignOption{WithCompany: true})
	if err != nil {
		return errs.Wrap(err)
	}
	var companyIDPtr *uuid.UUID
	if cid, cErr := campaign.CompanyID.Get(); cErr == nil {
		companyIDPtr = &cid
	}
	// the enable decision is per company: the company must have its own config
	companyConfig, err := c.CompanyReportConfigRepository.GetByCompanyID(ctx, companyIDPtr)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if onDemand {
				return errs.NewCustomError(errors.New("report delivery is not configured for this company"))
			}
			return nil
		}
		return errs.Wrap(err)
	}
	if !companyConfig.Enabled {
		if onDemand {
			return errs.NewCustomError(errors.New("report delivery is not enabled for this company"))
		}
		return nil
	}
	// for the automatic path the company must have opted into on close delivery
	if !onDemand && !companyConfig.SendOnFinish {
		return nil
	}
	// committed to attempting delivery from here: audit the outcome on every path
	deliveryOutcome := "failed"
	defer func() {
		ae.Details["outcome"] = deliveryOutcome
		ae.Details["onDemand"] = onDemand
		switch {
		case err != nil:
			c.AuditLogFailed(ae, err)
		case deliveryOutcome == "skipped":
			c.AuditLogAuthorized(ae)
		case deliveryOutcome != "sent":
			// a path that stops without an error, such as an empty recipient
			// group on an automatic send
			c.AuditLogFailed(ae, errs.NewCustomError(errors.New("report not delivered")))
		default:
			c.AuditLogAuthorized(ae)
		}
	}()
	// the global config supplies default delivery fields the company has not set
	var globalConfig *model.CompanyReportConfig
	if g, gErr := c.CompanyReportConfigRepository.GetByCompanyID(ctx, nil); gErr == nil {
		globalConfig = g
	} else if !errors.Is(gErr, gorm.ErrRecordNotFound) {
		return errs.Wrap(gErr)
	}
	config := resolveEffectiveReportConfig(companyConfig, globalConfig)

	trigger := "on_finish"
	if onDemand {
		trigger = "on_demand"
	}
	campaignName := ""
	if n, nErr := campaign.Name.Get(); nErr == nil {
		campaignName = n.String()
	}
	// filled in once the effective config is validated and resolved; the log
	// closure reads them by reference so it can record partial failures too
	groupName := ""
	senderEmailStr := ""
	// writeReportSendLog records the outcome of this delivery attempt. logging must
	// never break delivery, so its own failure is only logged.
	writeReportSendLog := func(status string, recipients []string, sendErr error) {
		errMsg := ""
		if sendErr != nil {
			errMsg = sendErr.Error()
		}
		logRow := &model.ReportSendLog{
			CompanyID:      nullableUUIDPtr(companyIDPtr),
			CampaignID:     nullable.NewNullableWithValue(*campaignID),
			CampaignName:   campaignName,
			GroupName:      groupName,
			Trigger:        trigger,
			Status:         status,
			RecipientCount: len(recipients),
			Recipients:     strings.Join(recipients, ", "),
			SenderEmail:    senderEmailStr,
			ErrorMessage:   errMsg,
		}
		if _, logErr := c.ReportSendLogRepository.Insert(ctx, logRow); logErr != nil {
			c.Logger.Errorw("failed to write report send log", "error", logErr, "campaignID", campaignID.String())
		}
	}

	// resolveGroupName looks up the recipient group name now so the log keeps it
	// even if the group is deleted later. an empty name means the group no
	// longer exists.
	resolveGroupName := func(groupID uuid.UUID) string {
		group, gErr := c.RecipientGroupRepository.GetByID(ctx, &groupID, &repository.RecipientGroupOption{})
		if gErr != nil || group == nil {
			return ""
		}
		if n, nErr := group.Name.Get(); nErr == nil {
			return n.String()
		}
		return ""
	}

	// a test campaign is never sent on close, only on demand. the skip is
	// written to the delivery log and the campaign events so it can be seen.
	// it comes before the config check, as nothing is sent whatever the config
	if isTest, tErr := campaign.IsTest.Get(); !onDemand && tErr == nil && isTest {
		deliveryOutcome = "skipped"
		if groupID, gErr := config.RecipientGroupID.Get(); gErr == nil {
			groupName = resolveGroupName(groupID)
		}
		if sender, sErr := config.SenderEmail.Get(); sErr == nil {
			senderEmailStr = sender.String()
		}
		writeReportSendLog("skipped", nil, errors.New(reportSkippedTestCampaign))
		if eErr := c.saveCampaignEvent(
			ctx,
			campaignID,
			data.EVENT_CAMPAIGN_INFO,
			"Automatic report skipped: "+reportSkippedTestCampaign,
		); eErr != nil {
			c.Logger.Errorw("failed to save report skipped event", "error", eErr, "campaignID", campaignID.String())
		}
		return nil
	}

	// the effective config must be complete enough to deliver
	if err := config.Validate(); err != nil {
		writeReportSendLog("failed", nil, err)
		if onDemand {
			return errs.Wrap(err)
		}
		c.Logger.Warnw("skipping automatic report delivery, config incomplete", "error", err, "campaignID", campaignID.String())
		return nil
	}
	configID := companyConfig.ID.MustGet()
	groupID := config.RecipientGroupID.MustGet()
	smtpConfigID := config.SMTPConfigurationID.MustGet()
	senderEmail := config.SenderEmail.MustGet()
	senderEmailStr = senderEmail.String()

	groupName = resolveGroupName(groupID)

	// build the report and render it to PDF, on one browser launch
	rb := newReportBrowser(ctx, c.RemoteBrowserExecPath, c.Logger)
	defer rb.close()
	htmlContent, reportData, _, err := c.buildReportHTMLWithData(ctx, session, campaignID, rb)
	if err != nil {
		writeReportSendLog("failed", nil, fmt.Errorf("failed to build report: %w", err))
		return errs.Wrap(err)
	}
	pdfBytes, err := rb.renderPDF(htmlContent)
	// the browser is not needed while the email is sent
	rb.close()
	if err != nil {
		c.Logger.Errorw("failed to render report PDF", "error", err)
		writeReportSendLog("failed", nil, fmt.Errorf("failed to render report PDF: %w", err))
		if onDemand {
			return reportPDFError(err)
		}
		return errs.Wrap(err)
	}
	// load the smtp configuration to send through
	smtpConfig, err := c.SMTPConfigService.GetByID(
		ctx,
		session,
		&smtpConfigID,
		&repository.SMTPConfigurationOption{WithHeaders: true},
	)
	if err != nil {
		c.Logger.Errorw("failed to load smtp configuration for report", "error", err)
		writeReportSendLog("failed", nil, fmt.Errorf("smtp configuration unavailable: %w", err))
		return errs.Wrap(err)
	}
	// resolve the recipients of the group; the group may have been deleted
	recipientResult, err := c.RecipientGroupRepository.GetRecipientsByGroupID(
		ctx,
		&groupID,
		&repository.RecipientOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get report recipients", "error", err)
		writeReportSendLog("failed", nil, errors.New("the configured recipient group is unavailable"))
		if onDemand {
			return errs.NewCustomError(errors.New("the configured recipient group is unavailable, it may have been deleted"))
		}
		return nil
	}
	toEmails := []string{}
	for _, r := range recipientResult.Rows {
		if email, eErr := r.Email.Get(); eErr == nil {
			toEmails = append(toEmails, email.String())
		}
	}
	if len(toEmails) == 0 {
		writeReportSendLog("failed", nil, errors.New("the recipient group has no recipients"))
		if onDemand {
			return errs.NewCustomError(errors.New("the selected recipient group has no recipients"))
		}
		c.Logger.Warnw("skipping report delivery, recipient group is empty", "groupID", groupID.String())
		return nil
	}
	// build the report email with the PDF attached
	filename := reportPDFFilename(htmlContent, "")
	m := mail.NewMsg(mail.WithNoDefaultUserAgent())
	if err := m.EnvelopeFrom(senderEmail.String()); err != nil {
		if onDemand {
			return errs.NewCustomError(fmt.Errorf("the report sender email address is invalid: %w", err))
		}
		return errs.Wrap(err)
	}
	// message id from the sending domain so the host is not leaked
	setMessageIDFromAddress(m, senderEmail.String())
	if err := m.From(senderEmail.String()); err != nil {
		if onDemand {
			return errs.NewCustomError(fmt.Errorf("the report sender email address is invalid: %w", err))
		}
		return errs.Wrap(err)
	}
	if err := m.To(toEmails...); err != nil {
		if onDemand {
			return errs.NewCustomError(fmt.Errorf("a report recipient email address is invalid: %w", err))
		}
		return errs.Wrap(err)
	}
	// report delivery has no phishing recipient context, so custom headers are sent
	// verbatim but still sanitized against header injection
	applyCustomSMTPHeaders(m, smtpConfig.Headers, nil, nil, c.Logger)
	// the subject and body are configurable and support the same variables and
	// template functions as the report template (e.g. {{.CompanyName}},
	// {{.CampaignName}}, dates and stats), with defaults when empty
	subjectTmpl := defaultReportEmailSubject
	if config.EmailSubject.IsSpecified() && !config.EmailSubject.IsNull() {
		if v := config.EmailSubject.MustGet(); strings.TrimSpace(v) != "" {
			subjectTmpl = v
		}
	}
	bodyTmpl := defaultReportEmailBody
	if config.EmailBody.IsSpecified() && !config.EmailBody.IsNull() {
		if v := config.EmailBody.MustGet(); strings.TrimSpace(v) != "" {
			bodyTmpl = v
		}
	}
	// the subject is a plain text mail header, so it uses the raw data; the body is
	// text/html, so it uses the escaped data like the report itself.
	subject := renderReportEmailField(c, subjectTmpl, defaultReportEmailSubject, reportData)
	body := renderReportEmailField(c, bodyTmpl, defaultReportEmailBody, htmlEscapeReportData(reportData))
	m.Subject(subject)
	m.SetBodyString("text/html", body)
	if err := m.AttachReader(filename, bytes.NewReader(pdfBytes)); err != nil {
		return errs.Wrap(err)
	}
	if err := c.SMTPConfigService.SendMessages(ctx, smtpConfig, m); err != nil {
		c.Logger.Errorw("failed to send report email", "error", err)
		writeReportSendLog("failed", toEmails, err)
		if onDemand {
			return errs.NewCustomError(fmt.Errorf("could not send the report email, check the SMTP configuration: %w", err))
		}
		return errs.Wrap(err)
	}
	writeReportSendLog("sent", toEmails, nil)
	deliveryOutcome = "sent"
	ae.Details["recipients"] = len(toEmails)
	// record when the report was last delivered; the audit event is emitted by the
	// deferred outcome handler
	if err := c.CompanyReportConfigRepository.UpdateLastSentAt(ctx, &configID); err != nil {
		c.Logger.Errorw("failed to update report last sent at", "error", err, "campaignID", campaignID.String())
	}

	return nil
}

// nullableUUIDPtr converts a possibly nil uuid pointer into a nullable value
func nullableUUIDPtr(id *uuid.UUID) nullable.Nullable[uuid.UUID] {
	if id == nil {
		return nullable.NewNullNullable[uuid.UUID]()
	}
	return nullable.NewNullableWithValue(*id)
}

func buildReportData(
	campaignName string,
	companyName string,
	campaign *model.Campaign,
	stats *model.CampaignResultView,
	recipients []model.ReportRecipient,
	groups []model.CampaignGroupStat,
	groupsBy string,
	departmentGroups []model.CampaignGroupStat,
	positionGroups []model.CampaignGroupStat,
) *model.ReportData {
	isTrainingReport := false
	if v, err := campaign.IsTraining.Get(); err == nil {
		isTrainingReport = v
	}
	total := stats.Recipients
	rate := func(count int64) float64 {
		if total == 0 {
			return 0
		}
		return float64(count) / float64(total) * 100
	}
	pct := func(count int64) string {
		return fmt.Sprintf("%.0f", rate(count))
	}
	relPct := func(numerator, denominator int64) string {
		if denominator == 0 {
			return "0"
		}
		return fmt.Sprintf("%.0f", float64(numerator)/float64(denominator)*100)
	}
	// every report date is in the install time zone, so a downloaded and an
	// emailed report show the same dates
	loc := InstallLocation()
	formatDate := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.In(loc).Format("2006-01-02")
	}
	var startDate, endDate, closedAt string
	var startUnix, endUnix, closedUnix int64
	if v, err := campaign.SendStartAt.Get(); err == nil {
		startDate = formatDate(&v)
		startUnix = v.Unix()
	}
	if v, err := campaign.SendEndAt.Get(); err == nil {
		endDate = formatDate(&v)
		endUnix = v.Unix()
	}
	if v, err := campaign.ClosedAt.Get(); err == nil {
		closedAt = formatDate(&v)
		closedUnix = v.Unix()
	}
	now := time.Now()
	return &model.ReportData{
		CampaignName:           campaignName,
		CompanyName:            companyName,
		ReportDate:             now.In(loc).Format("January 2, 2006"),
		CampaignStartDate:      startDate,
		CampaignEndDate:        endDate,
		CampaignClosedAt:       closedAt,
		DeliveryStartUnix:      startUnix,
		DeliveryEndUnix:        endUnix,
		ClosedUnix:             closedUnix,
		ReportUnix:             now.Unix(),
		TotalTargets:           stats.Recipients,
		EmailsSent:             stats.EmailsSent,
		EmailsOpened:           stats.TrackingPixelLoaded,
		ResultClicked:          stats.WebsiteLoaded,
		ResultSubmitted:        stats.SubmittedData,
		ResultReported:         stats.Reported,
		ResultClickedPercent:   pct(stats.WebsiteLoaded),
		ResultSubmittedPercent: pct(stats.SubmittedData),
		ResultReportedPercent:  pct(stats.Reported),
		SentRate:               rate(stats.EmailsSent),
		OpenRate:               rate(stats.TrackingPixelLoaded),
		ClickRate:              rate(stats.WebsiteLoaded),
		SubmitRate:             rate(stats.SubmittedData),
		ReportRate:             rate(stats.Reported),
		OpenedOfSent:           relPct(stats.TrackingPixelLoaded, stats.EmailsSent),
		ClickedOfOpened:        relPct(stats.WebsiteLoaded, stats.TrackingPixelLoaded),
		SubmittedOfClicked:     relPct(stats.SubmittedData, stats.WebsiteLoaded),

		IsTraining:               isTrainingReport,
		TrainingStarted:          stats.TrainingStarted,
		TrainingCompleted:        stats.TrainingCompleted,
		TrainingStartedPercent:   pct(stats.TrainingStarted),
		TrainingCompletedPercent: pct(stats.TrainingCompleted),
		TrainingStartedRate:      rate(stats.TrainingStarted),
		TrainingCompletedRate:    rate(stats.TrainingCompleted),
		StartedOfOpened:          relPct(stats.TrainingStarted, stats.TrackingPixelLoaded),
		CompletedOfStarted:       relPct(stats.TrainingCompleted, stats.TrainingStarted),

		Recipients:       recipients,
		GroupsBy:         groupsBy,
		Groups:           toReportGroupStats(groups),
		DepartmentGroups: toReportGroupStats(departmentGroups),
		PositionGroups:   toReportGroupStats(positionGroups),
	}
}

// reportLanguageGroups returns the report's results by language. They are
// given only when the recipients are in more than one language, so the report
// of a campaign in one language is as before. An anonymous or anonymized
// campaign gets merged small groups and sizes only. A failed read leaves them
// out, the report is still made.
func (c *Campaign) reportLanguageGroups(
	ctx context.Context,
	campaignID *uuid.UUID,
	anonymous bool,
) []model.CampaignGroupStat {
	raw, err := c.CampaignRepository.GetGroupedResultStats(ctx, campaignID, repository.GroupedStatByLanguage)
	if err != nil {
		c.Logger.Warnw("failed to get language grouped stats for report", "error", err)
		return nil
	}
	if len(raw) < 2 {
		return nil
	}
	return sortLanguageGroupStats(groupStats(raw, anonymous))
}

// toReportGroupStats converts raw grouped counts to report rows with the
// percentage of each group that clicked, submitted and reported, already formatted.
func toReportGroupStats(groups []model.CampaignGroupStat) []model.ReportGroupStat {
	groupPct := func(count, total int) string {
		if count < 0 || total == 0 {
			return "" // withheld (homogeneous) or n/a
		}
		return fmt.Sprintf("%.0f", float64(count)/float64(total)*100)
	}
	groupRate := func(count, total int) float64 {
		if count < 0 {
			return -1 // withheld, like the count
		}
		if total == 0 {
			return 0
		}
		return float64(count) / float64(total) * 100
	}
	out := make([]model.ReportGroupStat, 0, len(groups))
	for _, g := range groups {
		out = append(out, model.ReportGroupStat{
			Group:                    g.Group,
			Total:                    g.Total,
			Clicked:                  g.Clicked,
			ClickedPercent:           groupPct(g.Clicked, g.Total),
			Submitted:                g.Submitted,
			SubmittedPercent:         groupPct(g.Submitted, g.Total),
			Reported:                 g.Reported,
			ReportedPercent:          groupPct(g.Reported, g.Total),
			TrainingStarted:          g.TrainingStarted,
			TrainingStartedPercent:   groupPct(g.TrainingStarted, g.Total),
			TrainingCompleted:        g.TrainingCompleted,
			TrainingCompletedPercent: groupPct(g.TrainingCompleted, g.Total),
			ClickedRate:              groupRate(g.Clicked, g.Total),
			SubmittedRate:            groupRate(g.Submitted, g.Total),
			ReportedRate:             groupRate(g.Reported, g.Total),
			TrainingStartedRate:      groupRate(g.TrainingStarted, g.Total),
			TrainingCompletedRate:    groupRate(g.TrainingCompleted, g.Total),
			Suppressed:               g.Suppressed,
		})
	}
	return out
}

// htmlEscapeReportData returns a copy of the report data with the externally
// supplied strings HTML escaped, for the HTML contexts (the rendered report and
// the html email body). text/template does not escape values, so this stops
// untrusted recipient fields (CSV, manual, or SCIM) and operator entered names
// from being interpreted as markup by the browser. The original is returned
// unescaped for plain text contexts such as the email subject header.
func htmlEscapeReportData(rd *model.ReportData) *model.ReportData {
	if rd == nil {
		return nil
	}
	cp := *rd
	cp.CampaignName = template.HTMLEscapeString(rd.CampaignName)
	cp.CompanyName = template.HTMLEscapeString(rd.CompanyName)
	cp.Recipients = make([]model.ReportRecipient, len(rd.Recipients))
	for i, r := range rd.Recipients {
		r.FirstName = template.HTMLEscapeString(r.FirstName)
		r.LastName = template.HTMLEscapeString(r.LastName)
		r.Email = template.HTMLEscapeString(r.Email)
		r.Department = template.HTMLEscapeString(r.Department)
		r.Position = template.HTMLEscapeString(r.Position)
		cp.Recipients[i] = r
	}
	cp.GroupsBy = template.HTMLEscapeString(rd.GroupsBy)
	cp.Domain = template.HTMLEscapeString(rd.Domain)
	cp.EmailFrom = template.HTMLEscapeString(rd.EmailFrom)
	cp.EmailSubject = template.HTMLEscapeString(rd.EmailSubject)
	if rd.Templates != nil {
		cp.Templates = make([]model.ReportCampaignTemplate, len(rd.Templates))
		for i, t := range rd.Templates {
			t.Name = template.HTMLEscapeString(t.Name)
			t.Domain = template.HTMLEscapeString(t.Domain)
			t.EmailFrom = template.HTMLEscapeString(t.EmailFrom)
			t.EmailSubject = template.HTMLEscapeString(t.EmailSubject)
			cp.Templates[i] = t
		}
	}
	escapeGroups := func(in []model.ReportGroupStat) []model.ReportGroupStat {
		out := make([]model.ReportGroupStat, len(in))
		for i, g := range in {
			g.Group = template.HTMLEscapeString(g.Group)
			out[i] = g
		}
		return out
	}
	cp.Groups = escapeGroups(rd.Groups)
	cp.DepartmentGroups = escapeGroups(rd.DepartmentGroups)
	cp.PositionGroups = escapeGroups(rd.PositionGroups)
	cp.LanguageGroups = escapeGroups(rd.LanguageGroups)
	cp.TemplateScreenshots = make([]model.ReportTemplateScreenshots, len(rd.TemplateScreenshots))
	for i, ts := range rd.TemplateScreenshots {
		ts.Name = template.HTMLEscapeString(ts.Name)
		ts.Domain = template.HTMLEscapeString(ts.Domain)
		ts.EmailFrom = template.HTMLEscapeString(ts.EmailFrom)
		ts.EmailSubject = template.HTMLEscapeString(ts.EmailSubject)
		cp.TemplateScreenshots[i] = ts
	}
	return &cp
}

// lockCampaignTemplates locks the campaign's template mutex and returns the unlock
func (c *Campaign) lockCampaignTemplates(campaignID uuid.UUID) func() {
	v, _ := c.templateLocks.LoadOrStore(campaignID, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// poolChange is a planned write of a new template pool and the recipient
// moves it gives
type poolChange struct {
	pool      []uuid.UUID
	fillEmpty *uuid.UUID
	stamps    map[uuid.UUID][]uuid.UUID
	moves     map[uuid.UUID][]uuid.UUID
	restamp   bool
	// the planned number of rows that get a template
	moved int
}

// planPoolChange works out the writes of a new template pool. For a self
// managed campaign it plans the recipient moves, so the caller must hold the
// campaign's template lock until the plan is written, so no manual send runs
// in between. routingChanged tells that the same update changes the language
// routing, so the rows not sent yet are judged by the language the new
// routing gives them.
func (c *Campaign) planPoolChange(
	ctx context.Context,
	id *uuid.UUID,
	current *model.Campaign,
	incoming *model.Campaign,
	previousTemplateID *uuid.UUID,
	newPool []uuid.UUID,
	routingChanged bool,
) (*poolChange, error) {
	plan := &poolChange{pool: newPool}
	// recipients of a scheduled campaign are made again after this, so only a
	// self managed one has rows to fill and move
	if incoming.IsSelfManaged() {
		plan.fillEmpty = previousTemplateID
		// an anonymous self managed campaign holds one template, so everyone
		// moves with it, as a single template switch always did
		keepSent := !campaignAnonymous(current)
		var err error
		var languages map[uuid.UUID]moverLanguage
		plan.stamps, plan.moves, languages, err = c.planTemplateMoves(ctx, id, previousTemplateID, newPool, current.TemplateMixField(), keepSent)
		if err != nil {
			return nil, err
		}
		if current.LanguageRouteField() != "" {
			// a field picks the language, so a moved recipient keeps it and its
			// new template must have it. A row not sent yet gets the language of
			// the new routing after this update, so that one is checked
			if routingChanged {
				if err := c.routeUnsentMovers(ctx, current, newPool, languages); err != nil {
					return nil, err
				}
			}
			if err := c.checkMoverLanguages(ctx, newPool, languages, plan.stamps, plan.moves); err != nil {
				return nil, err
			}
		} else {
			// the stamp only mirrors the template language, a moved recipient
			// gets the language of its new template
			plan.restamp = true
		}
	}
	// a guarded move skipped for a late send is still counted
	for _, ids := range plan.moves {
		plan.moved += len(ids)
	}
	for _, ids := range plan.stamps {
		plan.moved += len(ids)
	}
	return plan, nil
}

// writeTx writes the planned pool and moves in the given transaction
func (p *poolChange) writeTx(tx *gorm.DB, id *uuid.UUID) error {
	return repository.ReplaceTemplatePoolTx(tx, id, p.pool, p.fillEmpty, p.stamps, p.moves, p.restamp)
}

// routeUnsentMovers sets the language of every mover that the restamp after a
// routing change rewrites to the language the campaign's routing picks now
func (c *Campaign) routeUnsentMovers(
	ctx context.Context,
	campaign *model.Campaign,
	newPool []uuid.UUID,
	movers map[uuid.UUID]moverLanguage,
) error {
	routeBy, fallback, routes, err := c.languageRoutingOf(ctx, campaign)
	if err != nil {
		return err
	}
	languages := &campaignLanguages{routeBy: routeBy, fallback: fallback, routes: routes, memo: map[string]string{}}
	if routeBy == model.LanguageRouteLanguage {
		// a recipient's own language is kept only when every new pool
		// template can send it
		sets, err := c.CampaignTemplateService.CampaignTemplateRepository.GetLanguageSetsByIDs(ctx, newPool)
		if err != nil {
			return err
		}
		languages.sets = sets
	}
	for id, m := range movers {
		if !m.assignment.Restampable {
			continue
		}
		if code, err := languages.languageForValue(assignmentRouteValue(m.assignment, routeBy), uuid.Nil).Get(); err == nil {
			m.stamp = code
			movers[id] = m
		}
	}
	return nil
}

// sendUnderTemplateLock reads the recipient again and sends its email while
// holding the campaign's template lock. The deferred unlock also runs on a panic.
func (c *Campaign) sendUnderTemplateLock(
	ctx context.Context,
	session *model.Session,
	campaignID uuid.UUID,
	campaignRecipientID *uuid.UUID,
) (*model.CampaignRecipient, error) {
	unlock := c.lockCampaignTemplates(campaignID)
	defer unlock()
	campaignRecipient, err := c.CampaignRecipientRepository.GetByID(
		ctx,
		campaignRecipientID,
		&repository.CampaignRecipientOption{
			WithRecipient: true,
			WithCampaign:  true,
		},
	)
	if err != nil {
		c.Logger.Errorw("failed to read campaign recipient before send", "error", err)
		return nil, errs.Wrap(err)
	}
	// the checks run again, the recipient or campaign may have changed while
	// waiting for the lock
	if err := manualSendAllowed(campaignRecipient); err != nil {
		return nil, err
	}
	return campaignRecipient, c.sendSingleCampaignMessage(ctx, session, &campaignID, campaignRecipient)
}

// manualSendAllowed checks a campaign recipient loaded with its campaign and
// recipient can be sent to by hand
func manualSendAllowed(campaignRecipient *model.CampaignRecipient) error {
	campaign := campaignRecipient.Campaign
	if campaign == nil {
		return errors.New("campaign recipient has no campaign loaded")
	}
	if !campaign.IsActive() {
		return errors.New("campaign is not active")
	}
	// the recipient is gone when anonymized or deleted
	if campaignRecipient.Recipient == nil {
		return errors.New("recipient is anonymized or deleted")
	}
	// no sending to a recipient disabled in the identity provider, even by hand
	if campaignRecipient.Recipient.ScimSoftDeletedAt != nil {
		return errors.New("recipient is disabled in the identity provider and cannot be sent to")
	}
	if !campaignRecipient.CancelledAt.IsNull() {
		return errors.New("recipient has been cancelled")
	}
	return nil
}
