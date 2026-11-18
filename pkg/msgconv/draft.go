package msgconv

import (
	"fmt"
	"net/mail"
	"regexp"
	"strings"

	"github.com/ascimov-hq/email/pkg/emailid"
)

type Draft struct {
	To         []Address
	Cc         []Address
	Bcc        []Address
	Subject    string
	HasSubject bool
	From       string
	HasTo      bool
	HasCc      bool
	HasBcc     bool
	Body       string
}

func (d *Draft) HasRecipients() bool {
	return len(d.To)+len(d.Cc)+len(d.Bcc) > 0
}

var headerLine = regexp.MustCompile(`(?i)^\s*(to|cc|bcc|subject|s|from)\s*:\s*(.*)$`)

func ParseDraft(text string) (*Draft, []string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	type header struct{ name, value string }
	var headers []header
	for i < len(lines) {
		line := lines[i]
		if m := headerLine.FindStringSubmatch(line); m != nil {
			headers = append(headers, header{strings.ToLower(m[1]), m[2]})
			i++
			continue
		}
		if len(headers) > 0 && line != "" && (line[0] == ' ' || line[0] == '\t') {
			headers[len(headers)-1].value += " " + strings.TrimSpace(line)
			i++
			continue
		}
		break
	}
	if len(headers) > 0 && i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	d := &Draft{Body: strings.TrimRight(strings.Join(lines[i:], "\n"), " \n\t")}
	var problems []string
	for _, h := range headers {
		value := strings.TrimSpace(h.value)
		switch h.name {
		case "to":
			d.HasTo = true
			d.To = append(d.To, parseAddressInput(value, "To", &problems)...)
		case "cc":
			d.HasCc = true
			d.Cc = append(d.Cc, parseAddressInput(value, "Cc", &problems)...)
		case "bcc":
			d.HasBcc = true
			d.Bcc = append(d.Bcc, parseAddressInput(value, "Bcc", &problems)...)
		case "subject", "s":
			d.Subject = value
			d.HasSubject = true
		case "from":
			if value == "" {
				continue
			}
			addr, err := emailid.NormalizeAddress(value)
			if err != nil {
				problems = append(problems, fmt.Sprintf("Couldn't read the From address `%s`", value))
				continue
			}
			d.From = addr
		}
	}
	return d, problems
}

func parseAddressInput(value, field string, problems *[]string) []Address {
	if value == "" {
		return nil
	}
	if list, err := mail.ParseAddressList(value); err == nil {
		out := make([]Address, 0, len(list))
		for _, a := range list {
			norm, err := emailid.NormalizeAddress(a.Address)
			if err != nil {
				*problems = append(*problems, fmt.Sprintf("Couldn't read `%s` in %s", a.Address, field))
				continue
			}
			out = append(out, Address{Name: a.Name, Address: norm})
		}
		return out
	}
	var out []Address
	for part := range strings.SplitSeq(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		a, err := mail.ParseAddress(part)
		if err != nil {
			*problems = append(*problems, fmt.Sprintf("Couldn't read `%s` in %s", part, field))
			continue
		}
		norm, err := emailid.NormalizeAddress(a.Address)
		if err != nil {
			*problems = append(*problems, fmt.Sprintf("Couldn't read `%s` in %s", part, field))
			continue
		}
		out = append(out, Address{Name: a.Name, Address: norm})
	}
	return out
}

func FormatAddresses(list []Address) string {
	parts := make([]string, len(list))
	for i, a := range list {
		if a.Name != "" {
			parts[i] = fmt.Sprintf("%s <%s>", a.Name, a.Address)
		} else {
			parts[i] = a.Address
		}
	}
	return strings.Join(parts, ", ")
}

func ForwardSubject(subject string) string {
	trimmed := strings.TrimSpace(subject)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "fwd:") || strings.HasPrefix(lower, "fw:") {
		return trimmed
	}
	return "Fwd: " + trimmed
}
