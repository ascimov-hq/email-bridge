package connector

import (
	"testing"

	"github.com/ascimov-hq/email/pkg/mailcat"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

func TestCategoryFor(t *testing.T) {
	newsletter := "From: news@shop.com\r\nTo: me@example.org\r\nSubject: Sale\r\nMessage-ID: <n@shop.com>\r\nList-Unsubscribe: <mailto:u@shop.com>\r\n\r\nhi\r\n"
	person := "From: alice@example.com\r\nTo: me@example.org\r\nSubject: lunch?\r\nMessage-ID: <a@example.com>\r\n\r\nhi\r\n"
	tests := []struct {
		name     string
		raw      string
		fromSelf bool
		provider mailcat.Category
		want     mailcat.Category
	}{
		{"newsletter", newsletter, false, "", mailcat.Promotions},
		{"person", person, false, "", mailcat.Primary},
		{"own mail", newsletter, true, "", mailcat.Primary},
		{"gmail tab wins", newsletter, false, mailcat.Updates, mailcat.Updates},
		{"gmail primary wins", newsletter, false, mailcat.Primary, mailcat.Primary},
		{"own mail beats gmail", newsletter, true, mailcat.Social, mailcat.Primary},
		{"invalid provider ignored", newsletter, false, mailcat.Category("bogus"), mailcat.Promotions},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := msgconv.Parse([]byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if got := categoryFor(p, tc.fromSelf, tc.provider); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}
