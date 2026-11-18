package emailid

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/mail"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/id"
)

var (
	ErrInvalidAddress = errors.New("invalid email address")
	ErrDomainLiteral  = errors.New("domain literals are not supported")
)

const MaxUserIDLength = 255

func NormalizeAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ErrInvalidAddress
	}
	addr := raw
	if parsed, err := mail.ParseAddress(raw); err == nil {
		addr = parsed.Address
	} else {
		addr = strings.Trim(addr, "<>")
	}
	at := strings.LastIndexByte(addr, '@')
	if at <= 0 || at == len(addr)-1 {
		return "", ErrInvalidAddress
	}
	local, domain := addr[:at], addr[at+1:]
	if strings.HasPrefix(domain, "[") {
		return "", ErrDomainLiteral
	}
	if len(local) >= 2 && strings.HasPrefix(local, `"`) && strings.HasSuffix(local, `"`) {
		local = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(local[1 : len(local)-1])
	}
	for _, r := range local {
		if r == 0 || unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", ErrInvalidAddress
		}
	}
	asciiDomain, err := idna.Lookup.ToASCII(strings.TrimSuffix(domain, "."))
	if err != nil || asciiDomain == "" {
		return "", ErrInvalidAddress
	}
	return strings.ToLower(local) + "@" + strings.ToLower(asciiDomain), nil
}

func SplitAddress(addr string) (local, domain string) {
	at := strings.LastIndexByte(addr, '@')
	if at < 0 {
		return addr, ""
	}
	return addr[:at], addr[at+1:]
}

func HashedUserID(addr string) networkid.UserID {
	sum := sha256.Sum256([]byte(addr))
	return networkid.UserID("h." + hex.EncodeToString(sum[:]))
}

func IsHashedUserID(userID networkid.UserID) bool {
	return strings.HasPrefix(string(userID), "h.") && !strings.Contains(string(userID), "@")
}

func UserIDFor(addr, usernamePrefix, serverName string) networkid.UserID {
	full := len("@") + len(usernamePrefix) + len(id.EncodeUserLocalpart(addr)) + len(":") + len(serverName)
	if full > MaxUserIDLength {
		return HashedUserID(addr)
	}
	return networkid.UserID(addr)
}

type Self struct {
	Local  string
	Domain string
}

func NewSelf(addr string) Self {
	local, domain := SplitAddress(addr)
	return Self{Local: local, Domain: domain}
}

func (s Self) Address() string {
	return s.Local + "@" + s.Domain
}

func (s Self) Matches(addr string) bool {
	local, domain := SplitAddress(addr)
	if domain != s.Domain {
		return false
	}
	return local == s.Local || strings.HasPrefix(local, s.Local+"+")
}

func (s Self) ReceivedAs(candidates ...string) string {
	for _, c := range candidates {
		norm, err := NormalizeAddress(c)
		if err != nil {
			continue
		}
		if norm != s.Address() && s.Matches(norm) {
			return norm
		}
	}
	return s.Address()
}

func StableLoginID(address string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(address))))
	return hex.EncodeToString(sum[:16])
}
