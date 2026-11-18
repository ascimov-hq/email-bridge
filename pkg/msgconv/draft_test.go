package msgconv

import (
	"strings"
	"testing"
)

func TestParseDraftFull(t *testing.T) {
	d, problems := ParseDraft("\nTo: alice@example.com, Bob <Bob@Example.net>\ncc: carol@example.org\n  , dave@example.org\nSubject: Lunch on Friday\nFrom: Me+Work@example.com\n\nHi both,\n\nsee you.\n")
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if len(d.To) != 2 || d.To[1].Address != "bob@example.net" || d.To[1].Name != "Bob" {
		t.Fatalf("to %+v", d.To)
	}
	if len(d.Cc) != 2 || d.Cc[1].Address != "dave@example.org" {
		t.Fatalf("cc %+v", d.Cc)
	}
	if d.Subject != "Lunch on Friday" || !d.HasSubject || d.From != "me+work@example.com" {
		t.Fatalf("subject %q from %q", d.Subject, d.From)
	}
	if d.Body != "Hi both,\n\nsee you." {
		t.Fatalf("body %q", d.Body)
	}
}

func TestParseDraftBodyOnly(t *testing.T) {
	d, problems := ParseDraft("Thanks, that works for me.\nTo be confirmed: Friday")
	if len(problems) > 0 || d.HasRecipients() || d.HasSubject {
		t.Fatalf("%+v %v", d, problems)
	}
	if !strings.HasPrefix(d.Body, "Thanks") || !strings.Contains(d.Body, "To be confirmed") {
		t.Fatalf("body %q", d.Body)
	}
}

func TestParseDraftProblems(t *testing.T) {
	d, problems := ParseDraft("To: alice@@example.com, ok@example.com\ns: Hi\n\nbody")
	if len(problems) != 1 || !strings.Contains(problems[0], "alice@@example.com") {
		t.Fatalf("problems %v", problems)
	}
	if len(d.To) != 1 || d.To[0].Address != "ok@example.com" || d.Subject != "Hi" {
		t.Fatalf("%+v", d)
	}
}

func TestParseDraftHeadersWithoutBlankLine(t *testing.T) {
	d, _ := ParseDraft("To: a@b.co\nHello there")
	if len(d.To) != 1 || d.Body != "Hello there" {
		t.Fatalf("%+v", d)
	}
}

func TestSubjects(t *testing.T) {
	if ForwardSubject("Re: x") != "Fwd: Re: x" || ForwardSubject("FW: x") != "FW: x" {
		t.Fatal("forward subject")
	}
	if FormatAddresses([]Address{{Name: "A", Address: "a@b.co"}, {Address: "c@d.co"}}) != "A <a@b.co>, c@d.co" {
		t.Fatal("format")
	}
}
