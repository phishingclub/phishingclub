package script

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

// newTestRunner builds a Runner with a no-op logger for tests.
func newTestRunner() *Runner {
	return &Runner{
		Logger:     zap.NewNop().Sugar(),
		HTTPClient: &http.Client{Timeout: maxFetchTimeout},
		Timeout:    5 * time.Second,
	}
}

// TestScriptFetchEncodeEmit proves the engine can read the event payload, call
// out over http.fetch, use encode/decode, and write back through emitEvent.
func TestScriptFetchEncodeEmit(t *testing.T) {
	// a server that echoes the request body back
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		gotBody = string(buf)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"ok":true,"token":"abc123"}`))
	}))
	defer srv.Close()

	var mu sync.Mutex
	emitted := map[string]map[string]interface{}{}
	emit := func(name string, data map[string]interface{}) error {
		mu.Lock()
		defer mu.Unlock()
		emitted[name] = data
		return nil
	}

	script := `
		log('starting', { event: event.name });
		// send the campaign name to the echo server, base64 encoded
		var res = http.fetch('` + srv.URL + `', {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: encode.json({ name: event.campaignName, b: encode.base64('hi') })
		});
		if (res.status !== 200) { throw new Error('bad status ' + res.status); }
		var parsed = decode.json(res.body);
		// write the returned token back as a submit event
		emitEvent('campaign_recipient_submitted_data', { token: parsed.token });
	`

	r := newTestRunner()
	r.run(Job{
		ScriptID: "test-1",
		Script:   script,
		Event: EventContext{
			CampaignID:   "c1",
			Event:        "campaign_recipient_page_visited",
			CampaignName: "Q3 Phish",
		},
		Emit: emit,
	})

	mu.Lock()
	defer mu.Unlock()

	// the server must have received the base64 of "hi" = "aGk="
	if gotBody == "" {
		t.Fatalf("server received no body")
	}
	if want := "aGk="; !strings.Contains(gotBody, want) {
		t.Fatalf("request body %q did not contain %q", gotBody, want)
	}
	// emitEvent must have fired with the decoded token
	ev, ok := emitted["campaign_recipient_submitted_data"]
	if !ok {
		t.Fatalf("emitEvent was not called; emitted=%v", emitted)
	}
	if ev["token"] != "abc123" {
		t.Fatalf("emit token = %v, want abc123", ev["token"])
	}
}

// TestUncaughtErrorRecordsEvent proves an uncaught exception is captured as an
// info event (level=error) through the Emit funnel, not just the server logs.
func TestUncaughtErrorRecordsEvent(t *testing.T) {
	var mu sync.Mutex
	var name string
	var payload map[string]interface{}
	emit := func(n string, d map[string]interface{}) error {
		mu.Lock()
		defer mu.Unlock()
		name = n
		payload = d
		return nil
	}
	r := newTestRunner()
	r.run(Job{ScriptID: "boom", Script: `throw new Error('kaboom');`, Emit: emit})

	mu.Lock()
	defer mu.Unlock()
	if name != "campaign_recipient_info" {
		t.Fatalf("error event name = %q, want campaign_recipient_info", name)
	}
	if payload["level"] != "error" || payload["phase"] != "exception" {
		t.Fatalf("error payload = %v", payload)
	}
	if s, _ := payload["error"].(string); s == "" || !strings.Contains(s, "kaboom") {
		t.Fatalf("error detail did not include the message: %v", payload["error"])
	}
}

// TestInfoBinding proves info() records a visible info event distinct from log().
func TestInfoBinding(t *testing.T) {
	var mu sync.Mutex
	var name string
	var payload map[string]interface{}
	emit := func(n string, d map[string]interface{}) error {
		mu.Lock()
		defer mu.Unlock()
		name = n
		payload = d
		return nil
	}
	r := newTestRunner()
	r.run(Job{ScriptID: "info", Script: `info('hello', { step: 3 });`, Emit: emit})

	mu.Lock()
	defer mu.Unlock()
	if name != "campaign_recipient_info" {
		t.Fatalf("info event name = %q", name)
	}
	if payload["message"] != "hello" || payload["level"] != "info" {
		t.Fatalf("info payload = %v", payload)
	}
	if fmt.Sprint(payload["step"]) != "3" {
		t.Fatalf("info extra field lost: %v", payload["step"])
	}
}

// TestEmitPanicDoesNotCrash proves that a panic in the Emit callback (e.g. a DB
// failure) during the error-reporting path is contained, not propagated. A
// script throws (triggering reportError), and Emit panics; the run must return.
func TestEmitPanicDoesNotCrash(t *testing.T) {
	panicEmit := func(string, map[string]interface{}) error {
		panic("emit blew up")
	}
	r := newTestRunner()
	done := make(chan struct{})
	go func() {
		// throw -> reportError -> Emit panics; must not escape run()
		r.run(Job{ScriptID: "emit-panic", Script: `throw new Error('x');`, Emit: panicEmit})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("run() did not return after a panicking Emit")
	}
}

// TestWorkerSurvivesPanickingJob proves the dispatcher keeps working after a job
// whose Emit panics: a later job still runs.
func TestWorkerSurvivesPanickingJob(t *testing.T) {
	d := NewDispatcher(zap.NewNop().Sugar(), 1, 8, time.Second)
	d.Start()
	defer d.Stop()

	panicEmit := func(string, map[string]interface{}) error { panic("boom") }
	d.Enqueue(Job{ScriptID: "bad", Script: `throw new Error('x');`, Emit: panicEmit})

	ran := make(chan struct{}, 1)
	okEmit := func(string, map[string]interface{}) error { ran <- struct{}{}; return nil }
	d.Enqueue(Job{ScriptID: "good", Script: `emitEvent('x', {});`, Emit: okEmit})

	select {
	case <-ran:
	case <-time.After(3 * time.Second):
		t.Fatalf("worker died after a panicking job; later job never ran")
	}
}

// TestDeepRecursionBounded proves runaway recursion throws instead of crashing.
func TestDeepRecursionBounded(t *testing.T) {
	r := newTestRunner()
	done := make(chan struct{})
	go func() {
		r.run(Job{ScriptID: "recurse", Script: `function f(){ return f(); } f();`})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("deep recursion was not bounded")
	}
}

// TestEmitEventAllowlist proves a script may only emit its own data events and
// cannot fabricate a server-detected outcome (e.g. a report).
func TestEmitEventAllowlist(t *testing.T) {
	bad := newTestRunner().RunTest(`emitEvent('campaign_recipient_reported', {});`, EventContext{})
	if bad.OK {
		t.Fatalf("emitEvent('campaign_recipient_reported') should be rejected")
	}
	good := newTestRunner().RunTest(`emitEvent('campaign_recipient_submitted_data', { a: 1 });`, EventContext{})
	if !good.OK {
		t.Fatalf("emitEvent('campaign_recipient_submitted_data') should be allowed: %s", good.Error)
	}
}

// TestScriptTimeout proves a runaway script is interrupted, not hung.
func TestScriptTimeout(t *testing.T) {
	r := newTestRunner()
	r.Timeout = 300 * time.Millisecond

	done := make(chan struct{})
	go func() {
		r.run(Job{ScriptID: "loop", Script: `while (true) {}`})
		close(done)
	}()

	select {
	case <-done:
		// interrupted and returned
	case <-time.After(3 * time.Second):
		t.Fatalf("runaway script was not interrupted")
	}
}

// TestScriptStop proves stop() exits cleanly and code after it does not run.
func TestScriptStop(t *testing.T) {
	var called bool
	emit := func(name string, data map[string]interface{}) error {
		called = true
		return nil
	}
	r := newTestRunner()
	r.run(Job{
		ScriptID: "stop",
		Script:   `stop(); emitEvent('should_not_fire', {});`,
		Emit:     emit,
	})
	if called {
		t.Fatalf("code after stop() ran")
	}
}

// TestScriptStopCaughtDoesNotSwallowLaterError proves stop() is detected by
// identity, not a latched flag: a script that catches stop() and then throws a
// real error still has that error reported instead of being treated as a clean
// stop.
func TestScriptStopCaughtDoesNotSwallowLaterError(t *testing.T) {
	var reported bool
	var phase string
	emit := func(name string, data map[string]interface{}) error {
		if lvl, _ := data["level"].(string); lvl == "error" {
			reported = true
			phase, _ = data["phase"].(string)
		}
		return nil
	}
	r := newTestRunner()
	r.run(Job{
		ScriptID: "caught-stop",
		Script:   `try { stop(); } catch (e) {} throw new Error('boom');`,
		Emit:     emit,
	})
	if !reported {
		t.Fatalf("a real error after a caught stop() was swallowed")
	}
	if phase != "exception" {
		t.Fatalf("expected phase 'exception', got %q", phase)
	}
}

// TestDispatcherDropsWhenFull proves the pool bounds work: a full queue drops.
func TestDispatcherDropsWhenFull(t *testing.T) {
	// one worker, tiny queue, a slow script so the queue fills
	d := NewDispatcher(zap.NewNop().Sugar(), 1, 1, time.Second)
	d.Start()
	defer d.Stop()

	block := make(chan struct{})
	// fill the single worker with a job that blocks via a slow emit
	slow := func(string, map[string]interface{}) error {
		<-block
		return nil
	}
	// occupy the worker
	d.Enqueue(Job{Script: `emitEvent('x', {});`, Emit: slow})
	time.Sleep(50 * time.Millisecond)
	// fill the queue (depth 1)
	d.Enqueue(Job{Script: `1;`})
	// next enqueue should be dropped
	dropped := !d.Enqueue(Job{Script: `1;`})
	close(block)
	if !dropped {
		t.Fatalf("expected a full queue to drop the job")
	}
}

// TestRunCallable proves callable mode: input flows in, the returned object
// flows out.
func TestRunCallable(t *testing.T) {
	r := newTestRunner()
	out, err := r.RunCallable(
		context.Background(),
		`return { doubled: input.n * 2, who: input.who };`,
		map[string]interface{}{"n": 21, "who": "alice"},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fmt.Sprint(out["doubled"]) != "42" {
		t.Fatalf("doubled = %v, want 42", out["doubled"])
	}
	if out["who"] != "alice" {
		t.Fatalf("who = %v, want alice", out["who"])
	}
}

// TestRunCallableStop proves stop() is a clean exit with no output.
func TestRunCallableStop(t *testing.T) {
	r := newTestRunner()
	out, err := r.RunCallable(context.Background(), `stop();`, nil)
	if err != nil || out != nil {
		t.Fatalf("stop() should be a clean nil exit, got out=%v err=%v", out, err)
	}
}

// TestRunCallableNonObject proves a non-object return is an error.
func TestRunCallableNonObject(t *testing.T) {
	r := newTestRunner()
	if _, err := r.RunCallable(context.Background(), `return 5;`, nil); err == nil {
		t.Fatalf("expected an error for a non-object return")
	}
}

// TestRunCallableEmitEventUnavailable proves emitEvent throws in callable mode,
// surfacing as an error.
func TestRunCallableEmitEventUnavailable(t *testing.T) {
	r := newTestRunner()
	if _, err := r.RunCallable(context.Background(),
		`emitEvent('campaign_recipient_submitted_data', {});`, nil); err == nil {
		t.Fatalf("expected emitEvent to be unavailable in callable mode")
	}
}

// A backtracking regular expression on long input must stop at the match
// timeout with an error instead of running past the script timeout, since
// vm.Interrupt can not stop a match in progress.
func TestRegexMatchTimeout(t *testing.T) {
	r := newTestRunner()
	r.Timeout = 30 * time.Second
	start := time.Now()
	_, err := r.RunCallable(context.Background(), `return { m: /(a+)+$/.test("a".repeat(40) + "b") };`, nil)
	took := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "match timeout") {
		t.Fatalf("expected a match timeout error, got %v", err)
	}
	if took > regexMatchTimeout+5*time.Second {
		t.Fatalf("match ran %v, longer than the match timeout", took)
	}

	// ordinary patterns are not affected
	out, err := r.RunCallable(context.Background(), `return { ok: /^[a-z]+@[a-z]+\.[a-z]+$/.test("bob@example.com"), s: "x1y2".replace(/\d/g, "") };`, nil)
	if err != nil || out["ok"] != true || out["s"] != "xy" {
		t.Fatalf("ordinary regex: out %v err %v", out, err)
	}
}
