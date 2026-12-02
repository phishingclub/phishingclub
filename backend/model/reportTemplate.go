package model

import (
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/validate"
	"github.com/phishingclub/phishingclub/vo"
)

// ReportTemplate is a report template
type ReportTemplate struct {
	ID         nullable.Nullable[uuid.UUID]            `json:"id"`
	CreatedAt  *time.Time                              `json:"createdAt"`
	UpdatedAt  *time.Time                              `json:"updatedAt"`
	CompanyID  nullable.Nullable[uuid.UUID]            `json:"companyID"`
	Content    nullable.Nullable[vo.OptionalString1MB] `json:"content"`
	IsTraining nullable.Nullable[bool]                 `json:"isTraining"`
	IsProgram  nullable.Nullable[bool]                 `json:"isProgram"`

	Company *Company `json:"-"`
}

// Validate checks if the report template has a valid state
func (r *ReportTemplate) Validate() error {
	if err := validate.NullableFieldRequired("content", r.Content); err != nil {
		return err
	}
	if r.IsTrainingOn() && r.IsProgramOn() {
		return validate.WrapErrorWithField(errors.New("a report template is either a training or a program template"), "isProgram")
	}
	return nil
}

// report template kinds
const (
	ReportKindSimulation = "simulation"
	ReportKindTraining   = "training"
	ReportKindProgram    = "program"
)

// ReportKinds are the report template kinds
var ReportKinds = []string{ReportKindSimulation, ReportKindTraining, ReportKindProgram}

// IsTrainingOn reports whether the template is a training template
func (r *ReportTemplate) IsTrainingOn() bool {
	v, err := r.IsTraining.Get()
	return err == nil && v
}

// IsProgramOn reports whether the template is a program template
func (r *ReportTemplate) IsProgramOn() bool {
	v, err := r.IsProgram.Get()
	return err == nil && v
}

// ToDBMap converts updatable fields to a map
func (r *ReportTemplate) ToDBMap() map[string]any {
	m := map[string]any{}
	if r.Content.IsSpecified() {
		m["content"] = nil
		if content, err := r.Content.Get(); err == nil {
			m["content"] = content.String()
		}
	}
	if r.CompanyID.IsSpecified() {
		if r.CompanyID.IsNull() {
			m["company_id"] = nil
		} else {
			m["company_id"] = r.CompanyID.MustGet()
		}
	}
	if r.IsTraining.IsSpecified() {
		if v, err := r.IsTraining.Get(); err == nil {
			m["is_training"] = v
		}
	}
	if r.IsProgram.IsSpecified() {
		if v, err := r.IsProgram.Get(); err == nil {
			m["is_program"] = v
		}
	}
	return m
}

// ReportData is the data context passed to a report HTML template for rendering.
// Date fields are dates in the install time zone formatted as "YYYY-MM-DD"
// strings (empty when not set), ReportDate as "January 2, 2006".
type ReportData struct {
	// Campaign identity
	CampaignName string
	CompanyName  string
	ReportDate   string

	// CampaignStartDate and CampaignEndDate are the delivery window, when
	// sending is set to begin and when the last email may be sent. Empty for a
	// campaign without a delivery schedule
	CampaignStartDate string
	CampaignEndDate   string
	CampaignClosedAt  string

	// The same dates as Unix time in seconds, 0 when not set, for the
	// dateUnix function: {{dateUnix "d/m/Y" .DeliveryStartUnix}}
	DeliveryStartUnix int64
	DeliveryEndUnix   int64
	ClosedUnix        int64
	ReportUnix        int64

	// Counts. TotalTargets is every recipient in the campaign, and the base
	// of every "of targets" value below.
	TotalTargets int64
	EmailsSent   int64
	EmailsOpened int64

	// Core outcome counts
	ResultClicked   int64
	ResultSubmitted int64
	ResultReported  int64

	// Share of targets as a whole number text (e.g. "27"), ready to print.
	// Each is the matching rate below, rounded.
	ResultClickedPercent   string
	ResultSubmittedPercent string
	ResultReportedPercent  string

	// Share of targets as an exact number (e.g. 26.666), for own formatting
	// like {{printf "%.1f" .ClickRate}} or for compare and chart widths
	SentRate   float64
	OpenRate   float64
	ClickRate  float64
	SubmitRate float64
	ReportRate float64

	// Share of the step before, as a whole number text (e.g. "43")
	OpenedOfSent       string // EmailsOpened / EmailsSent
	ClickedOfOpened    string // ResultClicked / EmailsOpened
	SubmittedOfClicked string // ResultSubmitted / ResultClicked

	// Awareness training funnel, populated for training campaigns, zero otherwise.
	// The training report template renders these in place of the phishing outcomes.
	IsTraining               bool
	TrainingStarted          int64
	TrainingCompleted        int64
	TrainingStartedPercent   string  // of targets, whole number text
	TrainingCompletedPercent string  // of targets, whole number text
	TrainingStartedRate      float64 // of targets, exact number
	TrainingCompletedRate    float64 // of targets, exact number
	StartedOfOpened          string  // TrainingStarted / EmailsOpened
	CompletedOfStarted       string  // TrainingCompleted / TrainingStarted

	// Per recipient detail, empty for anonymous or anonymized campaigns
	Recipients []ReportRecipient

	// Grouped outcome breakdown. Groups is the default dimension (Department when
	// present, else Position), named by GroupsBy; DepartmentGroups and PositionGroups
	// expose each dimension explicitly.
	GroupsBy         string
	Groups           []ReportGroupStat
	DepartmentGroups []ReportGroupStat
	PositionGroups   []ReportGroupStat
	// LanguageGroups is the breakdown by the language each recipient got,
	// named by language. Empty when the campaign is in one language.
	LanguageGroups []ReportGroupStat
	// Anonymous is true for an anonymous or anonymized campaign. Its results
	// by group show sizes only and small groups are merged into Other.
	Anonymous bool

	// Screenshots of the first template's email and pages, rendered with an
	// example recipient. Each is a data URI to use as an img src, empty when
	// the template has no such stage, the stage is an AiTM proxy, or the
	// screenshot could not be taken.
	EmailScreenshot             string
	BeforeLandingPageScreenshot string
	LandingPageScreenshot       string
	AfterLandingPageScreenshot  string
	// Domain, EmailFrom and EmailSubject are of the first template in the
	// campaign's template pool: its domain, the From header of its email and
	// the subject rendered with the example recipient. They are filled with or
	// without screenshots.
	Domain       string
	EmailFrom    string
	EmailSubject string

	// Templates holds the name, domain, sender and subject of every template
	// in the campaign's template pool, in pool order.
	Templates []ReportCampaignTemplate

	// TemplateScreenshots holds the screenshots of each template in the
	// campaign's template pool, in pool order, up to ten templates.
	TemplateScreenshots []ReportTemplateScreenshots
	// TemplateCount is the number of templates in the campaign's template pool.
	TemplateCount int
}

// ReportCampaignTemplate is one template of a campaign as a report shows it
type ReportCampaignTemplate struct {
	// Number is the template's place in the pool, starting at 1.
	Number int
	Name   string
	// Domain is the domain the template's links point at.
	Domain string
	// EmailFrom is the From header of the template's email.
	EmailFrom string
	// EmailSubject is the subject of the template's email, rendered with the
	// example recipient.
	EmailSubject string
}

// ReportTemplateScreenshots are the screenshots of one campaign template, each
// a data URI, empty when the template has no such stage or it was not captured.
type ReportTemplateScreenshots struct {
	// Number is the template's place in the pool, starting at 1.
	Number            int
	Name              string
	Email             string
	BeforeLandingPage string
	LandingPage       string
	AfterLandingPage  string
	// Domain, EmailFrom and EmailSubject are the template's domain, the From
	// header and the rendered subject of its email, the same as in Templates.
	Domain       string
	EmailFrom    string
	EmailSubject string
}

// ReportGroupStat is one row of the report's grouped outcome breakdown, with
// percentages already formatted as "45" strings ready for the template. Suppressed
// hides the outcome counts for a group below the anonymity floor.
type ReportGroupStat struct {
	Group                    string
	Total                    int
	Clicked                  int
	ClickedPercent           string
	Submitted                int
	SubmittedPercent         string
	Reported                 int
	ReportedPercent          string
	TrainingStarted          int
	TrainingStartedPercent   string
	TrainingCompleted        int
	TrainingCompletedPercent string
	// Exact shares of Total as numbers (e.g. 26.67), for charts. -1 when the
	// count is withheld, 0 for an empty group.
	ClickedRate           float64
	SubmittedRate         float64
	ReportedRate          float64
	TrainingStartedRate   float64
	TrainingCompletedRate float64
	Suppressed            bool
}

// ReportRecipient holds per-recipient result data for the recipient detail table
type ReportRecipient struct {
	FirstName         string
	LastName          string
	Email             string
	Department        string
	Position          string
	ClickedLink       bool
	SubmittedData     bool
	Reported          bool
	TrainingStarted   bool
	TrainingCompleted bool
}

// CampaignGroupStat holds an aggregate outcome count for one group value, such
// as one position or one department. It carries no identity, only counts, so it
// is safe to show for an anonymous campaign. Suppressed is true when the group is
// smaller than the anonymity floor and its counts are withheld.
type CampaignGroupStat struct {
	Group             string `json:"group"`
	Total             int    `json:"total"`
	Clicked           int    `json:"clicked"`
	Submitted         int    `json:"submitted"`
	Reported          int    `json:"reported"`
	TrainingStarted   int    `json:"trainingStarted"`
	TrainingCompleted int    `json:"trainingCompleted"`
	Suppressed        bool   `json:"suppressed"`

	// GroupID is set when the group is a record, such as a template
	GroupID string `json:"groupID,omitempty"`
}
