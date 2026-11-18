package mailclient

import "strings"

type Provider struct {
	ID        string
	IMAPHost  string
	IMAPPort  int
	SMTPHost  string
	SMTPPort  int
	SavesSent bool
	Gmail     bool
}

var Providers = map[string]Provider{
	"gmail":    {ID: "gmail", IMAPHost: "imap.gmail.com", IMAPPort: 993, SMTPHost: "smtp.gmail.com", SMTPPort: 465, SavesSent: true, Gmail: true},
	"icloud":   {ID: "icloud", IMAPHost: "imap.mail.me.com", IMAPPort: 993, SMTPHost: "smtp.mail.me.com", SMTPPort: 587},
	"yahoo":    {ID: "yahoo", IMAPHost: "imap.mail.yahoo.com", IMAPPort: 993, SMTPHost: "smtp.mail.yahoo.com", SMTPPort: 465},
	"fastmail": {ID: "fastmail", IMAPHost: "imap.fastmail.com", IMAPPort: 993, SMTPHost: "smtp.fastmail.com", SMTPPort: 465},
	"zoho":     {ID: "zoho", IMAPHost: "imap.zoho.com", IMAPPort: 993, SMTPHost: "smtp.zoho.com", SMTPPort: 465},
}

var domainProviders = map[string]string{
	"gmail.com":      "gmail",
	"googlemail.com": "gmail",
	"icloud.com":     "icloud",
	"me.com":         "icloud",
	"mac.com":        "icloud",
	"yahoo.com":      "yahoo",
	"ymail.com":      "yahoo",
	"fastmail.com":   "fastmail",
	"fastmail.fm":    "fastmail",
	"zoho.com":       "zoho",
	"zohomail.com":   "zoho",
}

func DetectProvider(address string) (Provider, bool) {
	at := strings.LastIndexByte(address, '@')
	if at < 0 {
		return Provider{}, false
	}
	id, ok := domainProviders[strings.ToLower(address[at+1:])]
	if !ok {
		return Provider{}, false
	}
	return Providers[id], true
}
