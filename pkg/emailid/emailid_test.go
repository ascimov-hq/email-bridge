package emailid

import (
	"strings"
	"testing"

	"maunium.net/go/mautrix/bridgev2/networkid"
)

func TestNormalizeAddress(t *testing.T) {
	cases := []struct {
		in, want string
		err      bool
	}{
		{"John.Doe@Example.COM", "john.doe@example.com", false},
		{"John Doe <John.Doe+Tag@example.com>", "john.doe+tag@example.com", false},
		{"<a@b.co>", "a@b.co", false},
		{"user@bücher.de", "user@xn--bcher-kva.de", false},
		{`"quoted local"@example.com`, "", true},
		{`"q.local"@example.com`, "q.local@example.com", false},
		{"a@[127.0.0.1]", "", true},
		{"no-at-sign", "", true},
		{"", "", true},
		{"x@y.org (comment)", "x@y.org", false},
	}
	for _, c := range cases {
		got, err := NormalizeAddress(c.in)
		if (err != nil) != c.err {
			t.Errorf("%q: err = %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("%q: got %q want %q", c.in, got, c.want)
		}
	}
}

func TestUserIDFor(t *testing.T) {
	if got := UserIDFor("a@b.co", "email_", "matrix.intbox.ai"); got != "a@b.co" {
		t.Fatalf("got %q", got)
	}
	long := strings.Repeat("x", 240) + "@example.com"
	got := UserIDFor(long, "email_", "matrix.intbox.ai")
	if !IsHashedUserID(got) || len(got) != 66 {
		t.Fatalf("got %q", got)
	}
	if IsHashedUserID("h.x@y.z") {
		t.Fatal("encoded address treated as hashed")
	}
}

func TestSelf(t *testing.T) {
	s := NewSelf("me@example.com")
	for addr, want := range map[string]bool{
		"me@example.com":       true,
		"me+news@example.com":  true,
		"mex@example.com":      false,
		"me@other.com":         false,
		"me+news@other.com":    false,
		"someone@example.com":  false,
	} {
		if s.Matches(addr) != want {
			t.Errorf("%s: want %v", addr, want)
		}
	}
	if got := s.ReceivedAs("Other <x@y.z>", "Me <ME+Shop@example.com>"); got != "me+shop@example.com" {
		t.Errorf("received as %q", got)
	}
	if got := s.ReceivedAs("x@y.z"); got != "me@example.com" {
		t.Errorf("received as %q", got)
	}
}

func TestMessageIDs(t *testing.T) {
	refs := ParseMessageIDList(" <a@x> <b@x>\r\n\t<c@x>")
	if strings.Join(refs, ",") != "a@x,b@x,c@x" {
		t.Fatalf("refs = %v", refs)
	}
	if RootMessageID(refs, []string{"c@x"}, "d@x") != "a@x" {
		t.Fatal("root from references")
	}
	if RootMessageID(nil, []string{"c@x"}, "d@x") != "c@x" {
		t.Fatal("root from in-reply-to")
	}
	if RootMessageID(nil, nil, "d@x") != "d@x" {
		t.Fatal("root is self")
	}
	login := networkid.UserLoginID("L1")
	l, m, fb := ParseMessageID(MakeMessageID(login, "abc:def@x"))
	if l != login || m != "abc:def@x" || fb {
		t.Fatalf("parse = %v %v %v", l, m, fb)
	}
	fid := MakeFallbackMessageID(login, "d", "f", "s", "b")
	if l, _, fb := ParseMessageID(fid); l != login || !fb {
		t.Fatal("fallback parse")
	}
	if fid == MakeFallbackMessageID(login, "d", "f", "s", "b2") {
		t.Fatal("fallback collision")
	}
	if ThreadPortalID(login, "a@x") == ThreadPortalID("L2", "a@x") {
		t.Fatal("portal id must include login")
	}
	if role, ok := ParseFolderPortalID(FolderPortalID("inbox")); !ok || role != "inbox" {
		t.Fatal("folder id")
	}
}

func TestStableLoginID(t *testing.T) {
	a := StableLoginID("Me@Example.com ")
	if a != StableLoginID("me@example.com") || len(a) != 32 {
		t.Fatalf("not stable: %q", a)
	}
	if a == StableLoginID("you@example.com") {
		t.Fatal("same id for different addresses")
	}
}
