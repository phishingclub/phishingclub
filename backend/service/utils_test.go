package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// audit detail keys are camelCase with Id, Ids and Ip, never ID, snake case
// or dashes, so one search finds a key in every event
func TestAuditDetailKeyStyle(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	keyRe := regexp.MustCompile(`Details\["([^"]+)"\]`)
	good := regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)
	bad := regexp.MustCompile(`(ID|IDs|IP)$`)
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range keyRe.FindAllStringSubmatch(string(src), -1) {
			key := m[1]
			if !good.MatchString(key) || bad.MatchString(key) {
				t.Errorf("%s: audit detail key %q is not camelCase with Id, Ids or Ip", path, key)
			}
		}
	}
}

func TestSystemEventsCarryActor(t *testing.T) {
	system, err := model.NewSystemSession()
	if err != nil {
		t.Fatal(err)
	}
	ae := NewAuditEvent("Campaign.HandleCloseCampaigns", system)
	if ae.Details["actor"] != "system" {
		t.Fatalf("system event should name the actor: %v", ae.Details)
	}
	user := NewAuditEvent("Campaign.Create", adminSession(uuid.New(), data.RoleSuperAdministrator))
	if _, has := user.Details["actor"]; has {
		t.Fatalf("a user event has no actor detail: %v", user.Details)
	}
}

// auditCoverageSkip are functions that create an audit event and write a
// success, but do not need the deferred auditDone. Reads and timer jobs are
// skipped by name below.
var auditCoverageSkip = map[string]string{
	// the event is created after all work is done, nothing can fail after it
	"Session.Create": "event written last",
	// timer job, failures repeat on every run and go to the error log
	"Campaign.SchedulePendingCampaigns": "timer job",
	// background delete passes audit each failure path themselves, throttled
	"Company.finishDelete":        "background pass audits its failures",
	"RecipientGroup.finishDelete": "background pass audits its failures",
}

var auditCoverageSkipName = regexp.MustCompile(
	`^(Get|List|Is|Preview|Search|Browse|Build|Count|Has|Find|Validate|Mask|Handle|Cleanup|PruneExpired)`,
)

// every service method that writes an audit success for a change must also
// defer auditDone, so a failure after the permission check is not lost
func TestAuditDoneCoverage(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, missing := range missingAuditDone(t, path, src) {
			t.Errorf("%s: %s writes an audit success but does not defer auditDone", path, missing)
		}
	}
}

// the check itself finds a method without the defer
func TestAuditDoneCoverageFindsMissing(t *testing.T) {
	src := []byte(`package service
func (w *Webhook) Remove(session *model.Session) error {
	ae := NewAuditEvent("Webhook.Remove", session)
	w.AuditLogAuthorized(ae)
	return nil
}
func (w *Webhook) Keep(session *model.Session) (err error) {
	ae := NewAuditEvent("Webhook.Keep", session)
	defer w.auditDone(ae, &err)
	w.AuditLogAuthorized(ae)
	return nil
}
func (w *Webhook) GetOne(session *model.Session) error {
	ae := NewAuditEvent("Webhook.GetOne", session)
	w.AuditLogAuthorized(ae)
	return nil
}
`)
	got := missingAuditDone(t, "x.go", src)
	if len(got) != 1 || got[0] != "Webhook.Remove" {
		t.Fatalf("expected only Webhook.Remove, got %v", got)
	}
}

// every non read method that creates an audit event at the top must write it
// on some path, an event that is only filled is lost
func TestAuditEventsAreWritten(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv == nil || !hasTopLevelAuditEvent(fn) {
				continue
			}
			name := fn.Name.Name
			if auditCoverageSkipName.MatchString(strings.ToUpper(name[:1]) + name[1:]) {
				continue
			}
			body := string(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
			written := false
			for _, call := range []string{"AuditLogAuthorized", "AuditLogNotAuthorized", "AuditLogFailed", "authorizeAndAudit", "auditImportDone"} {
				if strings.Contains(body, call) {
					written = true
				}
			}
			if !written {
				t.Errorf("%s: %s.%s creates an audit event but never writes it", path, receiverType(fn), name)
			}
		}
	}
}

// missingAuditDone lists methods in src that write an audit success for a
// change without deferring auditDone
func missingAuditDone(t *testing.T, path string, src []byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv == nil || len(fn.Recv.List) != 1 {
			continue
		}
		name := fn.Name.Name
		if auditCoverageSkipName.MatchString(strings.ToUpper(name[:1]) + name[1:]) {
			continue
		}
		res := fn.Type.Results
		if res == nil || len(res.List) == 0 {
			continue
		}
		if id, ok := res.List[len(res.List)-1].Type.(*ast.Ident); !ok || id.Name != "error" {
			continue
		}
		body := string(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
		if !strings.Contains(body, "AuditLogAuthorized") || !hasTopLevelAuditEvent(fn) {
			continue
		}
		full := receiverType(fn) + "." + name
		if _, skip := auditCoverageSkip[full]; skip {
			continue
		}
		if !strings.Contains(body, "auditDone(ae") && !strings.Contains(body, "auditFailure(ae") {
			missing = append(missing, full)
		}
	}
	return missing
}

func hasTopLevelAuditEvent(fn *ast.FuncDecl) bool {
	for _, st := range fn.Body.List {
		as, ok := st.(*ast.AssignStmt)
		if !ok || len(as.Rhs) != 1 {
			continue
		}
		if call, ok := as.Rhs[0].(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "NewAuditEvent" {
				return true
			}
		}
	}
	return false
}

func receiverType(fn *ast.FuncDecl) string {
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func TestAuditDoneWritesFailedOnce(t *testing.T) {
	logger, buf := bufferLogger(0)
	c := Common{Logger: logger}

	const secret = "value-that-must-not-be-logged"
	run := func() (err error) {
		ae := NewAuditEvent("Thing.Create", nil)
		defer c.auditDone(ae, &err)
		return errs.NewValidationError(errors.New("bad " + secret))
	}
	_ = run()

	out := buf.String()
	if strings.Count(out, `"name":"Thing.Create"`) != 1 {
		t.Fatalf("expected one event, got %q", out)
	}
	for _, want := range []string{`"result":"failed"`, `"authorized":true`, `"errorClass":"validation"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %q", want, out)
		}
	}
	if strings.Contains(out, secret) {
		t.Fatal("the error text reached the audit log")
	}
}

// auditLines decodes the audit lines in buf by event name
func auditLines(t *testing.T, buf *bytes.Buffer) map[string][]map[string]any {
	t.Helper()
	out := map[string][]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("not JSON: %q", line)
		}
		name, _ := m["name"].(string)
		out[name] = append(out[name], m)
	}
	return out
}

func TestAuditDoneSkipsWrittenAndNil(t *testing.T) {
	logger, buf := bufferLogger(0)
	c := Common{Logger: logger}

	// success already written, a later error is not a second event
	func() (err error) {
		ae := NewAuditEvent("A.Success", nil)
		defer c.auditDone(ae, &err)
		c.AuditLogAuthorized(ae)
		return errors.New("after success")
	}()
	// denied already written
	func() (err error) {
		ae := NewAuditEvent("A.Denied", nil)
		defer c.auditDone(ae, &err)
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}()
	// no error and nothing written, no event
	func() (err error) {
		ae := NewAuditEvent("A.Nil", nil)
		defer c.auditDone(ae, &err)
		return nil
	}()

	ev := auditLines(t, buf)
	if len(ev["A.Success"]) != 1 || ev["A.Success"][0]["result"] != "success" {
		t.Fatalf("success event: %v", ev["A.Success"])
	}
	if len(ev["A.Denied"]) != 1 || ev["A.Denied"][0]["result"] != "denied" {
		t.Fatalf("denied event: %v", ev["A.Denied"])
	}
	if len(ev["A.Nil"]) != 0 {
		t.Fatalf("nil error without a written event must write nothing: %v", ev["A.Nil"])
	}
}

func TestAuditFailedClasses(t *testing.T) {
	logger, buf := bufferLogger(0)
	c := Common{Logger: logger}
	fail := func(name string, failure error) {
		func() (err error) {
			ae := NewAuditEvent(name, nil)
			defer c.auditDone(ae, &err)
			return failure
		}()
	}
	fail("A.WrongTOTP", errs.Wrap(errs.ErrUserWrongTOTP))
	fail("A.WrongPassword", errs.ErrAuthenticationFailed)
	fail("A.Paused", errs.Wrap(errs.ErrCampaignAlreadyPaused))
	fail("A.Closed", errs.ErrCampaignAlreadyClosed)

	ev := auditLines(t, buf)
	for _, name := range []string{"A.WrongTOTP", "A.WrongPassword"} {
		e := ev[name]
		if len(e) != 1 || e[0]["result"] != "denied" || e[0]["authorized"] != false {
			t.Errorf("%s should be denied: %v", name, e)
		}
	}
	for _, name := range []string{"A.Paused", "A.Closed"} {
		e := ev[name]
		d, _ := e[0]["details"].(map[string]any)
		if len(e) != 1 || e[0]["result"] != "failed" || d["errorClass"] != "state" {
			t.Errorf("%s should be a failed state event: %v", name, e)
		}
	}
}

func TestAuditDoneSkipsSystemFailures(t *testing.T) {
	logger, buf := bufferLogger(0)
	c := Common{Logger: logger}
	system, err := model.NewSystemSession()
	if err != nil {
		t.Fatal(err)
	}
	func() (err error) {
		ae := NewAuditEvent("A.Timer", system)
		defer c.auditDone(ae, &err)
		return errors.New("db locked")
	}()
	// an explicit success of a system action is still written
	func() (err error) {
		ae := NewAuditEvent("A.TimerDone", system)
		defer c.auditDone(ae, &err)
		c.AuditLogAuthorized(ae)
		return nil
	}()
	ev := auditLines(t, buf)
	if len(ev["A.Timer"]) != 0 {
		t.Fatalf("system failures must not be written by auditDone: %v", ev["A.Timer"])
	}
	if len(ev["A.TimerDone"]) != 1 {
		t.Fatalf("system success should be written: %v", ev)
	}
}

func TestAuditDoneNestedAuthorizationIsDenied(t *testing.T) {
	logger, buf := bufferLogger(0)
	c := Common{Logger: logger}
	func() (err error) {
		ae := NewAuditEvent("A.Nested", nil)
		defer c.auditDone(ae, &err)
		return errs.Wrap(errs.ErrAuthorizationFailed)
	}()
	out := buf.String()
	if !strings.Contains(out, `"result":"denied"`) || !strings.Contains(out, `"authorized":false`) {
		t.Fatalf("nested authorization error should be denied: %q", out)
	}
}

// a question back to the user writes no event
func TestAuditSkipWritesNothing(t *testing.T) {
	logger, buf := bufferLogger(0)
	c := Common{Logger: logger}
	func() (err error) {
		ae := NewAuditEvent("A.Prompt", nil)
		defer c.auditDone(ae, &err)
		ae.skip()
		return errors.New("lure code is already in use")
	}()
	if buf.Len() != 0 {
		t.Fatalf("a skipped event must write nothing: %q", buf.String())
	}
}

func auditEventsNamed(t *testing.T, out string, name string) []map[string]any {
	t.Helper()
	var ev []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["name"] == name {
			ev = append(ev, m)
		}
	}
	return ev
}

// bufferLogger returns a logger at level that writes JSON lines to the buffer
func bufferLogger(level zapcore.Level) (*zap.SugaredLogger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	core := zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
		zapcore.AddSync(buf),
		level,
	)
	return zap.New(core).Sugar(), buf
}

func TestCommonAuditLogUsesAuditLogger(t *testing.T) {
	mainLogger, mainBuf := bufferLogger(zapcore.ErrorLevel)
	auditLogger, auditBuf := bufferLogger(zapcore.InfoLevel)
	c := Common{Logger: mainLogger, AuditLogger: auditLogger}
	c.AuditLogAuthorized(NewAuditEvent("Test.Event", nil))
	if !strings.Contains(auditBuf.String(), `"name":"Test.Event"`) {
		t.Fatalf("expected the event in the audit logger, got %q", auditBuf.String())
	}
	if mainBuf.Len() != 0 {
		t.Fatalf("audit should not go through the main logger when an audit logger is set")
	}
}

func TestCommonAuditLogFallsBackToLogger(t *testing.T) {
	mainLogger, mainBuf := bufferLogger(zapcore.InfoLevel)
	c := Common{Logger: mainLogger}
	c.AuditLogNotAuthorized(NewAuditEvent("Test.Event", nil))
	if !strings.Contains(mainBuf.String(), `"name":"Test.Event"`) {
		t.Fatalf("expected fallback to main logger, got %q", mainBuf.String())
	}
}

func TestAuditURLDropsUserInfo(t *testing.T) {
	got := auditURL("https://user:hunter2@box.example.test/path")
	if strings.Contains(got, "hunter2") || strings.Contains(got, "user") {
		t.Fatalf("user info must not be logged: %s", got)
	}
	if got != "https://box.example.test/path" {
		t.Fatalf("unexpected url: %s", got)
	}
}

func TestAuditURLMalformed(t *testing.T) {
	for _, u := range []string{"user:secret@bb.example", "https:user:secret@bb.example", "https:/user:secret@bb.example"} {
		if got := auditURL(u); strings.Contains(got, "secret") {
			t.Errorf("%q leaked as %q", u, got)
		}
	}
}
