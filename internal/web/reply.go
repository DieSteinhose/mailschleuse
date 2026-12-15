package web

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/diesteinhose/mailschleuse/internal/mailparse"
	"github.com/diesteinhose/mailschleuse/internal/store"
)

// replyPrefix matches subjects that already carry a reply marker, in English
// and German, so a thread does not grow "AW: AW: AW:" chains.
var replyPrefix = regexp.MustCompile(`(?i)^\s*(re|aw|antw)\s*(\[\d+\])?\s*:`)

// handleReplyDraft answers GET /api/messages/{id}/reply with a ComposeRequest
// that replies to the message: sender and recipient swapped, "AW:" subject,
// In-Reply-To and References set, original text quoted. The UI loads it into
// the compose dialog; a script can adjust it and POST it to /api/messages.
// That covers the most common troubleshooting case - "the customer answered
// the ticket mail" - without hand-copying a Message-ID.
func (s *Server) handleReplyDraft(w http.ResponseWriter, r *http.Request) {
	msg, ok := s.opts.Store.Get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "no such message")
		return
	}
	mailbox := strings.TrimSpace(r.URL.Query().Get("mailbox"))
	if mailbox != "" && !s.opts.Store.Has(mailbox) {
		writeError(w, http.StatusNotFound, "no such mailbox: %s", mailbox)
		return
	}
	if mailbox == "" {
		mailbox = s.opts.ReplyMailbox
	}
	if mailbox == "" || !s.opts.Store.Has(mailbox) {
		mailbox = msg.Mailbox
	}
	writeJSON(w, http.StatusOK, buildReplyDraft(msg, mailbox))
}

// buildReplyDraft derives the reply from the stored message alone.
func buildReplyDraft(msg *store.Message, mailbox string) ComposeRequest {
	p := msg.Parsed()

	// The replying party is whoever the original was addressed to.
	from := ""
	switch {
	case len(p.To) > 0:
		from = composeAddress(p.To[0])
	case len(msg.Envelope.To) > 0:
		from = msg.Envelope.To[0]
	default:
		from = "customer@example.com"
	}

	// Answer to Reply-To if the sender asked for it, as a mail client would.
	var to []string
	for _, a := range firstNonEmpty(p.ReplyTo, p.From) {
		to = append(to, composeAddress(a))
	}
	if len(to) == 0 && msg.Envelope.From != "" {
		to = []string{msg.Envelope.From}
	}

	headers := map[string]string{}
	if id := normalizeMsgID(p.MessageID); id != "" {
		headers["In-Reply-To"] = id
		headers["References"] = strings.Join(append(referencesOf(p), id), " ")
	}

	return ComposeRequest{
		Mailbox: mailbox,
		From:    from,
		To:      to,
		Subject: replySubject(p.Subject),
		Text:    replyText(p, msg.ReceivedAt),
		Headers: headers,
	}
}

// composeAddress renders an address for ComposeRequest, which splits its
// address fields on commas: a display name such as "Doe, Jane" would be torn
// apart, so such a name is left out.
func composeAddress(a mailparse.Address) string {
	if strings.ContainsAny(a.Name, ",\"<>") {
		return a.Address
	}
	return a.String()
}

func firstNonEmpty(lists ...[]mailparse.Address) []mailparse.Address {
	for _, list := range lists {
		if len(list) > 0 {
			return list
		}
	}
	return nil
}

func replySubject(subject string) string {
	subject = strings.TrimSpace(subject)
	if replyPrefix.MatchString(subject) {
		return subject
	}
	return strings.TrimSpace("AW: " + subject)
}

// referencesOf returns the parent's thread per RFC 5322 3.6.4: its References,
// or failing that a single-id In-Reply-To.
func referencesOf(p *mailparse.Message) []string {
	var refs, inReplyTo string
	for _, h := range p.Headers {
		switch {
		case strings.EqualFold(h.Name, "References") && refs == "":
			refs = h.Value
		case strings.EqualFold(h.Name, "In-Reply-To") && inReplyTo == "":
			inReplyTo = h.Value
		}
	}
	if ids := msgIDs(refs); len(ids) > 0 {
		return ids
	}
	if ids := msgIDs(inReplyTo); len(ids) == 1 {
		return ids
	}
	return nil
}

var msgIDPattern = regexp.MustCompile(`<[^<>\s]+>`)

func msgIDs(value string) []string {
	return msgIDPattern.FindAllString(value, -1)
}

// normalizeMsgID returns the id in angle brackets, or "" if there is none.
func normalizeMsgID(raw string) string {
	raw = strings.TrimSpace(raw)
	if ids := msgIDs(raw); len(ids) > 0 {
		return ids[0]
	}
	if raw == "" || strings.ContainsAny(raw, " \t\r\n<>") {
		return ""
	}
	return "<" + raw + ">"
}

// replyText writes a short answer above the quoted original.
func replyText(p *mailparse.Message, receivedAt time.Time) string {
	var b strings.Builder
	b.WriteString("Hello,\n\nthank you for your message.\n\n")

	original := strings.TrimSpace(p.Text)
	if original == "" {
		return b.String()
	}
	when := p.Date
	if when.IsZero() {
		when = receivedAt
	}
	sender := "you"
	if len(p.From) > 0 {
		sender = p.From[0].String()
	}
	fmt.Fprintf(&b, "On %s, %s wrote:\n", when.Format("Mon, 2 Jan 2006 15:04"), sender)
	for _, line := range strings.Split(strings.ReplaceAll(original, "\r\n", "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, ">") {
			b.WriteString(">" + line + "\n")
		} else {
			b.WriteString("> " + line + "\n")
		}
	}
	return b.String()
}
