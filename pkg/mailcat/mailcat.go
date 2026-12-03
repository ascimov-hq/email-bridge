package mailcat

import (
	"strings"

	"github.com/ascimov-hq/email/pkg/msgconv"
)

type Category string

const (
	Primary    Category = "primary"
	Social     Category = "social"
	Promotions Category = "promotions"
	Updates    Category = "updates"
	Forums     Category = "forums"
)

func (c Category) Valid() bool {
	switch c {
	case Primary, Social, Promotions, Updates, Forums:
		return true
	}
	return false
}

type Input struct {
	From          string
	Subject       string
	Signals       msgconv.Signals
	SenderRule    Category
	StreamRule    Category
	Provider      Category
	KnownContact  bool
	ThreadHasSelf bool
}

type Result struct {
	Category Category
	Reason   string
}

var socialDomains = []string{
	"linkedin.com",
	"facebookmail.com",
	"facebook.com",
	"instagram.com",
	"twitter.com",
	"x.com",
	"pinterest.com",
	"reddit.com",
	"redditmail.com",
	"tiktok.com",
	"snapchat.com",
	"discord.com",
	"meetup.com",
	"quora.com",
	"tumblr.com",
}

var socialLocalParts = []string{
	"messages",
	"notifications",
	"invitations",
	"invitation",
	"reminders",
}

var updateSchemaTypes = map[string]bool{
	"EmailMessage":                 true,
	"ViewAction":                   true,
	"ConfirmAction":                true,
	"CheckInAction":                true,
	"TrackAction":                  true,
	"Order":                        true,
	"OrderAction":                  true,
	"Invoice":                      true,
	"ParcelDelivery":               true,
	"Reservation":                  true,
	"FlightReservation":            true,
	"LodgingReservation":           true,
	"TrainReservation":             true,
	"BusReservation":               true,
	"TaxiReservation":              true,
	"RentalCarReservation":         true,
	"EventReservation":             true,
	"FoodEstablishmentReservation": true,
	"ReservationPackage":           true,
}

func hasUpdateSchema(types []string) bool {
	for _, t := range types {
		if updateSchemaTypes[t] {
			return true
		}
	}
	return false
}

var securityWords = []string{
	"verification code",
	"security code",
	"one-time",
	"new device",
	"new login",
	"password reset",
	"reset your password",
	"passkey",
	"security alert",
	"sign-in",
}

var transactionalWords = []string{
	"receipt",
	"invoice",
	"your order",
	"order confirmation",
	"order #",
	"has shipped",
	"out for delivery",
	"delivered",
	"verification code",
	"security code",
	"one-time",
	"password reset",
	"reset your password",
	"sign-in",
	"new login",
	"security alert",
	"your statement",
	"payment",
	"booking confirmation",
	"reservation",
	"itinerary",
	"your ticket",
}

var automatedLocalParts = []string{
	"noreply",
	"no-reply",
	"donotreply",
	"do-not-reply",
	"notifications",
	"notification",
	"alerts",
	"mailer-daemon",
}

func Classify(in Input) Result {
	bulk := in.Signals.Bulk() || in.Signals.Automated()
	switch {
	case in.SenderRule.Valid():
		return Result{in.SenderRule, "sender rule"}
	case in.ThreadHasSelf && !bulk:
		return Result{Primary, "conversation you took part in"}
	case in.Provider.Valid():
		return Result{in.Provider, "provider category"}
	case in.KnownContact && !bulk:
		return Result{Primary, "known contact"}
	case in.StreamRule.Valid():
		return Result{in.StreamRule, "sender stream rule"}
	}
	local, domain := splitAddress(in.From)
	subject := strings.ToLower(in.Subject)
	switch {
	case hasUpdateSchema(in.Signals.SchemaTypes):
		return Result{Updates, "transactional schema.org markup"}
	case strings.HasPrefix(local, "security") || containsAny(subject, securityWords):
		return Result{Updates, "security notice"}
	case domainMatches(domain, socialDomains) && containsAny(local, socialLocalParts):
		return Result{Social, "social network interaction"}
	case domainMatches(domain, socialDomains):
		return Result{Updates, "social network digest or notice"}
	case in.Signals.ListID != "" && !in.Signals.BulkPlatform && in.Signals.FeedbackID == "" && !in.Signals.Automated():
		return Result{Forums, "mailing list"}
	case containsAny(subject, transactionalWords):
		return Result{Updates, "transactional subject"}
	case in.Signals.Automated():
		return Result{Updates, "auto-submitted"}
	case in.Signals.Bulk():
		return Result{Promotions, "bulk headers"}
	case containsAny(local, automatedLocalParts):
		return Result{Updates, "automated sender"}
	}
	return Result{Primary, "no bulk signals"}
}

func StreamKey(from, feedbackID string) string {
	key := strings.ToLower(strings.TrimSpace(from))
	campaign, _, _ := strings.Cut(strings.TrimSpace(feedbackID), ":")
	if campaign = strings.ToLower(campaign); campaign != "" {
		key += "|" + campaign
	}
	return key
}

func splitAddress(addr string) (string, string) {
	addr = strings.ToLower(strings.TrimSpace(addr))
	at := strings.LastIndexByte(addr, '@')
	if at < 0 {
		return addr, ""
	}
	return addr[:at], addr[at+1:]
}

func domainMatches(domain string, list []string) bool {
	for _, d := range list {
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return true
		}
	}
	return false
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}
