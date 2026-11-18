package emailid

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"

	"maunium.net/go/mautrix/bridgev2/networkid"
)

const (
	FolderPrefix   = "folder:"
	FallbackPrefix = "fallback:"
)

func CleanMessageID(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "<")
	raw = strings.TrimSuffix(raw, ">")
	return strings.TrimSpace(raw)
}

func ParseMessageIDList(raw string) []string {
	var out []string
	for len(raw) > 0 {
		start := strings.IndexByte(raw, '<')
		if start < 0 {
			for f := range strings.FieldsSeq(raw) {
				if id := CleanMessageID(f); id != "" {
					out = append(out, id)
				}
			}
			break
		}
		end := strings.IndexByte(raw[start:], '>')
		if end < 0 {
			if id := CleanMessageID(raw[start:]); id != "" {
				out = append(out, id)
			}
			break
		}
		if id := CleanMessageID(raw[start : start+end+1]); id != "" {
			out = append(out, id)
		}
		raw = raw[start+end+1:]
	}
	return out
}

func RootMessageID(references, inReplyTo []string, own string) string {
	if len(references) > 0 {
		return references[0]
	}
	if len(inReplyTo) > 0 {
		return inReplyTo[0]
	}
	return own
}

func hashParts(tag string, parts ...string) []byte {
	h := sha256.New()
	h.Write([]byte(tag))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return h.Sum(nil)
}

func MakeMessageID(login networkid.UserLoginID, messageID string) networkid.MessageID {
	return networkid.MessageID(string(login) + ":" + messageID)
}

func MakeFallbackMessageID(login networkid.UserLoginID, date, from, subject, body string) networkid.MessageID {
	return networkid.MessageID(FallbackPrefix + string(login) + ":" + hex.EncodeToString(hashParts("mail.fallback", date, from, subject, body)))
}

func ParseMessageID(msgID networkid.MessageID) (login networkid.UserLoginID, messageID string, fallback bool) {
	s := string(msgID)
	if rest, ok := strings.CutPrefix(s, FallbackPrefix); ok {
		l, _, _ := strings.Cut(rest, ":")
		return networkid.UserLoginID(l), "", true
	}
	l, m, _ := strings.Cut(s, ":")
	return networkid.UserLoginID(l), m, false
}

func ThreadPortalID(login networkid.UserLoginID, rootMessageID string) networkid.PortalID {
	return networkid.PortalID(base64.RawURLEncoding.EncodeToString(hashParts("mail.room", string(login), rootMessageID)))
}

func ThreadPortalKey(login networkid.UserLoginID, rootMessageID string) networkid.PortalKey {
	return networkid.PortalKey{ID: ThreadPortalID(login, rootMessageID), Receiver: login}
}

func FolderPortalID(role string) networkid.PortalID {
	return networkid.PortalID(FolderPrefix + role)
}

func FolderPortalKey(login networkid.UserLoginID, role string) networkid.PortalKey {
	return networkid.PortalKey{ID: FolderPortalID(role), Receiver: login}
}

func ParseFolderPortalID(portalID networkid.PortalID) (string, bool) {
	return strings.CutPrefix(string(portalID), FolderPrefix)
}
