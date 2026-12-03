package mailcat

import (
	"testing"

	"github.com/ascimov-hq/email/pkg/msgconv"
)

func TestClassify(t *testing.T) {
	newsletter := msgconv.Signals{ListUnsubscribe: "<mailto:u@x.com>"}
	tests := []struct {
		name string
		in   Input
		want Category
	}{
		{"plain person", Input{From: "alice@example.com", Subject: "lunch?"}, Primary},
		{"newsletter", Input{From: "news@shop.com", Subject: "Big sale", Signals: newsletter}, Promotions},
		{"bulk platform", Input{From: "hi@shop.com", Subject: "Hello", Signals: msgconv.Signals{BulkPlatform: true}}, Promotions},
		{"precedence bulk", Input{From: "hi@shop.com", Subject: "Hello", Signals: msgconv.Signals{Precedence: "bulk"}}, Promotions},
		{"receipt beats unsubscribe", Input{From: "orders@shop.com", Subject: "Your receipt", Signals: newsletter}, Updates},
		{"auto submitted", Input{From: "ci@example.com", Subject: "build failed", Signals: msgconv.Signals{AutoSubmitted: "auto-generated"}}, Updates},
		{"auto submitted no", Input{From: "alice@example.com", Subject: "hi", Signals: msgconv.Signals{AutoSubmitted: "no"}}, Primary},
		{"noreply without bulk", Input{From: "noreply@bank.com", Subject: "Notice"}, Updates},
		{"social interaction", Input{From: "messages-noreply@linkedin.com", Subject: "You have a new message"}, Social},
		{"social invitation", Input{From: "invitations@linkedin.com", Subject: "Join my network"}, Social},
		{"social job digest", Input{From: "jobalerts-noreply@linkedin.com", Subject: "5 new jobs", Signals: newsletter}, Updates},
		{"social recap", Input{From: "posts-recap@mail.instagram.com", Subject: "See what others shared", Signals: newsletter}, Updates},
		{"security local part", Input{From: "security-noreply@linkedin.com", Subject: "Heads up"}, Updates},
		{"social security subject", Input{From: "messages-noreply@linkedin.com", Subject: "Here's your verification code 123456"}, Updates},
		{"stream rule", Input{From: "jobalerts-noreply@linkedin.com", Subject: "jobs", StreamRule: Social}, Social},
		{"stream rule below thread", Input{From: "carol@example.com", Subject: "re", ThreadHasSelf: true, StreamRule: Promotions}, Primary},
		{"social lookalike", Input{From: "a@notlinkedin.com", Subject: "hi"}, Primary},
		{"mailing list", Input{From: "dev@lists.example.org", Subject: "[dev] patch", Signals: msgconv.Signals{ListID: "<dev.lists.example.org>"}}, Forums},
		{"list id with feedback id", Input{From: "txn@service.com", Subject: "Hello", Signals: msgconv.Signals{ListID: "<x>", FeedbackID: "stream:svc"}}, Primary},
		{"list id with auto submitted", Input{From: "bot@service.com", Subject: "Hello", Signals: msgconv.Signals{ListID: "<x>", AutoSubmitted: "auto-generated"}}, Updates},
		{"schema order", Input{From: "orders@shop.com", Subject: "Thanks", Signals: msgconv.Signals{ListUnsubscribe: "<x>", SchemaTypes: []string{"Order"}}}, Updates},
		{"schema view action", Input{From: "no-reply@google.com", Subject: "You shared data", Signals: msgconv.Signals{ListUnsubscribe: "<x>", SchemaTypes: []string{"EmailMessage", "ViewAction"}}}, Updates},
		{"schema unrelated type", Input{From: "news@shop.com", Subject: "Sale", Signals: msgconv.Signals{ListUnsubscribe: "<x>", SchemaTypes: []string{"Organization"}}}, Promotions},
		{"schema below sender rule", Input{From: "orders@shop.com", Subject: "Thanks", SenderRule: Promotions, Signals: msgconv.Signals{SchemaTypes: []string{"Order"}}}, Promotions},
		{"list via platform", Input{From: "hi@sub.substack.com", Subject: "Weekly", Signals: msgconv.Signals{ListID: "<x>", BulkPlatform: true, ListUnsubscribe: "<x>"}}, Promotions},
		{"known contact", Input{From: "bob@example.com", Subject: "re", KnownContact: true}, Primary},
		{"known contact but bulk", Input{From: "bob@shop.com", Subject: "deal", KnownContact: true, Signals: newsletter}, Promotions},
		{"thread with self", Input{From: "carol@example.com", Subject: "re", ThreadHasSelf: true, Signals: msgconv.Signals{}}, Primary},
		{"replied to newsletter stays promotions", Input{From: "news@shop.com", Subject: "deal", ThreadHasSelf: true, Signals: newsletter}, Promotions},
		{"provider category", Input{From: "alice@example.com", Subject: "hi", Provider: Updates}, Updates},
		{"sender rule wins", Input{From: "news@shop.com", Subject: "deal", Signals: newsletter, Provider: Promotions, SenderRule: Primary}, Primary},
		{"invalid provider ignored", Input{From: "alice@example.com", Subject: "hi", Provider: Category("bogus")}, Primary},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.in)
			if got.Category != tc.want {
				t.Fatalf("got %s (%s), want %s", got.Category, got.Reason, tc.want)
			}
		})
	}
}

func TestStreamKey(t *testing.T) {
	tests := []struct{ from, fb, want string }{
		{"Jobs-NoReply@LinkedIn.com", "email_job_alert_digest_01:linkedin", "jobs-noreply@linkedin.com|email_job_alert_digest_01"},
		{"a@b.c", "", "a@b.c"},
		{" a@b.c ", "campaign", "a@b.c|campaign"},
	}
	for _, tc := range tests {
		if got := StreamKey(tc.from, tc.fb); got != tc.want {
			t.Errorf("StreamKey(%q, %q) = %q, want %q", tc.from, tc.fb, got, tc.want)
		}
	}
}
