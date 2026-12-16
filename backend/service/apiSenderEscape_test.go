package service

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/model"
)

// renderAPI renders an API sender template for a place of the request
func renderAPI(t *testing.T, text string, ctx apiContext, data map[string]any) string {
	t.Helper()
	tmpl, err := parseAPITemplate("test", text, TemplateFuncs(), ctx)
	if err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, data); err != nil {
		t.Fatalf("execute %q: %v", text, err)
	}
	return out.String()
}

// TestAPISenderEscapesByPlace: data of the recipient that an API sender
// inserts can not change the request around it. A name with a quote stays one
// JSON string, an email can not add a URL parameter, and a line break can not
// reach a header. What the operator wrote keeps working as before.
func TestAPISenderEscapesByPlace(t *testing.T) {
	hostile := `x","to":"other@example.test`
	data := map[string]any{
		"FirstName":    hostile,
		"LastName":     "O'Neil \\ \"Mac\"\nline",
		"Email":        "a@example.test&admin=1",
		"Subject":      `Your "invoice"`,
		"Content":      `<p class=\"a\">hi</p>`,
		"ContentRaw":   `<p class="a">hi</p>`,
		"CustomField1": "https://api.example.test/v1/send",
		"APIKey":       "key",
	}

	// JSON body: still valid, and the hostile name is the value of one key
	body := renderAPI(t,
		`{"to":"{{.Email}}","name":"{{.FirstName}} {{.LastName}}","subject":"{{.Subject}}","html":"{{.Content}}","b64":"{{base64 .FirstName}}","n":{{randInt 5 5}}{{if .FirstName}},"has":"{{.FirstName}}"{{end}}}`,
		apiContextJSON, data)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("the body is not valid JSON: %v\n%s", err, body)
	}
	if parsed["to"] != data["Email"] {
		t.Fatalf("the recipient of the send was changed: %v", parsed["to"])
	}
	if parsed["name"] != hostile+" "+data["LastName"].(string) || parsed["has"] != hostile {
		t.Fatalf("the name was not kept as one value: %v", parsed["name"])
	}
	if parsed["subject"] != data["Subject"] || parsed["html"] != data["ContentRaw"] || parsed["n"] != float64(5) {
		t.Fatalf("subject, content or number changed: %v", parsed)
	}
	if len(parsed) != 7 {
		t.Fatalf("keys were added to the body: %v", parsed)
	}
	// Content is not escaped a second time however it is read, and a custom
	// field of the operator may hold a piece of JSON
	body = renderAPI(t,
		`{"from":{{.CustomField2}},{{with .APIKey}}"html":"{{$.Content}}","h2":"{{$.Content | printf "%s"}}","t":"{{$.OAuthAccessToken}}"{{end}}}`,
		apiContextJSON, map[string]any{"CustomField2": `{"email":"a@example.test"}`, "APIKey": "key", "Content": data["Content"]})
	parsed = map[string]any{}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("the body is not valid JSON: %v\n%s", err, body)
	}
	if parsed["html"] != data["ContentRaw"] || parsed["h2"] != data["ContentRaw"] {
		t.Fatalf("the content was escaped twice: %v", parsed)
	}
	if from, ok := parsed["from"].(map[string]any); !ok || from["email"] != "a@example.test" {
		t.Fatalf("the JSON of a custom field was changed: %v", parsed["from"])
	}
	if parsed["t"] != "<no value>" {
		t.Fatalf("a value that is not set: %v", parsed["t"])
	}
	// content joined with recipient data is escaped
	if got := renderAPI(t, `{{printf "%s%s" .ContentRaw .FirstName}}`, apiContextJSON, map[string]any{"ContentRaw": "a", "FirstName": `"`}); got != `a\"` {
		t.Fatalf("content joined with a name: %q", got)
	}
	// ContentRaw goes in as it is
	if got := renderAPI(t, `{{.ContentRaw}}`, apiContextJSON, data); got != data["ContentRaw"] {
		t.Fatalf("ContentRaw was changed: %q", got)
	}

	// URL: recipient data is escaped once, the operator's own URL is kept
	url := renderAPI(t, `{{.CustomField1}}?email={{.Email}}&e2={{urlEscape .Email}}&n={{.FirstName | printf "%s"}}`, apiContextURL, data)
	if !strings.HasPrefix(url, "https://api.example.test/v1/send?email=a%40example.test%26admin%3D1&e2=a%40example.test%26admin%3D1&n=") {
		t.Fatalf("url: %s", url)
	}
	if strings.Count(url, "&") != 2 || strings.Contains(url, `"`) {
		t.Fatalf("recipient data added to the url: %s", url)
	}
	// a variable may hold recipient data
	if got := renderAPI(t, `{{$n := .Email}}?e={{$n}}`, apiContextURL, data); got != "?e=a%40example.test%26admin%3D1" {
		t.Fatalf("url from a variable: %s", got)
	}

	// XML body
	if got := renderAPI(t, `<to>{{.FirstName}}</to><k>{{.APIKey}}</k>`, apiContextXML, map[string]any{"FirstName": "a</to><to>b", "APIKey": "key"}); got != `<to>a&lt;/to&gt;&lt;to&gt;b</to><k>key</k>` {
		t.Fatalf("xml: %s", got)
	}

	// the content of the message holds recipient data too
	form := renderAPI(t, `To={{.Phone}}&Body={{.ContentRaw}}&c={{.RandomRecipient.FirstName}}&d={{index .RandomRecipient "FirstName"}}`, apiContextURL, map[string]any{
		"Phone": "+4511111111", "ContentRaw": "Hi x&To=+4599999999",
		"RandomRecipient": map[string]any{"FirstName": "a&To=evil"},
	})
	if strings.Count(form, "&") != 3 || strings.Count(form, "To=") != 1 {
		t.Fatalf("recipient data added a form value: %s", form)
	}
	if got := renderAPI(t, `<msg>{{.Content}}</msg>`, apiContextXML, map[string]any{"Content": "</msg><to>x</to>"}); strings.Contains(got, "<to>") {
		t.Fatalf("content added markup: %s", got)
	}
	// a value that is only dots can not step out of a path
	if got := renderAPI(t, `/contacts/{{.ExtraIdentifier}}/messages`, apiContextURL, map[string]any{"ExtraIdentifier": ".."}); strings.Contains(got, "/../") {
		t.Fatalf("path: %s", got)
	}

	// header: no line break
	if got := renderAPI(t, `Bearer {{.APIKey}} {{.LastName}}`, apiContextHeader, data); strings.ContainsAny(got, "\r\n") {
		t.Fatalf("a line break reached a header: %q", got)
	}

	// a body of an unknown kind is not touched
	if got := renderAPI(t, `Hi {{.FirstName}}`, apiContextPlain, data); got != "Hi "+hostile {
		t.Fatalf("plain body: %q", got)
	}
}

// TestAPIBodyContext: the kind of body is read from the content type header
// and else from how the body starts
func TestAPIBodyContext(t *testing.T) {
	cases := []struct {
		contentType, body string
		want              apiContext
	}{
		{"application/json; charset=utf-8", "anything", apiContextJSON},
		{"application/x-www-form-urlencoded", "a={{.Email}}", apiContextURL},
		{"text/xml", "<a/>", apiContextXML},
		{"text/plain", `{"a":1}`, apiContextJSON},
		{"", `{{if .Phone}}{"to":"{{.Phone}}"}{{end}}`, apiContextJSON},
		{"", `{{/* note */}} <?xml version="1.0"?><a/>`, apiContextXML},
		{"text/plain", `Hi {{.FirstName}}`, apiContextPlain},
		{"", ` {"to":"{{.Email}}"}`, apiContextJSON},
		{"", `[{"to":"{{.Email}}"}]`, apiContextJSON},
		{"", `{{.ContentRaw}}`, apiContextPlain},
		{"", `to={{.Email}}`, apiContextPlain},
	}
	for _, c := range cases {
		if got := apiBodyContext(c.contentType, c.body); got != c.want {
			t.Errorf("content type %q body %q: got %d, want %d", c.contentType, c.body, got, c.want)
		}
	}
}

// TestAPISenderHeadersAreTemplates checks the key and the value of a request
// header are filled with the data of the recipient
func TestAPISenderHeadersAreTemplates(t *testing.T) {
	headers, err := model.NewAPISenderHeader("X-{{.FirstName}}: Bearer {{.APIKey}} for {{.Email}}\nX-Plain: fixed")
	if err != nil {
		t.Fatalf("headers: %v", err)
	}
	sender := &model.APISender{RequestHeaders: nullable.NewNullableWithValue(*headers)}
	data := map[string]any{"FirstName": "Ann", "APIKey": "key", "Email": "ann@example.test"}

	got, err := (&APISender{}).buildHeader(sender, &data, TemplateFuncs())
	if err != nil {
		t.Fatalf("build headers: %v", err)
	}
	if len(got) != 2 || got[0].Key != "X-Ann" || got[0].Value != "Bearer key for ann@example.test" {
		t.Fatalf("header was not rendered: %+v", got)
	}
	if got[1].Key != "X-Plain" || got[1].Value != "fixed" {
		t.Fatalf("a plain header changed: %+v", got[1])
	}
}
