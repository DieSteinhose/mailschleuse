package web

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/diesteinhose/mailschleuse/internal/mailparse"
	"github.com/diesteinhose/mailschleuse/internal/store"
)

func getDraft(t *testing.T, url string) (*http.Response, ComposeRequest) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var draft ComposeRequest
	json.Unmarshal(raw, &draft)
	return resp, draft
}

const ticketMail = "From: Helpdesk <helpdesk@example.com>\r\n" +
	"To: \"Doe, Jane\" <jane@example.com>\r\n" +
	"Subject: [Ticket#4711] Printer on floor 2\r\n" +
	"Message-ID: <ticket-4711-2@helpdesk.example.com>\r\n" +
	"In-Reply-To: <jane-1@example.com>\r\n" +
	"References: <jane-1@example.com>\r\n" +
	"\t<ticket-4711-1@helpdesk.example.com>\r\n" +
	"\r\n" +
	"We received your request.\r\n" +
	"\r\n" +
	"> quoted before\r\n"

func TestReplyDraftThreadsTheAnswer(t *testing.T) {
	srv, messages := newTestServer(t, func(o *Options) { o.ReplyMailbox = "inbox" })
	msg, err := messages.Deliver("outbox", "smtp", store.Envelope{From: "bounce@example.com", To: []string{"jane@example.com"}}, []byte(ticketMail))
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}

	resp, draft := getDraft(t, srv.URL+"/api/messages/"+msg.ID+"/reply")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if draft.Mailbox != "inbox" {
		t.Errorf("mailbox = %q, want inbox", draft.Mailbox)
	}
	if draft.From != "jane@example.com" {
		t.Errorf("from = %q, want the bare address (the name holds a comma)", draft.From)
	}
	if len(draft.To) != 1 || draft.To[0] != "Helpdesk <helpdesk@example.com>" {
		t.Errorf("to = %q", draft.To)
	}
	if draft.Subject != "AW: [Ticket#4711] Printer on floor 2" {
		t.Errorf("subject = %q", draft.Subject)
	}
	if got := draft.Headers["In-Reply-To"]; got != "<ticket-4711-2@helpdesk.example.com>" {
		t.Errorf("In-Reply-To = %q", got)
	}
	wantRefs := "<jane-1@example.com> <ticket-4711-1@helpdesk.example.com> <ticket-4711-2@helpdesk.example.com>"
	if got := draft.Headers["References"]; got != wantRefs {
		t.Errorf("References = %q, want %q", got, wantRefs)
	}
	if !strings.Contains(draft.Text, "> We received your request.\n") || !strings.Contains(draft.Text, ">> quoted before\n") {
		t.Errorf("original not quoted:\n%s", draft.Text)
	}

	// The draft is a valid compose request: posting it delivers a threaded mail.
	body, _ := json.Marshal(draft)
	resp, payload := postJSON(t, srv.URL+"/api/messages", string(body))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("compose status %d: %v", resp.StatusCode, payload)
	}
	stored, ok := messages.Get(payload["id"].(string))
	if !ok {
		t.Fatal("reply not stored")
	}
	raw := string(stored.Raw())
	for _, want := range []string{
		"In-Reply-To: <ticket-4711-2@helpdesk.example.com>\r\n",
		"References: " + wantRefs + "\r\n",
		"Subject: AW: [Ticket#4711] Printer on floor 2\r\n",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("stored reply lacks %q:\n%s", want, raw)
		}
	}
	if stored.Mailbox != "inbox" {
		t.Errorf("reply landed in %q", stored.Mailbox)
	}
}

func TestReplyDraftMailboxSelection(t *testing.T) {
	srv, messages := newTestServer(t, nil)
	msg, _ := messages.Deliver("outbox", "smtp", store.Envelope{}, []byte(ticketMail))

	// No reply mailbox configured: stay where the original is.
	if _, draft := getDraft(t, srv.URL+"/api/messages/"+msg.ID+"/reply"); draft.Mailbox != "outbox" {
		t.Errorf("default mailbox = %q, want outbox", draft.Mailbox)
	}
	if _, draft := getDraft(t, srv.URL+"/api/messages/"+msg.ID+"/reply?mailbox=inbox"); draft.Mailbox != "inbox" {
		t.Errorf("explicit mailbox = %q, want inbox", draft.Mailbox)
	}
	if resp, _ := getDraft(t, srv.URL+"/api/messages/"+msg.ID+"/reply?mailbox=nope"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown mailbox status = %d", resp.StatusCode)
	}
	if resp, _ := getDraft(t, srv.URL+"/api/messages/missing/reply"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown message status = %d", resp.StatusCode)
	}
}

func TestReplySubject(t *testing.T) {
	for in, want := range map[string]string{
		"Printer offline":     "AW: Printer offline",
		"AW: Printer offline": "AW: Printer offline",
		"Re: Printer offline": "Re: Printer offline",
		"RE[2]: Printer":      "RE[2]: Printer",
		"Antw: Drucker":       "Antw: Drucker",
		"Reminder: Drucker":   "AW: Reminder: Drucker",
		"":                    "AW:",
	} {
		if got := replySubject(in); got != want {
			t.Errorf("replySubject(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReplyReferencesFallBackToInReplyTo(t *testing.T) {
	p := mailparse.Parse([]byte("Message-ID: <b@x>\r\nIn-Reply-To: <a@x>\r\n\r\nhi\r\n"))
	if got := strings.Join(referencesOf(p), " "); got != "<a@x>" {
		t.Errorf("references = %q", got)
	}
	if got := normalizeMsgID("bare@x"); got != "<bare@x>" {
		t.Errorf("normalizeMsgID = %q", got)
	}
	if got := normalizeMsgID(""); got != "" {
		t.Errorf("normalizeMsgID(empty) = %q", got)
	}
}
