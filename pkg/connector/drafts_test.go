package connector

import (
	"testing"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/bridgeconfig"
	"maunium.net/go/mautrix/event"

	"github.com/ascimov-hq/email/pkg/msgconv"
)

func TestSplitCommand(t *testing.T) {
	cases := []struct {
		body           string
		management     bool
		cmd, restStart string
	}{
		{"!email compose\nTo: a@b.co", false, "compose", "\nTo"},
		{"!email Compose To: a@b.co", false, "compose", " To"},
		{"compose\nTo: a@b.co", true, "compose", "\nTo"},
		{"compose\nTo: a@b.co", false, "", "compose"},
		{"!emailcompose", true, "!emailcompose", ""},
		{"!email confirm", true, "confirm", ""},
		{"thanks!", false, "", "thanks"},
		{"  !email delete-forever", false, "delete-forever", ""},
	}
	for _, c := range cases {
		cmd, rest := splitCommand(c.body, "!email", c.management)
		if cmd != c.cmd || len(rest) < len(c.restStart) || rest[:len(c.restStart)] != c.restStart {
			t.Errorf("%q: got %q %q", c.body, cmd, rest)
		}
	}
}

func TestTrimCommandWord(t *testing.T) {
	if got := trimCommandWord("Compose\nTo: x", "compose"); got != "\nTo: x" {
		t.Fatalf("%q", got)
	}
	if got := trimCommandWord("\nTo: x", "compose"); got != "\nTo: x" {
		t.Fatalf("%q", got)
	}
}

func TestDraftSummary(t *testing.T) {
	ec := &EmailConnector{Bridge: &bridgev2.Bridge{Config: &bridgeconfig.BridgeConfig{CommandPrefix: "!email"}}}
	state := &draftState{out: &msgconv.Outgoing{
		From:    msgconv.Address{Address: "me@example.com"},
		To:      []msgconv.Address{{Address: "a@example.com"}, {Name: "Bob", Address: "b@example.net"}},
		Cc:      []msgconv.Address{{Address: "c@example.org"}},
		Subject: "Lunch",
		Text:    "see you on Friday",
	}}
	want := "Draft from me@example.com: to a@example.com, Bob <b@example.net> · cc c@example.org · subject \"Lunch\" · body 4 words · 2 attachments.  \nUpload files to attach them, `!email confirm` to send, `!email cancel` to drop."
	if got := ec.draftSummary(state, 2, false); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if got := attachmentKind(&event.MessageEventContent{MsgType: event.MsgImage}); got != "image" {
		t.Fatal(got)
	}
}
