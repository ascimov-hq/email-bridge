package msgconv

import (
	"strings"
	"testing"
	"time"

	"github.com/ascimov-hq/email/pkg/emailid"
)

const sample = "From: =?UTF-8?B?SsO8cmdlbg==?= <Jurgen@Example.com>\r\n" +
	"To: me@example.org, Bob <bob@example.net>\r\n" +
	"Cc: carol@example.net\r\n" +
	"Subject: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?=\r\n" +
	"Date: Tue, 10 Nov 2026 10:00:00 +0100\r\n" +
	"Message-ID: <abc@example.com>\r\n" +
	"In-Reply-To: <parent@example.com>\r\n" +
	"References: <root@example.com>\r\n <parent@example.com>\r\n" +
	"Delivered-To: me+news@example.org\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=XX\r\n" +
	"\r\n" +
	"--XX\r\n" +
	"Content-Type: multipart/alternative; boundary=YY\r\n" +
	"\r\n" +
	"--YY\r\n" +
	"Content-Type: text/plain; charset=iso-8859-1\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Hall=F6chen\r\n" +
	"--YY\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"\r\n" +
	"<p>Hallöchen</p>\r\n" +
	"--YY--\r\n" +
	"--XX\r\n" +
	"Content-Type: application/pdf; name=doc.pdf\r\n" +
	"Content-Disposition: attachment; filename=doc.pdf\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"JVBERi0=\r\n" +
	"--XX--\r\n"

func TestParse(t *testing.T) {
	p, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if p.MessageID != "abc@example.com" || p.RootMessageID() != "root@example.com" {
		t.Fatalf("ids: %q %q", p.MessageID, p.RootMessageID())
	}
	if p.Subject != "Grüße" {
		t.Fatalf("subject %q", p.Subject)
	}
	if p.From == nil || p.From.Address != "jurgen@example.com" || p.From.Name != "Jürgen" {
		t.Fatalf("from %+v", p.From)
	}
	if len(p.To) != 2 || p.To[1].Name != "Bob" || len(p.Cc) != 1 {
		t.Fatalf("to %+v cc %+v", p.To, p.Cc)
	}
	if !strings.Contains(p.Text, "Hallöchen") || !strings.Contains(p.HTML, "<p>Hallöchen</p>") {
		t.Fatalf("text %q html %q", p.Text, p.HTML)
	}
	if len(p.Attachments) != 1 || p.Attachments[0].Filename != "doc.pdf" || string(p.Attachments[0].Data) != "%PDF-" {
		t.Fatalf("attachments %+v", p.Attachments)
	}
	if !p.HasDate || p.Date.UTC().Hour() != 9 {
		t.Fatalf("date %v", p.Date)
	}
	if got := emailid.NewSelf("me@example.org").ReceivedAs(p.DeliveredTo...); got != "me+news@example.org" {
		t.Fatalf("received as %q", got)
	}
}

func TestReplyAllAndCompose(t *testing.T) {
	p, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	self := emailid.NewSelf("me@example.org")
	to, cc := ReplyAll(p, self)
	if len(to) != 1 || to[0].Address != "jurgen@example.com" {
		t.Fatalf("to %+v", to)
	}
	if len(cc) != 2 || cc[0].Address != "bob@example.net" || cc[1].Address != "carol@example.net" {
		t.Fatalf("cc %+v", cc)
	}
	out := &Outgoing{
		MessageID:  NewMessageID("example.org"),
		From:       Address{Address: self.Address()},
		To:         to,
		Cc:         cc,
		Bcc:        []Address{{Address: "secret@example.net"}},
		Subject:    ReplySubject(p.Subject),
		Date:       time.Now(),
		InReplyTo:  p.MessageID,
		References: append(p.References, p.MessageID),
		Text:       "thanks",
		HTML:       "<p>thanks</p>",
	}
	wire, sent, err := out.Build()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "secret@example.net") || !strings.Contains(string(sent), "secret@example.net") {
		t.Fatal("bcc handling")
	}
	back, err := Parse(wire)
	if err != nil {
		t.Fatal(err)
	}
	if back.Subject != "Re: Grüße" || back.RootMessageID() != "root@example.com" || back.Text != "thanks" {
		t.Fatalf("roundtrip %+v", back)
	}
	if len(out.Recipients()) != 4 {
		t.Fatalf("recipients %v", out.Recipients())
	}
}
