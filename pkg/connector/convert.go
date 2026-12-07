package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/format"
	"maunium.net/go/mautrix/id"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/mailcat"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

const (
	maxInlineText       = 10 << 10
	maxInlineRecipients = 10
	maxEventBytes       = 40 << 10
	maxAttachmentSize   = 25 << 20

	fieldPrefix = "com.intbox.email."
)

type RecipientField struct {
	Address string    `json:"address"`
	Name    string    `json:"name,omitempty"`
	UserID  id.UserID `json:"user_id"`
}

func (ec *EmailClient) userIDFor(addr string) id.UserID {
	if ec.self.Matches(addr) {
		return ec.login.UserMXID
	}
	return ec.main.Bridge.Matrix.FormatGhostMXID(ec.ghostID(addr))
}

func (ec *EmailClient) recipientFields(list []msgconv.Address) []RecipientField {
	out := make([]RecipientField, 0, len(list))
	for _, a := range list {
		out = append(out, RecipientField{Address: a.Address, Name: a.Name, UserID: ec.userIDFor(a.Address)})
	}
	return out
}

const fullAttachedNote = "\n\n[This mail continues in the intbox app.]"

func encodedSize(content *event.MessageEventContent, extra map[string]any) int {
	data, err := json.Marshal(&event.Content{Parsed: content, Raw: extra})
	if err != nil {
		return math.MaxInt
	}
	return len(data)
}

func fitText(content *event.MessageEventContent, extra map[string]any, text string) (string, bool) {
	note := strings.TrimPrefix(content.Body, text)
	cut := false
	for range 16 {
		over := encodedSize(content, extra) + len(`,"com.intbox.email.text_truncated":true`) - maxEventBytes
		if over <= 0 {
			break
		}
		if content.FormattedBody != "" {
			content.Format = ""
			content.FormattedBody = ""
			continue
		}
		text, _ = truncate(text, max(len(text)-over-256, 0))
		content.Body = text + note
		cut = true
		if text == "" {
			break
		}
	}
	return text, cut
}

func uploadFull(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, full map[string]any) (map[string]any, error) {
	if portal.MXID == "" {
		return nil, fmt.Errorf("thread room doesn't exist yet")
	}
	data, err := json.Marshal(full)
	if err != nil {
		return nil, err
	}
	url, file, err := intent.UploadMedia(ctx, portal.MXID, data, "message.json", "application/json")
	if err != nil {
		return nil, err
	}
	ref := map[string]any{"mimetype": "application/json", "size": len(data)}
	if file != nil {
		ref["file"] = file
	} else {
		ref["url"] = url
	}
	return ref, nil
}

var invisibleHTML = regexp.MustCompile(`(?is)<(style|script|head|title)\b[^>]*>.*?</(style|script|head|title)\s*>|<!--.*?-->`)

var blankLines = regexp.MustCompile(`\n[ \t]*(\n[ \t]*)+`)

func htmlToText(html string) string {
	text := format.HTMLToText(invisibleHTML.ReplaceAllString(html, ""))
	return strings.TrimSpace(blankLines.ReplaceAllString(text, "\n\n"))
}

func truncate(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	cut := n
	for cut > 0 && cut < len(s) && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut], true
}

func msgTypeFor(mime string) event.MessageType {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return event.MsgImage
	case strings.HasPrefix(mime, "video/"):
		return event.MsgVideo
	case strings.HasPrefix(mime, "audio/"):
		return event.MsgAudio
	default:
		return event.MsgFile
	}
}

func (ec *EmailClient) mailMetadata(p *msgconv.Parsed, gmailMsgID uint64) *MessageMetadata {
	return &MessageMetadata{
		MessageID:  p.MessageID,
		From:       p.From,
		ReplyTo:    p.ReplyTo,
		To:         p.To,
		Cc:         p.Cc,
		Date:       p.Date,
		Subject:    p.Subject,
		References: p.References,
		GmailMsgID: gmailMsgID,
	}
}

func (ec *EmailClient) convertMail(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, p *msgconv.Parsed, provider mailcat.Category, msgID networkid.MessageID) (*bridgev2.ConvertedMessage, error) {
	log := zerolog.Ctx(ctx)
	fullText := p.Text
	if strings.TrimSpace(fullText) == "" && p.HTML != "" {
		fullText = htmlToText(p.HTML)
	}
	text, textTruncated := truncate(fullText, maxInlineText)
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: text}
	to, cc := ec.recipientFields(p.To), ec.recipientFields(p.Cc)
	var bcc []RecipientField
	if p.From != nil && ec.self.Matches(p.From.Address) {
		bcc = ec.recipientFields(p.Bcc)
	}
	replyTo := ec.recipientFields(p.ReplyTo)
	extra := map[string]any{
		fieldPrefix + "message_id":  p.MessageID,
		fieldPrefix + "key":         string(msgID),
		fieldPrefix + "subject":     p.Subject,
		fieldPrefix + "date":        p.Date.UnixMilli(),
		fieldPrefix + "received_as": ec.self.ReceivedAs(append(append([]string{}, p.DeliveredTo...), addrStrings(append(p.To, p.Cc...))...)...),
	}
	recipientsCut := false
	for _, field := range []struct {
		name string
		list []RecipientField
	}{{"to", to}, {"cc", cc}, {"bcc", bcc}, {"reply_to", replyTo}} {
		if field.name != "to" && field.name != "cc" && len(field.list) == 0 {
			continue
		}
		shown := field.list
		if len(shown) > maxInlineRecipients {
			shown = shown[:maxInlineRecipients]
			extra[fieldPrefix+field.name+"_count"] = len(field.list)
			recipientsCut = true
		}
		extra[fieldPrefix+field.name] = shown
	}
	fromSelf := p.From != nil && ec.self.Matches(p.From.Address)
	extra[fieldPrefix+"category"] = string(categoryFor(p, fromSelf, provider))
	if p.From != nil {
		extra[fieldPrefix+"from"] = ec.recipientFields([]msgconv.Address{*p.From})[0]
	}
	if len(p.InReplyTo) > 0 {
		extra[fieldPrefix+"in_reply_to"] = p.InReplyTo[0]
	}
	htmlInline := false
	if p.HTML != "" {
		content.Format = event.FormatHTML
		content.FormattedBody = p.HTML
		if encodedSize(content, extra) <= maxEventBytes {
			htmlInline = true
		} else {
			content.Format = ""
			content.FormattedBody = ""
		}
	}
	if textTruncated || recipientsCut || (p.HTML != "" && !htmlInline) {
		full := map[string]any{"text": fullText, "to": to, "cc": cc}
		if p.HTML != "" {
			full["html"] = p.HTML
		}
		if len(bcc) > 0 {
			full["bcc"] = bcc
		}
		if len(replyTo) > 0 {
			full["reply_to"] = replyTo
		}
		if ref, err := uploadFull(ctx, portal, intent, full); err != nil {
			log.Warn().Err(err).Int("text_size", len(fullText)).Int("html_size", len(p.HTML)).Msg("Failed to upload the full mail, bridging the shortened version")
		} else {
			extra[fieldPrefix+"full"] = ref
			content.Body = text + fullAttachedNote
		}
	}
	if fitted, cut := fitText(content, extra, text); cut {
		text = fitted
		textTruncated = true
	}
	if textTruncated {
		extra[fieldPrefix+"text_truncated"] = true
	}
	converted := &bridgev2.ConvertedMessage{
		Parts: []*bridgev2.ConvertedMessagePart{{
			ID:         "",
			Type:       event.EventMessage,
			Content:    content,
			Extra:      extra,
			DBMetadata: ec.mailMetadata(p, 0),
		}},
	}
	if len(p.InReplyTo) > 0 {
		converted.ReplyTo = &networkid.MessageOptionalPartID{MessageID: emailid.MakeMessageID(ec.login.ID, p.InReplyTo[0])}
	}
	for i, att := range p.Attachments {
		if len(att.Data) == 0 || portal.MXID == "" {
			continue
		}
		if len(att.Data) > maxAttachmentSize {
			log.Warn().Int("size", len(att.Data)).Str("filename", att.Filename).Msg("Skipping oversized attachment")
			continue
		}
		name := att.Filename
		if name == "" {
			name = fmt.Sprintf("attachment-%d", i+1)
		}
		mime := att.ContentType
		if mime == "" {
			mime = "application/octet-stream"
		}
		url, file, err := intent.UploadMedia(ctx, portal.MXID, att.Data, name, mime)
		if err != nil {
			log.Warn().Err(err).Str("filename", name).Msg("Failed to upload attachment")
			continue
		}
		attContent := &event.MessageEventContent{
			MsgType:  msgTypeFor(mime),
			Body:     name,
			FileName: name,
			Info:     &event.FileInfo{MimeType: mime, Size: len(att.Data)},
		}
		if file != nil {
			attContent.File = file
		} else {
			attContent.URL = url
		}
		attExtra := map[string]any{fieldPrefix + "attachment": true, fieldPrefix + "attachment_of": string(msgID)}
		if att.ContentID != "" {
			attExtra[fieldPrefix+"content_id"] = att.ContentID
		}
		if att.Inline {
			attExtra[fieldPrefix+"inline"] = true
		}
		converted.Parts = append(converted.Parts, &bridgev2.ConvertedMessagePart{
			ID:      networkid.PartID(fmt.Sprintf("att.%d", i)),
			Type:    event.EventMessage,
			Content: attContent,
			Extra:   attExtra,
		})
	}
	return converted, nil
}

func addrStrings(list []msgconv.Address) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.Address
	}
	return out
}
