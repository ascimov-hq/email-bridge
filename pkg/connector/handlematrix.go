package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/mailclient"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

const sendRetries = 3

var (
	_ bridgev2.MembershipHandlingNetworkAPI = (*EmailClient)(nil)
	_ bridgev2.EditHandlingNetworkAPI       = (*EmailClient)(nil)

	ErrSentMailEdit = bridgev2.WrapErrorInStatus(errors.New("mail can't be changed after it's sent")).
			WithErrorReason(event.MessageStatusUnsupported).WithIsCertain(true).WithErrorAsMessage().WithSendNotice(true)

	ErrNotConnected = bridgev2.WrapErrorInStatus(errors.New("not connected to the mail server")).
			WithErrorReason(event.MessageStatusNetworkError).WithIsCertain(true).WithSendNotice(true)
	ErrNoParentMail = bridgev2.WrapErrorInStatus(errors.New("this thread has no mail to reply to")).
			WithErrorReason(event.MessageStatusUnsupported).WithIsCertain(true).WithErrorAsMessage().WithSendNotice(true)
	ErrNoRecipients = bridgev2.WrapErrorInStatus(errors.New("the mail has no recipients")).
			WithErrorReason(event.MessageStatusUnsupported).WithIsCertain(true).WithErrorAsMessage().WithSendNotice(true)
	ErrFolderRoom = bridgev2.WrapErrorInStatus(errors.New("can't send mail in a folder space")).
			WithErrorReason(event.MessageStatusUnsupported).WithIsCertain(true).WithErrorAsMessage().WithSendNotice(true)
	ErrMediaDownload = bridgev2.WrapErrorInStatus(errors.New("couldn't download the file")).
				WithErrorReason(event.MessageStatusGenericError).WithIsCertain(true).WithErrorAsMessage().WithSendNotice(true)
)

func rawAddresses(raw map[string]any, key string) ([]msgconv.Address, bool) {
	val, ok := raw[key]
	if !ok {
		return nil, false
	}
	data, err := json.Marshal(val)
	if err != nil {
		return nil, false
	}
	var list []msgconv.Address
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, false
	}
	out := make([]msgconv.Address, 0, len(list))
	for _, a := range list {
		if norm, err := emailid.NormalizeAddress(a.Address); err == nil {
			out = append(out, msgconv.Address{Name: a.Name, Address: norm})
		}
	}
	return out, true
}

func isMediaMessage(content *event.MessageEventContent) bool {
	switch content.MsgType {
	case event.MsgImage, event.MsgFile, event.MsgVideo, event.MsgAudio:
		return true
	}
	return false
}

func (ec *EmailClient) downloadAttachment(ctx context.Context, content *event.MessageEventContent) (*msgconv.Attachment, error) {
	url := content.URL
	if content.File != nil {
		url = content.File.URL
	}
	data, err := ec.main.Bridge.Bot.DownloadMedia(ctx, url, content.File)
	if err != nil {
		return nil, err
	}
	name := content.FileName
	if name == "" {
		name = content.Body
	}
	mime := "application/octet-stream"
	if content.Info != nil && content.Info.MimeType != "" {
		mime = content.Info.MimeType
	}
	return &msgconv.Attachment{Filename: name, ContentType: mime, Data: data}, nil
}

func mediaCaption(content *event.MessageEventContent) string {
	if content.FileName != "" && content.Body != content.FileName {
		return content.Body
	}
	return ""
}

func (ec *EmailClient) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	if _, ok := emailid.ParseFolderPortalID(msg.Portal.ID); ok {
		return nil, ErrFolderRoom
	}
	if ec.account == nil {
		return nil, ErrNotConnected
	}
	content := msg.Content
	var sender id.UserID
	if msg.Event != nil {
		sender = msg.Event.Sender
	}
	if isMediaMessage(content) && msg.Event != nil {
		user, err := ec.main.Bridge.GetExistingUserByMXID(ctx, sender)
		if err == nil && user != nil && ec.main.acknowledgeDraftEvent(ctx, user, msg.Portal.MXID, msg.Portal, msg.Event.ID, content, false) {
			return &bridgev2.MatrixMessageResponse{DB: &database.Message{
				ID:       networkid.MessageID("draft:" + string(msg.Event.ID)),
				SenderID: networkid.UserID(ec.self.Address()),
				Metadata: &MessageMetadata{},
			}}, nil
		}
	}
	var parentID networkid.MessageID
	if msg.ReplyTo != nil {
		parentID = msg.ReplyTo.ID
	}
	out, err := ec.ReplyDefaults(ctx, msg.Portal.PortalKey, parentID)
	if err != nil {
		return nil, ErrNoParentMail.WithMessage(err.Error())
	}
	var raw map[string]any
	if msg.Event != nil {
		raw = msg.Event.Content.Raw
	}
	if list, ok := rawAddresses(raw, fieldPrefix+"to"); ok {
		out.To = list
	}
	if list, ok := rawAddresses(raw, fieldPrefix+"cc"); ok {
		out.Cc = list
	}
	if list, ok := rawAddresses(raw, fieldPrefix+"bcc"); ok {
		out.Bcc = list
	}
	if s, ok := raw[fieldPrefix+"subject"].(string); ok {
		out.Subject = s
	}
	if len(out.Recipients()) == 0 {
		return nil, ErrNoRecipients
	}
	if isMediaMessage(content) {
		att, err := ec.downloadAttachment(ctx, content)
		if err != nil {
			return nil, ErrMediaDownload.WithMessage(fmt.Sprintf("Couldn't download the file: %v", err))
		}
		out.Attachments = []msgconv.Attachment{*att}
		out.Text = mediaCaption(content)
	} else {
		out.Text = content.Body
		if content.Format == event.FormatHTML {
			out.HTML = content.FormattedBody
		}
	}
	res, err := ec.deliver(ctx, out)
	if err != nil {
		return nil, bridgev2.WrapErrorInStatus(err).
			WithErrorReason(event.MessageStatusNetworkError).
			WithMessage(fmt.Sprintf("The mail server didn't accept the mail: %v", err)).
			WithIsCertain(true).
			WithSendNotice(true)
	}
	msgID := emailid.MakeMessageID(ec.login.ID, out.MessageID)
	return &bridgev2.MatrixMessageResponse{
		DB: &database.Message{
			ID:        msgID,
			SenderID:  networkid.UserID(ec.self.Address()),
			Timestamp: out.Date,
			Metadata: &MessageMetadata{
				MessageID:  out.MessageID,
				From:       &out.From,
				To:         out.To,
				Cc:         out.Cc,
				Date:       out.Date,
				Subject:    out.Subject,
				References: out.References,
			},
		},
		PostSave: func(ctx context.Context, _ *database.Message) {
			if err := ec.recordSent(ctx, msgID, res); err != nil {
				zerolog.Ctx(ctx).Err(err).Msg("Failed to record sent copy")
			}
			if err := ec.updateThreadSpaces(ctx, msg.Portal.PortalKey); err != nil {
				zerolog.Ctx(ctx).Err(err).Msg("Failed to update thread spaces")
			}
		},
	}, nil
}

func (ec *EmailClient) HandleMatrixReadReceipt(ctx context.Context, msg *bridgev2.MatrixReadReceipt) error {
	if ec.account == nil {
		return nil
	}
	if _, ok := emailid.ParseFolderPortalID(msg.Portal.ID); ok {
		return nil
	}
	return ec.MarkThreadRead(ctx, msg.Portal.PortalKey)
}

func (ec *EmailClient) HandleMatrixMembership(ctx context.Context, msg *bridgev2.MatrixMembershipChange) (*bridgev2.MatrixMembershipResult, error) {
	if _, ok := emailid.ParseFolderPortalID(msg.Portal.ID); ok {
		return nil, nil
	}
	if !msg.Type.IsSelf || msg.Event == nil || msg.Event.Sender != ec.login.UserMXID {
		return nil, nil
	}
	log := zerolog.Ctx(ctx)
	switch {
	case msg.Type.To == event.MembershipLeave && msg.Type.From == event.MembershipJoin:
		if err := ec.MoveThread(ctx, msg.Portal.PortalKey, ActionBin); err != nil && !errors.Is(err, ErrNothingToMove) {
			log.Err(err).Msg("Failed to move left thread to Bin")
			return nil, err
		}
	case msg.Type == bridgev2.Join:
		space, _, err := ec.threadSpace(ctx, msg.Portal.PortalKey)
		if err != nil {
			return nil, err
		}
		if space == mailclient.RoleBin {
			if err := ec.MoveThread(ctx, msg.Portal.PortalKey, ActionInbox); err != nil && !errors.Is(err, ErrNothingToMove) {
				log.Err(err).Msg("Failed to restore rejoined thread")
				return nil, err
			}
		}
	}
	return nil, nil
}

func trimCommandWord(raw, command string) string {
	trimmed := strings.TrimLeft(raw, " \t")
	if len(trimmed) >= len(command) && strings.EqualFold(trimmed[:len(command)], command) {
		return trimmed[len(command):]
	}
	return raw
}

func (ec *EmailClient) HandleMatrixEdit(ctx context.Context, msg *bridgev2.MatrixEdit) error {
	target := msg.EditTarget
	if target == nil || !strings.HasPrefix(string(target.ID), "draft:") {
		return ErrSentMailEdit
	}
	if meta, ok := target.Metadata.(*MessageMetadata); ok && meta.DraftSent {
		ec.main.sendNotice(ctx, msg.Portal.MXID, "That mail was already sent; edits don't change it.")
		return nil
	}
	if msg.Event == nil {
		return nil
	}
	user, err := ec.main.Bridge.GetExistingUserByMXID(ctx, msg.Event.Sender)
	if err != nil || user == nil {
		return nil
	}
	trigger := &event.MessageEventContent{MsgType: event.MsgText}
	if !ec.main.acknowledgeDraftEvent(ctx, user, msg.Portal.MXID, msg.Portal, msg.Event.ID, trigger, false) {
		ec.main.sendNotice(ctx, msg.Portal.MXID, "That draft was dropped; edits don't change it. Send a new `$cmdprefix compose` to start again.")
	}
	return nil
}
