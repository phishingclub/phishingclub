package model

import (
	"time"

	"github.com/google/uuid"
)

// portal session stages. Every stage other than full is a login step in
// progress and is accepted only by the endpoint of that step.
const (
	PortalStageFull          = "full"
	PortalStageTOTP          = "totp"
	PortalStageTOTPSetup     = "totp_setup"
	PortalStagePasswordRenew = "password_renew"
	// PortalStageRenewAfterTOTP is the password renew step of a login that
	// passed TOTP. It is stored only, the client sees password_renew.
	PortalStageRenewAfterTOTP = "renew_after_mfa"
)

// how a portal session was signed in
const (
	PortalAuthPassword = "password"
	PortalAuthSSO      = "sso"
)

const (
	// PortalSessionIdle ends a full portal session that is not used
	PortalSessionIdle = time.Hour
	// PortalSessionMaxAge ends a full portal session however much it is used
	PortalSessionMaxAge = 12 * time.Hour
	// PortalPendingLife is the life of a login step in progress
	PortalPendingLife = 5 * time.Minute
	// PortalSessionExtendEvery limits how often use of a session is written
	PortalSessionExtendEvery = time.Minute
)

// PortalSessionRow is a stored portal session. It never holds the token.
type PortalSessionRow struct {
	ID         uuid.UUID
	Stage      string
	AuthMethod string
	Host       string
	CompanyID  uuid.UUID
	UserID     uuid.UUID
	IP         string
	UserAgent  string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	MaxAgeAt   time.Time
	LastSeenAt time.Time
}

// PortalSession is the checked full portal session of a request. CompanyID
// and Policy are the only source of scope for every portal action.
type PortalSession struct {
	ID         uuid.UUID
	User       *User
	CompanyID  uuid.UUID
	Policy     *ResolvedPortalPolicy
	AuthMethod string
	Host       string
	IP         string
}

// PortalLoginStep is the answer of a login step: the next step, or done
// when the session is full
type PortalLoginStep struct {
	Next string `json:"next"`
}

// PortalLoginDone is the next value of a login that ended in a full session
const PortalLoginDone = "done"

// PortalTOTPSetup is what the TOTP setup step shows once per login
type PortalTOTPSetup struct {
	Secret string `json:"secret"`
	URL    string `json:"url"`
	QR     string `json:"qr"`
}

// PortalSessionInfo is what the portal UI needs about the signed in user
type PortalSessionInfo struct {
	User    PortalSessionUser    `json:"user"`
	Company PortalSessionCompany `json:"company"`
	Policy  PortalPolicyFlags    `json:"policy"`
}

// PortalSessionUser is the signed in company admin
type PortalSessionUser struct {
	Name        string `json:"name"`
	Username    string `json:"username"`
	Email       string `json:"email"`
	AuthMethod  string `json:"authMethod"`
	HasPassword bool   `json:"hasPassword"`
}

// PortalSessionCompany is the company of the portal
type PortalSessionCompany struct {
	Name string `json:"name"`
}

// PortalPolicyFlags are the resolved policy fields the portal UI reads. The
// login host and the sources are left out.
type PortalPolicyFlags struct {
	ResultsDetail   string `json:"resultsDetail"`
	ShowUpcoming    bool   `json:"showUpcoming"`
	ShowEventTimes  bool   `json:"showEventTimes"`
	ShowEventClient bool   `json:"showEventClient"`
	ViewPrograms    bool   `json:"viewPrograms"`
	ViewRecipients  bool   `json:"viewRecipients"`
	DownloadReports bool   `json:"downloadReports"`
	CampaignDetails string `json:"campaignDetails"`
	AllowListing    bool   `json:"allowListing"`
}

// ToPortalPolicyFlags picks the flags of a resolved policy
func ToPortalPolicyFlags(p *ResolvedPortalPolicy) PortalPolicyFlags {
	if p == nil {
		return PortalPolicyFlags{ResultsDetail: PortalResultsAggregate, CampaignDetails: PortalCampaignDetailsOff}
	}
	return PortalPolicyFlags{
		ResultsDetail:   p.ResultsDetail,
		ShowUpcoming:    p.ShowUpcoming,
		ShowEventTimes:  p.ShowEventTimes,
		ShowEventClient: p.ShowEventClient,
		ViewPrograms:    p.ViewPrograms,
		ViewRecipients:  p.ViewRecipients,
		DownloadReports: p.DownloadReports,
		CampaignDetails: p.CampaignDetails,
		AllowListing:    p.AllowListing,
	}
}

// the state of a campaign or program on the portal
const (
	PortalStateUpcoming  = "upcoming"
	PortalStateActive    = "active"
	PortalStateCompleted = "completed"
)

// IsPortalState reports whether v is a known portal state
func IsPortalState(v string) bool {
	return v == PortalStateUpcoming || v == PortalStateActive || v == PortalStateCompleted
}

// PortalCampaign is a campaign as the portal shows it
type PortalCampaign struct {
	ID             uuid.UUID  `json:"id"`
	Name           string     `json:"name"`
	State          string     `json:"state"`
	SendStartAt    *time.Time `json:"sendStartAt"`
	SendEndAt      *time.Time `json:"sendEndAt"`
	ClosedAt       *time.Time `json:"closedAt"`
	RecipientCount int64      `json:"recipientCount"`
	IsAnonymous    bool       `json:"isAnonymous"`
	IsAnonymized   bool       `json:"isAnonymized"`
	IsTraining     bool       `json:"isTraining"`
	IsTest         bool       `json:"isTest"`
	// Totals is set on the rows of the campaign list only
	Totals *PortalListTotals `json:"totals,omitempty"`
}

// PortalListTotals are the result totals a row of the campaign or program
// list shows, the same totals its page shows. A nil count is withheld or does
// not apply: a phishing row has no training counts, a training campaign no
// clicks or reports.
type PortalListTotals struct {
	Sent              *int `json:"sent"`
	Clicked           *int `json:"clicked"`
	Reported          *int `json:"reported"`
	TrainingSent      *int `json:"trainingSent"`
	TrainingCompleted *int `json:"trainingCompleted"`
}

// PortalCampaignStats are the result totals of a campaign
type PortalCampaignStats struct {
	Recipients        int64 `json:"recipients"`
	Sent              int64 `json:"sent"`
	Read              int64 `json:"read"`
	Clicked           int64 `json:"clicked"`
	Submitted         int64 `json:"submitted"`
	Reported          int64 `json:"reported"`
	TrainingStarted   int64 `json:"trainingStarted"`
	TrainingCompleted int64 `json:"trainingCompleted"`
}

// PortalCampaignDetail is a campaign with its result totals, nil while it
// has not started
type PortalCampaignDetail struct {
	PortalCampaign
	Stats *PortalCampaignStats `json:"stats"`
}

// PortalGroupStats are results grouped by a recipient field. A nil count is
// withheld.
type PortalGroupStats struct {
	By             string                `json:"by"`
	OutcomesHidden bool                  `json:"outcomesHidden"`
	Rows           []PortalGroupStatsRow `json:"rows"`
	Omitted        int                   `json:"omitted"`
}

// PortalGroupStatsRow is one group of PortalGroupStats
type PortalGroupStatsRow struct {
	Group             string `json:"group"`
	Total             int    `json:"total"`
	Clicked           *int   `json:"clicked"`
	Submitted         *int   `json:"submitted"`
	Reported          *int   `json:"reported"`
	TrainingStarted   *int   `json:"trainingStarted"`
	TrainingCompleted *int   `json:"trainingCompleted"`
	Suppressed        bool   `json:"suppressed"`
}

// PortalCampaignRecipient is the outcome of one recipient of a campaign.
// The times are the first event of each kind and nil unless the policy
// shows event times. The training fields are set on a training campaign
// only.
type PortalCampaignRecipient struct {
	RecipientID         *uuid.UUID `json:"recipientId"`
	Name                string     `json:"name"`
	Email               string     `json:"email"`
	Department          string     `json:"department"`
	Sent                bool       `json:"sent"`
	Read                bool       `json:"read"`
	Clicked             bool       `json:"clicked"`
	Submitted           bool       `json:"submitted"`
	Reported            bool       `json:"reported"`
	SentAt              *time.Time `json:"sentAt"`
	ReadAt              *time.Time `json:"readAt"`
	ClickedAt           *time.Time `json:"clickedAt"`
	SubmittedAt         *time.Time `json:"submittedAt"`
	ReportedAt          *time.Time `json:"reportedAt"`
	TrainingStarted     *bool      `json:"trainingStarted,omitempty"`
	TrainingCompleted   *bool      `json:"trainingCompleted,omitempty"`
	TrainingStartedAt   *time.Time `json:"trainingStartedAt,omitempty"`
	TrainingCompletedAt *time.Time `json:"trainingCompletedAt,omitempty"`
}

// PortalEvent is one event of a campaign timeline. The client fields are
// nil unless the policy shows them.
type PortalEvent struct {
	ID            uuid.UUID `json:"id"`
	EventName     string    `json:"eventName"`
	CreatedAt     time.Time `json:"createdAt"`
	RecipientName string    `json:"recipientName"`
	IPAddress     *string   `json:"ipAddress"`
	UserAgent     *string   `json:"userAgent"`
}

// PortalProgram is a program as the portal shows it
type PortalProgram struct {
	ID             uuid.UUID  `json:"id"`
	Name           string     `json:"name"`
	State          string     `json:"state"`
	StartAt        *time.Time `json:"startAt"`
	EndAt          *time.Time `json:"endAt"`
	ClosedAt       *time.Time `json:"closedAt"`
	RecipientCount int64      `json:"recipientCount"`
	IsAnonymous    bool       `json:"isAnonymous"`
	// IsAnonymized is set once its people are replaced with pseudonyms, or
	// while that runs
	IsAnonymized bool `json:"isAnonymized"`
	// Totals is set on the rows of the program list only
	Totals *PortalListTotals `json:"totals,omitempty"`
}

// PortalProgramDetail is a program with its results, nil while it has not
// started
type PortalProgramDetail struct {
	PortalProgram
	TimeZone    string                `json:"timeZone"`
	HasPhishing bool                  `json:"hasPhishing"`
	HasTraining bool                  `json:"hasTraining"`
	Results     *PortalProgramResults `json:"results"`
}

// PortalProgramResults are the program results without anything that
// names a template
type PortalProgramResults struct {
	Anonymous bool                     `json:"anonymous"`
	Closed    bool                     `json:"closed"`
	CountedTo *time.Time               `json:"countedTo"`
	Summary   *PortalProgramSummary    `json:"summary"`
	Months    []PortalProgramResultRow `json:"months"`
}

// PortalProgramSummary counts the whole program. A nil count is withheld.
type PortalProgramSummary struct {
	Recipients        int  `json:"recipients"`
	Sent              *int `json:"sent"`
	ClickedLink       *int `json:"clickedLink"`
	SubmittedData     *int `json:"submittedData"`
	Reported          *int `json:"reported"`
	TrainingSent      *int `json:"trainingSent"`
	TrainingStarted   *int `json:"trainingStarted"`
	TrainingCompleted *int `json:"trainingCompleted"`
	Suppressed        bool `json:"suppressed"`
}

// PortalProgramResultRow counts the sends of a month or a group. A nil
// count is withheld.
type PortalProgramResultRow struct {
	Key               string `json:"key"`
	Name              string `json:"name"`
	Sent              *int   `json:"sent"`
	Clicked           *int   `json:"clicked"`
	Submitted         *int   `json:"submitted"`
	Reported          *int   `json:"reported"`
	TrainingSent      *int   `json:"trainingSent"`
	TrainingStarted   *int   `json:"trainingStarted"`
	TrainingCompleted *int   `json:"trainingCompleted"`
	Partial           bool   `json:"partial"`
	Suppressed        bool   `json:"suppressed"`
	OutcomesHidden    bool   `json:"outcomesHidden"`
}

// PortalProgramGroups are the program results grouped by a recipient field
// or by language
type PortalProgramGroups struct {
	By        string                   `json:"by"`
	Anonymous bool                     `json:"anonymous"`
	Rows      []PortalProgramResultRow `json:"rows"`
	Omitted   int                      `json:"omitted"`
}

// PortalProgramTimeline is the program schedule per day or week, counts
// only
type PortalProgramTimeline struct {
	Anonymous bool                          `json:"anonymous"`
	TimeZone  string                        `json:"timeZone"`
	From      string                        `json:"from"`
	To        string                        `json:"to"`
	Today     string                        `json:"today"`
	Bucket    string                        `json:"bucket"`
	Buckets   []PortalProgramTimelineBucket `json:"buckets"`
	StartAt   *time.Time                    `json:"startAt"`
	EndAt     *time.Time                    `json:"endAt"`
	ClosedAt  *time.Time                    `json:"closedAt"`
	PausedAt  *time.Time                    `json:"pausedAt"`
	SkipDays  []PortalDays                  `json:"skipDays"`
}

// PortalDays is a run of days, both ends included
type PortalDays struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// PortalProgramTimelineBucket holds the counts of one day or week
type PortalProgramTimelineBucket struct {
	Day               string `json:"day"`
	Days              int    `json:"days"`
	Sent              *int   `json:"sent,omitempty"`
	TrainingSent      *int   `json:"trainingSent,omitempty"`
	Read              *int   `json:"read,omitempty"`
	Clicked           *int   `json:"clicked,omitempty"`
	Submitted         *int   `json:"submitted,omitempty"`
	Reported          *int   `json:"reported,omitempty"`
	TrainingStarted   *int   `json:"trainingStarted,omitempty"`
	TrainingCompleted *int   `json:"trainingCompleted,omitempty"`
	Planned           int    `json:"planned"`
}

// PortalProgramRecipient is one person of a program with their counts
type PortalProgramRecipient struct {
	RecipientID *uuid.UUID `json:"recipientId"`
	Name        string     `json:"name"`
	Email       string     `json:"email"`
	Department  string     `json:"department"`
	Status      string     `json:"status"`
	Sends       int        `json:"sends"`
	Clicked     int        `json:"clicked"`
	Submitted   int        `json:"submitted"`
	Reported    int        `json:"reported"`
}

// PortalProgramSchedule is the plan of one person in a program, without
// template names
type PortalProgramSchedule struct {
	TimeZone         string                 `json:"timeZone"`
	EnrollmentStatus string                 `json:"enrollmentStatus"`
	OrderMode        string                 `json:"orderMode"`
	LoopMode         string                 `json:"loopMode"`
	Round            int                    `json:"round"`
	Sent             int                    `json:"sent"`
	TemplateCount    int                    `json:"templateCount"`
	Rows             []PortalScheduleRow    `json:"rows"`
	NextWindows      []PortalScheduleWindow `json:"nextWindows"`
}

// PortalScheduleRow is one send of a round
type PortalScheduleRow struct {
	Training    bool                  `json:"training"`
	Status      string                `json:"status"`
	SentAt      *time.Time            `json:"sentAt"`
	ScheduledAt *time.Time            `json:"scheduledAt"`
	Window      *PortalScheduleWindow `json:"window"`
}

// PortalScheduleWindow is the days a round may send on
type PortalScheduleWindow struct {
	FirstDay string `json:"firstDay"`
	LastDay  string `json:"lastDay"`
	AfterEnd bool   `json:"afterEnd"`
}

// PortalRecipient is a recipient of the company. An empty field is nil.
type PortalRecipient struct {
	ID         uuid.UUID `json:"id"`
	FirstName  *string   `json:"firstName"`
	LastName   *string   `json:"lastName"`
	Email      *string   `json:"email"`
	Phone      *string   `json:"phone"`
	Department *string   `json:"department"`
	Position   *string   `json:"position"`
	City       *string   `json:"city"`
	Country    *string   `json:"country"`
	Misc       *string   `json:"misc"`
}

// PortalRecipientDetail is a recipient with the groups it is in
type PortalRecipientDetail struct {
	PortalRecipient
	Groups []PortalGroupRef `json:"groups"`
}

// PortalGroupRef names a group
type PortalGroupRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// PortalGroup is a recipient group of the company
type PortalGroup struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	RecipientCount int64     `json:"recipientCount"`
}

// the kinds of a recipient history row
const (
	PortalHistoryCampaign = "campaign"
	PortalHistoryProgram  = "program"
)

// PortalHistoryRow is the outcome of one campaign or one program for a
// recipient. A program counts all its sends to the person, SentAt is the
// last one.
type PortalHistoryRow struct {
	Kind      string     `json:"kind"`
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	SentAt    *time.Time `json:"sentAt"`
	Read      bool       `json:"read"`
	Clicked   bool       `json:"clicked"`
	Submitted bool       `json:"submitted"`
	Reported  bool       `json:"reported"`
	// IsTest is set on a test campaign, a program row is never one
	IsTest bool `json:"isTest"`
	// IsTraining is set when every send of the row is training, then the
	// training steps are given
	IsTraining        bool `json:"isTraining"`
	TrainingStarted   bool `json:"trainingStarted"`
	TrainingCompleted bool `json:"trainingCompleted"`
}

// PortalDashboard is the portal start page. A nil part is not allowed by the
// policy.
type PortalDashboard struct {
	Campaigns       PortalStateCounts      `json:"campaigns"`
	Programs        *PortalStateCounts     `json:"programs"`
	Recipients      *int64                 `json:"recipients"`
	Results         PortalDashboardResults `json:"results"`
	Trend           []PortalTrendRow       `json:"trend"`
	RecentCampaigns []PortalCampaign       `json:"recentCampaigns"`
	RecentPrograms  []PortalProgram        `json:"recentPrograms"`
}

// PortalStateCounts counts campaigns or programs by state. Upcoming is nil
// unless the policy shows upcoming ones.
type PortalStateCounts struct {
	Active    int64  `json:"active"`
	Completed int64  `json:"completed"`
	Upcoming  *int64 `json:"upcoming"`
}

// PortalDashboardResults sums the results of the completed campaigns
type PortalDashboardResults struct {
	Campaigns  int64 `json:"campaigns"`
	Recipients int64 `json:"recipients"`
	Sent       int64 `json:"sent"`
	Read       int64 `json:"read"`
	Clicked    int64 `json:"clicked"`
	Submitted  int64 `json:"submitted"`
	Reported   int64 `json:"reported"`
}

// PortalTrendRow is the result of one completed campaign, named as the
// admin campaign stats so the shared trend chart reads it
type PortalTrendRow struct {
	CampaignID          uuid.UUID  `json:"campaignId"`
	CampaignName        string     `json:"campaignName"`
	CampaignStartDate   *time.Time `json:"campaignStartDate"`
	CampaignClosedAt    *time.Time `json:"campaignClosedAt"`
	IsTraining          bool       `json:"isTraining"`
	TotalRecipients     int        `json:"totalRecipients"`
	EmailsSent          int        `json:"emailsSent"`
	TrackingPixelLoaded int        `json:"trackingPixelLoaded"`
	WebsiteVisits       int        `json:"websiteVisits"`
	DataSubmissions     int        `json:"dataSubmissions"`
	Reported            int        `json:"reported"`
	TrainingStarted     int        `json:"trainingStarted"`
	TrainingCompleted   int        `json:"trainingCompleted"`
}

// PortalCampaignDetails is what a campaign sends: each email and the host
// names of the phishing domains. No sender configuration, proxy setting,
// lure URL or recipient value is part of it.
type PortalCampaignDetails struct {
	Emails  []PortalDetailEmail `json:"emails"`
	Domains []string            `json:"domains"`
}

// PortalDetailEmail is one email of a campaign, in one language. Language
// is empty when the campaign uses one language.
type PortalDetailEmail struct {
	Language    string `json:"language"`
	Subject     string `json:"subject"`
	FromName    string `json:"fromName"`
	FromAddress string `json:"fromAddress"`
	// Preview holds the keys of the previews of this email, see
	// PortalDetailPreview
	Preview PortalDetailPreview `json:"preview"`
}

// PortalDetailPreview holds the keys to open the previews of one email and
// its pages with GET /campaigns/:id/details/:key. A key is empty when there
// is nothing to preview: no such page, or a proxy or remote browser stage.
type PortalDetailPreview struct {
	Email   string `json:"email,omitempty"`
	Before  string `json:"before,omitempty"`
	Landing string `json:"landing,omitempty"`
	After   string `json:"after,omitempty"`
}
