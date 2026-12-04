package connector

import (
	"testing"
	"time"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

func TestStagedReadState(t *testing.T) {
	ec := &EmailClient{self: emailid.NewSelf("me@example.com")}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mail := func(from string, seen bool, h int) *stagedMail {
		return &stagedMail{seen: seen, parsed: &msgconv.Parsed{From: &msgconv.Address{Address: from}, Date: base.Add(time.Duration(h) * time.Hour)}}
	}
	read, upTo := ec.stagedReadState([]*stagedMail{mail("a@x.com", true, 0), mail("me@example.com", false, 1)})
	if !read || !upTo.IsZero() {
		t.Fatalf("all seen or own: got %v %v", read, upTo)
	}
	read, upTo = ec.stagedReadState([]*stagedMail{mail("a@x.com", false, 0)})
	if read || !upTo.IsZero() {
		t.Fatalf("all unseen: got %v %v", read, upTo)
	}
	read, upTo = ec.stagedReadState([]*stagedMail{mail("a@x.com", true, 0), mail("a@x.com", false, 1)})
	if read || !upTo.Equal(base.Add(time.Hour).Add(-time.Nanosecond)) {
		t.Fatalf("partial: got %v %v", read, upTo)
	}
}
