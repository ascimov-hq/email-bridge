package connector

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/commands"
	"maunium.net/go/mautrix/bridgev2/matrix"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/format"
	"maunium.net/go/mautrix/id"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

const historyWindow = 200

type openKind int

const (
	openCompose openKind = iota
	openDeleteForever
)

type openCommand struct {
	kind    openKind
	eventID id.EventID
	text    string
	replyTo id.EventID
	media   []*event.MessageEventContent
}

type draftState struct {
	client   *EmailClient
	portal   *bridgev2.Portal
	out      *msgconv.Outgoing
	inThread bool
}

func splitCommand(body, prefix string, managementRoom bool) (string, string) {
	body = strings.TrimLeft(body, " \t\n")
	if rest, ok := strings.CutPrefix(body, prefix); ok && (rest == "" || unicode.IsSpace(rune(rest[0]))) {
		body = strings.TrimLeft(rest, " \t")
	} else if !managementRoom {
		return "", body
	}
	end := strings.IndexFunc(body, unicode.IsSpace)
	if end < 0 {
		return strings.ToLower(body), ""
	}
	return strings.ToLower(body[:end]), body[end:]
}

func (ec *EmailConnector) matrixConnector() (*matrix.Connector, error) {
	conn, ok := ec.Bridge.Matrix.(*matrix.Connector)
	if !ok {
		return nil, errors.New("matrix connector unavailable")
	}
	return conn, nil
}

func (ec *EmailConnector) readableEvent(ctx context.Context, conn *matrix.Connector, evt *event.Event) (*event.Event, bool) {
	if evt.Type == event.EventEncrypted {
		if conn.Crypto == nil {
			return nil, false
		}
		decrypted, err := conn.Crypto.Decrypt(ctx, evt)
		if err != nil {
			return nil, false
		}
		evt = decrypted
	}
	if evt.Type != event.EventMessage {
		return evt, true
	}
	if evt.Content.Parsed == nil {
		_ = evt.Content.ParseRaw(evt.Type)
	}
	return evt, true
}

func (ec *EmailConnector) findOpenCommand(ctx context.Context, roomID id.RoomID, anchor id.EventID, user id.UserID, includeAnchor, managementRoom bool) (*openCommand, error) {
	conn, err := ec.matrixConnector()
	if err != nil {
		return nil, err
	}
	resp, err := conn.Bot.Context(ctx, roomID, anchor, nil, historyWindow)
	if err != nil {
		return nil, err
	}
	events := resp.EventsBefore
	if includeAnchor && resp.Event != nil {
		events = append([]*event.Event{resp.Event}, events...)
	}
	prefix := ec.Bridge.Config.CommandPrefix
	edits := map[id.EventID]*event.MessageEventContent{}
	var media []*event.MessageEventContent
	for _, raw := range events {
		if raw.Sender != user {
			continue
		}
		if raw.Type != event.EventMessage && raw.Type != event.EventEncrypted {
			continue
		}
		if raw.Unsigned.RedactedBecause != nil {
			continue
		}
		evt, ok := ec.readableEvent(ctx, conn, raw)
		if !ok {
			return nil, nil
		}
		if evt.Type != event.EventMessage {
			continue
		}
		if dp, _ := evt.Content.Raw[appservice.DoublePuppetKey].(string); dp != "" && dp == conn.AS.DoublePuppetValue {
			continue
		}
		content := evt.Content.AsMessage()
		if content.RelatesTo != nil && content.RelatesTo.Type == event.RelReplace {
			if _, seen := edits[content.RelatesTo.EventID]; !seen && content.NewContent != nil {
				edits[content.RelatesTo.EventID] = content.NewContent
			}
			continue
		}
		if isMediaMessage(content) {
			media = append([]*event.MessageEventContent{content}, media...)
			continue
		}
		replyTo := content.RelatesTo.GetReplyTo()
		if edited, ok := edits[evt.ID]; ok {
			content = edited
		}
		content.RemoveReplyFallback()
		cmd, rest := splitCommand(content.Body, prefix, managementRoom)
		switch cmd {
		case "compose":
			return &openCommand{kind: openCompose, eventID: evt.ID, text: rest, replyTo: replyTo, media: media}, nil
		case "delete-forever":
			if len(media) > 0 {
				return nil, nil
			}
			return &openCommand{kind: openDeleteForever, eventID: evt.ID}, nil
		default:
			return nil, nil
		}
	}
	return nil, nil
}

func (ec *EmailConnector) resolveThread(user *bridgev2.User, portal *bridgev2.Portal) (*EmailClient, error) {
	if portal == nil {
		return nil, errors.New("this command only works in an email thread room")
	}
	if _, isFolder := emailid.ParseFolderPortalID(portal.ID); isFolder {
		return nil, errors.New("this command only works in an email thread room, not in a folder space")
	}
	login := ec.Bridge.GetCachedUserLoginByID(portal.Receiver)
	if login == nil || login.UserMXID != user.MXID {
		return nil, errors.New("this thread belongs to an email account that isn't yours")
	}
	client, ok := login.Client.(*EmailClient)
	if !ok {
		return nil, errors.New("this email account isn't loaded")
	}
	return client, nil
}

func (ec *EmailConnector) composeClient(user *bridgev2.User, from string) (*EmailClient, error) {
	if from != "" {
		for _, login := range user.GetUserLogins() {
			if client, ok := login.Client.(*EmailClient); ok && client.self.Matches(from) {
				return client, nil
			}
		}
		return nil, fmt.Errorf("none of your linked accounts is `%s`. Use `$cmdprefix list-logins` to see them", from)
	}
	login := user.GetDefaultLogin()
	if login == nil {
		return nil, errors.New("you have no linked email account. Use `$cmdprefix login` first")
	}
	client, ok := login.Client.(*EmailClient)
	if !ok {
		return nil, errors.New("your email account isn't loaded")
	}
	return client, nil
}

func (ec *EmailConnector) prepareDraft(ctx context.Context, user *bridgev2.User, portal *bridgev2.Portal, text string, replyTo id.EventID) (*draftState, []string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, []string{}, nil
	}
	draft, problems := msgconv.ParseDraft(text)
	if len(problems) > 0 {
		return nil, problems, nil
	}
	state := &draftState{}
	if portal != nil {
		client, err := ec.resolveThread(user, portal)
		if err != nil {
			return nil, nil, err
		}
		var parentID networkid.MessageID
		if replyTo != "" {
			part, err := ec.Bridge.DB.Message.GetPartByMXID(ctx, replyTo)
			if err != nil {
				return nil, nil, err
			}
			if part == nil || part.Room != portal.PortalKey {
				return nil, nil, errors.New("the message you replied to isn't a mail in this thread")
			}
			parentID = part.ID
		}
		out, err := client.ReplyDefaults(ctx, portal.PortalKey, parentID)
		if err != nil {
			return nil, nil, err
		}
		state.client, state.portal, state.out, state.inThread = client, portal, out, true
	} else {
		client, err := ec.composeClient(user, draft.From)
		if err != nil {
			return nil, nil, err
		}
		if !draft.HasRecipients() {
			return nil, []string{"A new mail needs at least one recipient in `To`, `Cc` or `Bcc`."}, nil
		}
		state.client, state.out = client, client.newOutgoing()
	}
	if draft.HasTo {
		state.out.To = draft.To
	}
	if draft.HasCc {
		state.out.Cc = draft.Cc
	}
	if draft.HasBcc {
		state.out.Bcc = draft.Bcc
	}
	if draft.HasSubject {
		state.out.Subject = draft.Subject
	}
	state.out.Text = draft.Body
	if len(state.out.Recipients()) == 0 {
		return nil, []string{"The mail has no recipients."}, nil
	}
	if strings.TrimSpace(state.out.Text) == "" && !draft.HasSubject {
		return nil, []string{"The mail has no text."}, nil
	}
	return state, nil, nil
}

func mediaName(content *event.MessageEventContent) string {
	if content.FileName != "" {
		return content.FileName
	}
	return content.Body
}

func countWords(s string) int {
	return len(strings.Fields(s))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func (ec *EmailConnector) draftSummary(state *draftState, attachments int, updated bool) string {
	out := state.out
	parts := []string{"to " + msgconv.FormatAddresses(out.To)}
	if len(out.Cc) > 0 {
		parts = append(parts, "cc "+msgconv.FormatAddresses(out.Cc))
	}
	if len(out.Bcc) > 0 {
		parts = append(parts, "bcc "+msgconv.FormatAddresses(out.Bcc))
	}
	if out.Subject != "" {
		parts = append(parts, fmt.Sprintf("subject %q", out.Subject))
	} else {
		parts = append(parts, "no subject")
	}
	if words := countWords(out.Text); words > 0 {
		parts = append(parts, "body "+plural(words, "word", "words"))
	} else {
		parts = append(parts, "no body")
	}
	if attachments > 0 {
		parts = append(parts, plural(attachments, "attachment", "attachments"))
	}
	label := "Draft"
	switch {
	case updated:
		label = "Draft updated"
	case state.inThread:
		label = "Reply draft"
	}
	prefix := ec.Bridge.Config.CommandPrefix
	return fmt.Sprintf("%s from %s: %s.  \nUpload files to attach them, `%s confirm` to send, `%s cancel` to drop.",
		label, out.From.Address, strings.Join(parts, " · "), prefix, prefix)
}

func attachmentKind(content *event.MessageEventContent) string {
	switch content.MsgType {
	case event.MsgImage:
		return "image"
	case event.MsgVideo:
		return "video"
	case event.MsgAudio:
		return "audio"
	default:
		return "file"
	}
}

func (ec *EmailConnector) sendNotice(ctx context.Context, roomID id.RoomID, markdown string) {
	content := format.RenderMarkdown(strings.ReplaceAll(markdown, "$cmdprefix", ec.Bridge.Config.CommandPrefix), true, false)
	content.MsgType = event.MsgNotice
	_, _ = ec.Bridge.Bot.SendMessage(ctx, roomID, event.EventMessage, &event.Content{Parsed: &content}, nil)
}

func (ec *EmailConnector) acknowledgeDraftEvent(ctx context.Context, user *bridgev2.User, roomID id.RoomID, portal *bridgev2.Portal, eventID id.EventID, trigger *event.MessageEventContent, managementRoom bool) bool {
	open, err := ec.findOpenCommand(ctx, roomID, eventID, user.MXID, true, managementRoom)
	if err != nil || open == nil || open.kind != openCompose {
		return false
	}
	if isMediaMessage(trigger) {
		ec.sendNotice(ctx, roomID, fmt.Sprintf("Attached %s %s (%s).", attachmentKind(trigger), mediaName(trigger), plural(len(open.media), "attachment", "attachments")))
		return true
	}
	state, problems, err := ec.prepareDraft(ctx, user, portal, open.text, open.replyTo)
	switch {
	case err != nil:
		ec.sendNotice(ctx, roomID, capitalize(err.Error()))
	case problems != nil:
		ec.sendNotice(ctx, roomID, "The edited draft has problems: "+strings.Join(problems, " "))
	default:
		ec.sendNotice(ctx, roomID, ec.draftSummary(state, len(open.media), true))
	}
	return true
}

type commandWrapper struct {
	inner bridgev2.CommandProcessor
	ec    *EmailConnector
}

func (cw *commandWrapper) Handle(ctx context.Context, roomID id.RoomID, eventID id.EventID, user *bridgev2.User, message string, replyTo id.EventID) {
	if roomID == user.ManagementRoom && !commandStateOpen(user) {
		if evt, err := cw.ec.Bridge.Bot.GetEvent(ctx, roomID, eventID); err == nil && evt != nil {
			if content, ok := evt.Content.Parsed.(*event.MessageEventContent); ok {
				isEdit := content.RelatesTo != nil && content.RelatesTo.Type == event.RelReplace
				if isMediaMessage(content) || isEdit {
					if cw.ec.acknowledgeDraftEvent(ctx, user, roomID, nil, eventID, content, true) || isEdit {
						return
					}
				}
			}
		}
	}
	cw.inner.Handle(ctx, roomID, eventID, user, message, replyTo)
}

func commandStateOpen(user *bridgev2.User) bool {
	return commands.LoadCommandState(user) != nil
}
