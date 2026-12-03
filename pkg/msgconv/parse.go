package msgconv

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"strings"
	"time"

	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"

	"github.com/ascimov-hq/email/pkg/emailid"
)

const maxPartSize = 50 << 20

type Address struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}

type Attachment struct {
	Filename    string
	ContentType string
	ContentID   string
	Inline      bool
	Data        []byte
}

type Parsed struct {
	MessageID   string
	Subject     string
	HasSubject  bool
	From        *Address
	ReplyTo     []Address
	To          []Address
	Cc          []Address
	Bcc         []Address
	DeliveredTo []string
	Date        time.Time
	HasDate     bool
	InReplyTo   []string
	References  []string
	Signals     Signals
	Text        string
	HTML        string
	Attachments []Attachment
}

func (p *Parsed) RootMessageID() string {
	return emailid.RootMessageID(p.References, p.InReplyTo, p.MessageID)
}

func (p *Parsed) FromAddress() string {
	if p.From == nil {
		return ""
	}
	return p.From.Address
}

func convertAddresses(list []*mail.Address) []Address {
	out := make([]Address, 0, len(list))
	seen := map[string]bool{}
	for _, a := range list {
		norm, err := emailid.NormalizeAddress(a.Address)
		if err != nil || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, Address{Name: a.Name, Address: norm})
	}
	return out
}

func addressList(h *mail.Header, key string) []Address {
	list, err := h.AddressList(key)
	if err != nil {
		list = nil
		for part := range strings.SplitSeq(h.Get(key), ",") {
			if norm, err := emailid.NormalizeAddress(part); err == nil {
				list = append(list, &mail.Address{Address: norm})
			}
		}
	}
	return convertAddresses(list)
}

var wordDecoder = &mime.WordDecoder{}

func Parse(raw []byte) (*Parsed, error) {
	r, err := mail.CreateReader(bytes.NewReader(raw))
	if r == nil {
		return nil, err
	}
	defer r.Close()
	h := &r.Header
	p := &Parsed{}
	p.MessageID = emailid.CleanMessageID(h.Get("Message-Id"))
	if subj, err := h.Subject(); err == nil {
		p.Subject = subj
	} else {
		p.Subject = h.Get("Subject")
	}
	p.HasSubject = h.Has("Subject")
	if from := addressList(h, "From"); len(from) > 0 {
		p.From = &from[0]
	} else if sender := addressList(h, "Sender"); len(sender) > 0 {
		p.From = &sender[0]
	}
	p.ReplyTo = addressList(h, "Reply-To")
	p.To = addressList(h, "To")
	p.Cc = addressList(h, "Cc")
	p.Bcc = addressList(h, "Bcc")
	for _, key := range []string{"Delivered-To", "X-Original-To"} {
		for _, v := range h.Values(key) {
			p.DeliveredTo = append(p.DeliveredTo, v)
		}
	}
	if date, err := h.Date(); err == nil && !date.IsZero() {
		p.Date = date
		p.HasDate = true
	}
	p.InReplyTo = emailid.ParseMessageIDList(h.Get("In-Reply-To"))
	p.References = emailid.ParseMessageIDList(h.Get("References"))
	p.Signals = parseSignals(h)

	var textParts, htmlParts []string
	for {
		part, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			if part == nil {
				break
			}
		}
		data, readErr := io.ReadAll(io.LimitReader(part.Body, maxPartSize))
		if readErr != nil && len(data) == 0 {
			continue
		}
		switch ph := part.Header.(type) {
		case *mail.InlineHeader:
			ct, params, _ := ph.ContentType()
			disp, dispParams, _ := ph.ContentDisposition()
			switch {
			case ct == "text/plain" && disp != "attachment":
				textParts = append(textParts, string(data))
			case ct == "text/html" && disp != "attachment":
				htmlParts = append(htmlParts, string(data))
			default:
				name := dispParams["filename"]
				if name == "" {
					name = params["name"]
				}
				p.Attachments = append(p.Attachments, Attachment{
					Filename:    decodeWord(name),
					ContentType: ct,
					ContentID:   strings.Trim(ph.Get("Content-Id"), "<> "),
					Inline:      disp != "attachment",
					Data:        data,
				})
			}
		case *mail.AttachmentHeader:
			name, _ := ph.Filename()
			ct, _, _ := ph.ContentType()
			p.Attachments = append(p.Attachments, Attachment{
				Filename:    name,
				ContentType: ct,
				ContentID:   strings.Trim(ph.Get("Content-Id"), "<> "),
				Data:        data,
			})
		}
	}
	p.Text = strings.Join(textParts, "\n")
	p.HTML = strings.Join(htmlParts, "\n")
	p.Signals.SchemaTypes = SchemaTypes(p.HTML)
	return p, nil
}

func decodeWord(s string) string {
	if out, err := wordDecoder.DecodeHeader(s); err == nil {
		return out
	}
	return s
}
