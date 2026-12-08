package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"text/template"

	"github.com/phishingclub/phishingclub/embedded"
	"github.com/phishingclub/phishingclub/model"
)

func TestIsDefaultReportContent(t *testing.T) {
	if !isDefaultReportContent("\n"+embedded.DefaultReportHTML+"  ", false) {
		t.Fatal("the current default report must count as the default")
	}
	if !isDefaultReportContent(embedded.DefaultTrainingReportHTML, true) {
		t.Fatal("the current default training report must count as the default")
	}
	if isDefaultReportContent(embedded.DefaultReportHTML, true) {
		t.Fatal("the simulation default is not the training default")
	}
	if isDefaultReportContent(embedded.DefaultReportHTML+"<p>edited</p>", false) {
		t.Fatal("an edited template must not count as the default")
	}
	if len(previousDefaultReportHashes[false]) == 0 || len(previousDefaultReportHashes[true]) == 0 {
		t.Fatal("earlier defaults must be listed for both kinds")
	}
}

// the hashes of the current built in defaults. When this test fails, a default
// report template changed: move its old hash into embedded.PreviousDefaultReportHashes
// (or embedded.PreviousDefaultTrainingReportHashes),
// so installs still on it get the new default on start, then update it here.
const (
	currentDefaultReportHash         = "1709645f93d8cdb1dc11599a653d38ab757e49f37507f42d69e55fcb50d3846f"
	currentDefaultTrainingReportHash = "81c325d82d5ea61fe630963ad55438dc82be1b4adb20cd9effd7babdfae0a23f"
)

func TestDefaultReportHashesAreKept(t *testing.T) {
	hash := func(s string) string {
		sum := sha256.Sum256([]byte(strings.TrimSpace(s)))
		return hex.EncodeToString(sum[:])
	}
	if got := hash(embedded.DefaultReportHTML); got != currentDefaultReportHash {
		t.Errorf("default report changed (now %s): add %s to embedded.PreviousDefaultReportHashes and update currentDefaultReportHash", got, currentDefaultReportHash)
	}
	if got := hash(embedded.DefaultTrainingReportHTML); got != currentDefaultTrainingReportHash {
		t.Errorf("default training report changed (now %s): add %s to embedded.PreviousDefaultTrainingReportHashes and update currentDefaultTrainingReportHash", got, currentDefaultTrainingReportHash)
	}
	// an earlier default of one kind is not the default of the other
	for h := range previousDefaultReportHashes[false] {
		if previousDefaultReportHashes[true][h] {
			t.Errorf("hash %s is listed for both kinds", h)
		}
	}
}

// the hash of the current built in program report. When this test fails the
// default changed: add the old hash to embedded.PreviousDefaultProgramReportHashes,
// so installs still on it get the new default on start, then update it here.
const currentDefaultProgramReportHash = "1a8f06920fc42d6e09bd2768c95a2139f7a456919c5caff828083e7ab71603a6"

func TestDefaultProgramReportHashIsKept(t *testing.T) {
	if got := embedded.ReportContentHash(embedded.DefaultProgramReportHTML); got != currentDefaultProgramReportHash {
		t.Errorf("default program report changed (now %s): add %s to embedded.PreviousDefaultProgramReportHashes and update currentDefaultProgramReportHash", got, currentDefaultProgramReportHash)
	}
	if embedded.PreviousDefaultProgramReportHashes[currentDefaultProgramReportHash] {
		t.Errorf("the current program default must not be listed as an earlier one")
	}
	// an install may still hold any earlier default, so none is ever dropped
	for _, h := range []string{
		"972453f0365db803f19f0e3ececddc55882118eecdb4b5e489b5e2f1ead2c2b2",
		"412340b82724510037a49075e9f3509867b4171cd32b86e56d48cce57fe748c0",
		"7551b1da0ba3429dc10e14930d4cd8cc938fa952c8ca7b0598546f6dbbe4f2c7",
		"f546287733dbd26da8f3ef5952a7431840766f2c2f57682e7bb481e3791dba96",
		"a7eca243881ea95513708572eab639e3f83237dd378ee8fcbe7d713c38b98bc9",
	} {
		if !embedded.PreviousDefaultProgramReportHashes[h] {
			t.Errorf("earlier program default %s must stay listed", h)
		}
	}
}

func renderReport(t *testing.T, content string, rd *model.ReportData) string {
	t.Helper()
	tmpl, err := template.New("report").Funcs(TemplateFuncs()).Parse(content)
	if err != nil {
		t.Fatalf("parse default report: %v", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, htmlEscapeReportData(rd)); err != nil {
		t.Fatalf("render default report: %v", err)
	}
	return buf.String()
}

// TestDefaultReportLanguageSection checks the default campaign report shows
// results by language only when there are language groups, with the group
// names escaped
func TestDefaultReportLanguageSection(t *testing.T) {
	for name, html := range map[string]string{"campaign": embedded.DefaultReportHTML, "training": embedded.DefaultTrainingReportHTML} {
		without := renderReport(t, html, &model.ReportData{})
		if strings.Contains(without, "Results by language") {
			t.Fatalf("%s: a report with no language groups must not show the language section", name)
		}
		groups := []model.ReportGroupStat{
			{Group: "German", Total: 12, Clicked: 3, ClickedPercent: "25"},
			{Group: "<b>x</b>", Total: 9, Clicked: -1, Submitted: -1, Reported: -1, TrainingStarted: -1, TrainingCompleted: -1},
		}
		with := renderReport(t, html, &model.ReportData{LanguageGroups: groups})
		if !strings.Contains(with, "Results by language") || !strings.Contains(with, "<td>German</td>") {
			t.Fatalf("%s: a report with language groups must show them", name)
		}
		if strings.Contains(with, "<b>x</b>") || !strings.Contains(with, "&lt;b&gt;x&lt;/b&gt;") {
			t.Fatalf("%s: language group names must be escaped", name)
		}
		// small groups are merged only on anonymous campaigns, so only they
		// say so
		if strings.Contains(with, "folded into Other") {
			t.Fatalf("%s: a named campaign must not say small language groups are merged", name)
		}
		anonymous := renderReport(t, html, &model.ReportData{LanguageGroups: groups, Anonymous: true})
		if !strings.Contains(anonymous, "language group too small to show on its own is folded into Other") {
			t.Fatalf("%s: an anonymous campaign must say small language groups are merged", name)
		}
	}
}
