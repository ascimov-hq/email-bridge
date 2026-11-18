package msgconv

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io"
	"strings"
	"time"

	"github.com/emersion/go-message/mail"

	"github.com/ascimov-hq/email/pkg/emailid"
)

type Outgoing struct {
	MessageID   string
	From        Address
	To          []Address
	Cc          []Address
	Bcc         []Address
	Subject     string
	Date        time.Time
	InReplyTo   string
	References  []string
	Text        string
	HTML        string
	Attachments []Attachment
}

func NewMessageID(domain string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	if domain == "" {
		domain = "intbox.ai"
	}
	return hex.EncodeToString(b) + "@" + domain
}

func ReplySubject(subject string) string {
	trimmed := strings.TrimSpace(subject)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "re:") || strings.HasPrefix(lower, "re :") {
		return trimmed
	}
	return "Re: " + trimmed
}

func toMailAddrs(list []Address) []*mail.Address {
	out := make([]*mail.Address, 0, len(list))
	for _, a := range list {
		out = append(out, &mail.Address{Name: a.Name, Address: a.Address})
	}
	return out
}

func (o *Outgoing) Recipients() []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]Address{o.To, o.Cc, o.Bcc} {
		for _, a := range list {
			if !seen[a.Address] {
				seen[a.Address] = true
				out = append(out, a.Address)
			}
		}
	}
	return out
}

func (o *Outgoing) build(includeBcc bool) ([]byte, error) {
	var h mail.Header
	h.SetDate(o.Date)
	h.SetAddressList("From", []*mail.Address{{Name: o.From.Name, Address: o.From.Address}})
	if len(o.To) > 0 {
		h.SetAddressList("To", toMailAddrs(o.To))
	}
	if len(o.Cc) > 0 {
		h.SetAddressList("Cc", toMailAddrs(o.Cc))
	}
	if includeBcc && len(o.Bcc) > 0 {
		h.SetAddressList("Bcc", toMailAddrs(o.Bcc))
	}
	h.SetSubject(o.Subject)
	h.SetMessageID(o.MessageID)
	if o.InReplyTo != "" {
		h.SetMsgIDList("In-Reply-To", []string{o.InReplyTo})
	}
	if len(o.References) > 0 {
		h.SetMsgIDList("References", o.References)
	}
	h.Set("MIME-Version", "1.0")

	var buf bytes.Buffer
	w, err := mail.CreateWriter(&buf, h)
	if err != nil {
		return nil, err
	}
	iw, err := w.CreateInline()
	if err != nil {
		return nil, err
	}
	var th mail.InlineHeader
	th.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
	if err := writePart(iw, th, o.Text); err != nil {
		return nil, err
	}
	if o.HTML != "" {
		var hh mail.InlineHeader
		hh.SetContentType("text/html", map[string]string{"charset": "utf-8"})
		if err := writePart(iw, hh, o.HTML); err != nil {
			return nil, err
		}
	}
	if err := iw.Close(); err != nil {
		return nil, err
	}
	for _, att := range o.Attachments {
		var ah mail.AttachmentHeader
		ah.SetContentType(att.ContentType, nil)
		ah.SetFilename(att.Filename)
		aw, err := w.CreateAttachment(ah)
		if err != nil {
			return nil, err
		}
		if _, err := aw.Write(att.Data); err != nil {
			return nil, err
		}
		if err := aw.Close(); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writePart(iw *mail.InlineWriter, h mail.InlineHeader, body string) error {
	pw, err := iw.CreatePart(h)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(pw, body); err != nil {
		return err
	}
	return pw.Close()
}

func (o *Outgoing) Build() (wire, sentCopy []byte, err error) {
	wire, err = o.build(false)
	if err != nil {
		return nil, nil, err
	}
	if len(o.Bcc) == 0 {
		return wire, wire, nil
	}
	sentCopy, err = o.build(true)
	return wire, sentCopy, err
}

func ReplyAll(parent *Parsed, self emailid.Self) (to, cc []Address) {
	seen := map[string]bool{}
	add := func(dst *[]Address, a Address) {
		if a.Address == "" || seen[a.Address] || self.Matches(a.Address) {
			return
		}
		seen[a.Address] = true
		*dst = append(*dst, a)
	}
	switch {
	case len(parent.ReplyTo) > 0:
		for _, a := range parent.ReplyTo {
			add(&to, a)
		}
	case parent.From != nil && !self.Matches(parent.From.Address):
		add(&to, *parent.From)
	default:
		for _, a := range parent.To {
			add(&to, a)
		}
	}
	for _, list := range [][]Address{parent.To, parent.Cc} {
		for _, a := range list {
			add(&cc, a)
		}
	}
	return to, cc
}
