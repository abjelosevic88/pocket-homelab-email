package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-email/internal/store"
)

// recordsEnv is the test server behind a fake Core whose tokens
// pcx_<alice|bob>_<records|export|read> are links acting for that person
// with pocket:records, move:export or mail:read.
func recordsEnv(t *testing.T) (*testEnv, *map[string]any) {
	t.Helper()
	e := newTestServer(t)
	scopes := map[string]string{"records": core.ScopeRecords, "export": core.ScopeMoveExport, "read": "mail:read"}
	manifest := map[string]any{}
	fc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/apps/register":
			_ = json.NewDecoder(r.Body).Decode(&manifest)
			io.WriteString(w, `{}`)
		case "/api/v1/auth/introspect":
			var in struct{ Token string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			parts := strings.Split(in.Token, "_")
			if len(parts) != 3 || parts[0] != "pcx" || scopes[parts[2]] == "" {
				io.WriteString(w, `{"active":false}`)
				return
			}
			email := parts[1] + "@example.com"
			fmt.Fprintf(w, `{"active":true,"kind":"delegated","scope":%q,"audience":"mail","user":{"id":1,"sub":%q,"email":%q,"name":%q,"role":"member"},"app":{"id":11,"slug":"insights","name":"Pocket Insights"}}`,
				scopes[parts[2]], email, email, parts[1])
		default:
			io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(fc.Close)
	e.s.cfg.CoreURL, e.s.cfg.CoreRegistrationKey = fc.URL, "key"
	e.s.core = core.New(fc.URL, core.Options{Token: "pca_mail", DB: e.s.store.DB})
	return e, &manifest
}

// What a message holds that must never leave through pocket:records.
const (
	secretSubject  = "Quarterly salary review for Alice"
	secretBody     = "The new salary is confidential: please keep this between us."
	secretSnippet  = "The new salary is confidential"
	secretFileName = "salary-letter.pdf"
	secretFile     = "%PDF-1.7 salary letter bytes"
	secretMsgID    = "tracking-7f3a@hr.example"
)

func TestRecordsContract(t *testing.T) {
	e, manifest := recordsEnv(t)
	ctx := context.Background()
	recent := time.Now().UTC().AddDate(0, -1, 0).Format(time.RFC3339)

	// a message of Alice's that fills every listed field (cc, an attachment,
	// read) and carries everything that must stay here
	work := e.folder(t, e.acct, "Work", "")
	full := store.Message{UserID: e.alice.ID, AccountID: e.acct.ID, FolderID: work.ID, UID: 900, MessageID: secretMsgID,
		Subject: secretSubject, Snippet: secretSnippet, BodyText: secretBody, BodyHTML: "<p>" + secretBody + "</p>", BodyFetched: true,
		From: store.Address{Name: "Hana Ruiz", Addr: "Hana@HR.example"}, To: []store.Address{{Name: "Alice", Addr: "alice@example.com"}},
		Cc: []store.Address{{Name: "Boss", Addr: "boss@hr.example"}}, Bcc: []store.Address{{Name: "Hidden", Addr: "hidden-bcc@hr.example"}},
		Date: recent, Size: 48213, Seen: true}
	if err := e.s.store.InsertMessage(ctx, &full, []store.Attachment{{Part: "2", Filename: secretFileName, MIME: "application/pdf", Size: 28, Data: []byte(secretFile)}}); err != nil {
		t.Fatal(err)
	}
	reply := e.put(t, e.sent, store.Message{Subject: "Re: " + secretSubject, InReplyTo: secretMsgID, From: store.Address{Name: "Alice", Addr: "alice@example.com"},
		To: []store.Address{{Addr: "hana@hr.example"}}, Date: recent, Seen: true})
	// older than the window: left out
	old := e.put(t, e.inbox, store.Message{Subject: "Old news", Date: time.Now().UTC().AddDate(-3, 0, 0).Format(time.RFC3339)})
	// Bob's message
	bobInbox := e.folder(t, e.bobAcct, "INBOX", "inbox")
	bobMsg := e.put(t, bobInbox, store.Message{Subject: "Bob's private thing", From: store.Address{Name: "Carla", Addr: "carla@bob-only.example"}, Date: recent})

	code, body := e.raw("pcx_alice_records", "GET", core.RecordsPath, "", nil)
	if code != 200 {
		t.Fatalf("records → %d %s", code, body)
	}
	var out core.RecordList
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Format != "pocket-records/1" || !out.Filtered || !out.Full || out.Meta["schema_version"] != "1" || out.Meta["app"] != "pocket-mail" || out.Meta["window"] == nil {
		t.Fatalf("answer: %s", body)
	}
	if c, _ := out.Meta["cut"].(float64); c != 0 {
		t.Fatalf("cut %v", out.Meta["cut"])
	}

	// every listed field appears in at least one record, nothing else does
	seen := map[string]bool{}
	ids := map[string]map[string]any{}
	for _, ch := range out.Changes {
		if ch.Kind != "message" || ch.Op != "upsert" {
			t.Fatalf("entry %+v", ch)
		}
		for _, p := range core.RecordPaths(ch.Record) {
			seen[p] = true
		}
		ids[ch.ID] = ch.Record.(map[string]any)
	}
	allowed := map[string]bool{}
	for _, f := range messageFields {
		allowed[f] = true
		if !seen[f] {
			t.Errorf("listed field %s is in no record", f)
		}
	}
	for p := range seen {
		if !allowed[p] {
			t.Errorf("unlisted field %s was sent", p)
		}
	}

	// Alice's three recent messages plus the reply; not the old one, not Bob's
	want := []string{fmt.Sprint(e.msg.ID), fmt.Sprint(full.ID), fmt.Sprint(reply.ID)}
	for _, id := range want {
		if ids[id] == nil {
			// the fixture messages of newTestServer are dated 2026-10; they count only inside the window
			if id == fmt.Sprint(e.msg.ID) && e.msg.Date < time.Now().UTC().AddDate(0, -recordsMonths, 0).Format(time.RFC3339) {
				continue
			}
			t.Errorf("message %s missing", id)
		}
	}
	if ids[fmt.Sprint(old.ID)] != nil {
		t.Error("a message older than the window was listed")
	}
	if ids[fmt.Sprint(bobMsg.ID)] != nil || strings.Contains(string(body), "bob-only.example") || strings.Contains(string(body), "Bob's private") {
		t.Errorf("Bob's message in Alice's answer: %s", body)
	}
	f := ids[fmt.Sprint(full.ID)]
	from, _ := f["from"].(map[string]any)
	if f["folder"] != "Work" || from["name"] != "Hana Ruiz" || from["addr"] != "hana@hr.example" || f["attachments"] != float64(1) ||
		f["size"] != float64(48213) || f["seen"] != true || fmt.Sprint(f["cc"]) != "[boss@hr.example]" || fmt.Sprint(f["to"]) != "[alice@example.com]" {
		t.Errorf("record %v", f)
	}
	if th := ids[fmt.Sprint(reply.ID)]["thread"]; th == "" || th != f["thread"] {
		t.Errorf("the reply is not in the same thread: %v vs %v", th, f["thread"])
	}

	// nothing private crossed: no subject, text, snippet, attachment name or
	// bytes, Message-ID, Bcc or the first fixture's subject and text
	for _, s := range []string{secretSubject, secretBody, secretSnippet, secretFileName, secretFile, secretMsgID, "hidden-bcc",
		e.msg.Subject, e.msg.BodyText, "invoice.pdf", "%PDF-test", "inv-1@shop.example", "Hello"} {
		if strings.Contains(string(body), s) {
			t.Errorf("the answer holds %q", s)
		}
	}
	for _, k := range []string{`"subject"`, `"snippet"`, `"body`, `"filename"`, `"bcc"`, `"message_id"`} {
		if strings.Contains(string(body), k) {
			t.Errorf("the answer has a %s field", k)
		}
	}

	if path := os.Getenv("RECORDS_FIXTURE"); path != "" {
		var pretty any
		_ = json.Unmarshal(body, &pretty)
		b, _ := json.MarshalIndent(pretty, "", " ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// the link reaches this route and nothing else; other links not this one
	for _, c := range []struct {
		tok, method, path string
		want              []int
	}{
		{"pcx_bob_records", "GET", core.RecordsPath, []int{200}},
		{"pcx_alice_records", "POST", core.RecordsPath, []int{403, 405}},
		{"pcx_alice_records", "GET", "/api/v1/export.json", []int{403}},
		{"pcx_alice_records", "GET", "/api/v1/export.csv", []int{403}},
		{"pcx_alice_records", "GET", core.PortablePath, []int{403}},
		{"pcx_alice_records", "GET", "/api/v1/messages", []int{403}},
		{"pcx_alice_records", "GET", fmt.Sprintf("/api/v1/messages/%d", full.ID), []int{403}},
		{"pcx_alice_records", "GET", "/api/v1/pocket/search?q=salary", []int{403}},
		{"pcx_alice_records", "GET", "/api/v1/backup", []int{403}},
		{"pcx_alice_export", "GET", core.RecordsPath, []int{403}},
		{"pcx_alice_export", "GET", "/api/v1/export.json", []int{200}},
		{"pcx_alice_read", "GET", core.RecordsPath, []int{403}},
	} {
		code, b := e.raw(c.tok, c.method, c.path, "", nil)
		ok := false
		for _, w := range c.want {
			ok = ok || code == w
		}
		if !ok {
			t.Errorf("%s %s %s → %d, want %v (%s)", c.tok, c.method, c.path, code, c.want, b)
		}
	}
	// Bob's own link sees only his message
	_, bobBody := e.raw("pcx_bob_records", "GET", core.RecordsPath, "", nil)
	var bobOut core.RecordList
	_ = json.Unmarshal(bobBody, &bobOut)
	if len(bobOut.Changes) != 1 || bobOut.Changes[0].ID != fmt.Sprint(bobMsg.ID) {
		t.Errorf("bob's answer: %s", bobBody)
	}

	// the manifest offers the scope
	if err := e.s.registerWithCore(ctx); err != nil {
		t.Fatal(err)
	}
	offers, _ := (*manifest)["offers"].([]any)
	var scopes []string
	for _, o := range offers {
		scopes = append(scopes, fmt.Sprint(o.(map[string]any)["scope"]))
	}
	sort.Strings(scopes)
	if !strings.Contains(strings.Join(scopes, " "), core.ScopeRecords) {
		t.Errorf("manifest offers %v", scopes)
	}
}
