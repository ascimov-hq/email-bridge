package msgconv

import (
	"strings"

	"github.com/emersion/go-message/mail"
)

type Signals struct {
	ListID          string
	ListUnsubscribe string
	Precedence      string
	AutoSubmitted   string
	FeedbackID      string
	BulkPlatform    bool
	SchemaTypes     []string
}

var bulkPlatformPrefixes = []string{
	"x-mc-",
	"x-mailchimp",
	"x-mandrill-",
	"x-sg-",
	"x-sendgrid",
	"x-mailgun-",
	"x-campaign",
	"x-klaviyo",
	"x-ses-outgoing",
}

func parseSignals(h *mail.Header) Signals {
	s := Signals{
		ListID:          strings.TrimSpace(h.Get("List-Id")),
		ListUnsubscribe: strings.TrimSpace(h.Get("List-Unsubscribe")),
		Precedence:      strings.ToLower(strings.TrimSpace(h.Get("Precedence"))),
		AutoSubmitted:   strings.ToLower(strings.TrimSpace(h.Get("Auto-Submitted"))),
		FeedbackID:      strings.TrimSpace(h.Get("Feedback-Id")),
	}
	for f := h.Fields(); f.Next(); {
		key := strings.ToLower(f.Key())
		for _, prefix := range bulkPlatformPrefixes {
			if strings.HasPrefix(key, prefix) {
				s.BulkPlatform = true
				return s
			}
		}
	}
	return s
}

func (s Signals) Bulk() bool {
	if s.ListUnsubscribe != "" || s.BulkPlatform {
		return true
	}
	switch s.Precedence {
	case "bulk", "list", "junk":
		return true
	}
	return false
}

func (s Signals) Automated() bool {
	return s.AutoSubmitted != "" && s.AutoSubmitted != "no"
}
