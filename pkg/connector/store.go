package connector

import (
	"context"
	"errors"
	"fmt"
	"maunium.net/go/mautrix/bridgev2/status"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"

	"github.com/ascimov-hq/email/pkg/connector/emaildb"
	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/goimap"
	"github.com/ascimov-hq/email/pkg/mailcat"
	"github.com/ascimov-hq/email/pkg/mailclient"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

var _ mailclient.Store = (*EmailClient)(nil)

func (ec *EmailClient) FolderState(ctx context.Context, role mailclient.Role) (mailclient.FolderState, error) {
	ec.metaLock.Lock()
	defer ec.metaLock.Unlock()
	if fm := ec.meta().Folders[role]; fm != nil {
		return fm.State, nil
	}
	return mailclient.FolderState{}, nil
}

func (ec *EmailClient) SaveFolderState(ctx context.Context, role mailclient.Role, state mailclient.FolderState) error {
	ec.metaLock.Lock()
	fm := ec.meta().Folders[role]
	if fm == nil {
		ec.metaLock.Unlock()
		return nil
	}
	if ec.firstSync[role] && state.UIDNext != 0 && ec.staging.active {
		ec.staging.held[role] = state
		delete(ec.firstSync, role)
		if len(ec.firstSync) > 0 {
			ec.metaLock.Unlock()
			return nil
		}
		held := ec.staging.held
		ec.metaLock.Unlock()
		if err := ec.flushStaged(ctx); err != nil {
			return err
		}
		ec.metaLock.Lock()
		defer ec.metaLock.Unlock()
		for r, st := range held {
			if f := ec.meta().Folders[r]; f != nil {
				f.State = st
			}
		}
		if err := ec.login.Save(ctx); err != nil {
			return err
		}
		if len(ec.catchUp) == 0 {
			ec.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
		}
		return nil
	}
	defer ec.metaLock.Unlock()
	if fm.State != state {
		fm.State = state
		if err := ec.login.Save(ctx); err != nil {
			return err
		}
	}
	if ec.catchUp[role] {
		delete(ec.catchUp, role)
		if len(ec.catchUp) == 0 && len(ec.firstSync) == 0 {
			ec.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
		}
	}
	return nil
}

func (ec *EmailClient) KnownUIDs(ctx context.Context, role mailclient.Role, uidValidity uint32) ([]imap.UID, error) {
	raw, err := ec.main.DB.KnownUIDs(ctx, ec.login.ID, string(role), uidValidity)
	if err != nil {
		return nil, err
	}
	out := make([]imap.UID, len(raw))
	for i, u := range raw {
		out[i] = imap.UID(u)
	}
	return out, nil
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, want) {
			return true
		}
	}
	return false
}

func spaceFor(role mailclient.Role, labels []string) mailclient.Role {
	if role != mailclient.RoleAll {
		return role
	}
	switch {
	case hasLabel(labels, `\Draft`):
		return ""
	case hasLabel(labels, `\Trash`):
		return mailclient.RoleBin
	case hasLabel(labels, `\Spam`):
		return mailclient.RoleJunk
	case hasLabel(labels, `\Inbox`):
		return mailclient.RoleInbox
	case hasLabel(labels, `\Sent`):
		return mailclient.RoleSent
	default:
		return mailclient.RoleArchive
	}
}

func hasFlag(flags []imap.Flag, want imap.Flag) bool {
	for _, f := range flags {
		if strings.EqualFold(string(f), string(want)) {
			return true
		}
	}
	return false
}

func flagStrings(flags []imap.Flag) []string {
	out := make([]string, len(flags))
	for i, f := range flags {
		out[i] = string(f)
	}
	return out
}

func sameMail(meta *MessageMetadata, fromHeader, dateHeader string) bool {
	if meta == nil {
		return true
	}
	if fromHeader != "" && meta.From != nil {
		if a, err := mail.ParseAddress(fromHeader); err == nil {
			if norm, err := emailid.NormalizeAddress(a.Address); err == nil && norm != meta.From.Address {
				return false
			}
		}
	}
	if dateHeader != "" && !meta.Date.IsZero() {
		if d, err := mail.ParseDate(dateHeader); err == nil && !d.Equal(meta.Date) {
			return false
		}
	}
	return true
}

func (ec *EmailClient) findExisting(ctx context.Context, messageID string, gmailMsgID uint64, from, date string) (*database.Message, error) {
	if gmailMsgID != 0 {
		id, err := ec.main.DB.MessageIDByGmailID(ctx, ec.login.ID, gmailMsgID)
		if err != nil {
			return nil, err
		}
		if id != "" {
			return ec.main.Bridge.DB.Message.GetFirstPartByID(ctx, ec.login.ID, id)
		}
	}
	if messageID == "" {
		return nil, nil
	}
	existing, err := ec.main.Bridge.DB.Message.GetFirstPartByID(ctx, ec.login.ID, emailid.MakeMessageID(ec.login.ID, messageID))
	if err != nil || existing == nil {
		return nil, err
	}
	meta, _ := existing.Metadata.(*MessageMetadata)
	if !sameMail(meta, from, date) {
		return nil, nil
	}
	return existing, nil
}

func (ec *EmailClient) HasMessage(ctx context.Context, evt *mailclient.EventNew) (bool, error) {
	if spaceFor(evt.Role, evt.GmailLabels) == "" {
		return true, nil
	}
	existing, err := ec.findExisting(ctx, evt.MessageID, evt.GmailMsgID, evt.HeaderFrom, evt.HeaderDate)
	return existing != nil, err
}

func (ec *EmailClient) HandleEvent(ctx context.Context, evt mailclient.Event) error {
	switch evt := evt.(type) {
	case *mailclient.EventNew:
		return ec.handleNew(ctx, evt)
	case *mailclient.EventFlags:
		return ec.handleFlags(ctx, evt)
	case *mailclient.EventVanished:
		return ec.handleVanished(ctx, evt)
	case *mailclient.EventReset:
		return ec.main.DB.DeleteFolder(ctx, ec.login.ID, string(evt.Role))
	}
	return nil
}

func (ec *EmailClient) putUID(ctx context.Context, evt *mailclient.EventNew, msgID networkid.MessageID, space mailclient.Role) error {
	return ec.main.DB.PutUID(ctx, &emaildb.UID{
		LoginID:     ec.login.ID,
		Folder:      string(evt.Role),
		UIDValidity: evt.UIDValidity,
		UID:         uint32(evt.UID),
		MessageID:   msgID,
		Space:       string(space),
		Seen:        hasFlag(evt.Flags, imap.FlagSeen),
		Flags:       flagStrings(evt.Flags),
		GmailMsgID:  evt.GmailMsgID,
	})
}

func (ec *EmailClient) handleNew(ctx context.Context, evt *mailclient.EventNew) error {
	space := spaceFor(evt.Role, evt.GmailLabels)
	if space == "" {
		return nil
	}
	log := zerolog.Ctx(ctx).With().Str("folder_role", string(evt.Role)).Uint32("uid", uint32(evt.UID)).Logger()
	if evt.Raw == nil {
		existing, err := ec.findExisting(ctx, evt.MessageID, evt.GmailMsgID, evt.HeaderFrom, evt.HeaderDate)
		if err != nil {
			return err
		}
		if existing == nil {
			log.Warn().Msg("Known message disappeared from the database, skipping copy")
			return nil
		}
		if err := ec.putUID(ctx, evt, existing.ID, space); err != nil {
			return err
		}
		return ec.updateThreadSpaces(ctx, existing.Room)
	}
	parsed, err := msgconv.Parse(evt.Raw)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to parse mail, bridging what was readable")
		if parsed == nil {
			parsed = &msgconv.Parsed{Text: string(evt.Raw)}
		}
	}
	if !parsed.HasDate {
		parsed.Date = evt.InternalDate
	}
	if ec.stageDuplicate(parsed.MessageID, evt, space) {
		return nil
	}
	existing, err := ec.findExisting(ctx, parsed.MessageID, evt.GmailMsgID, evt.HeaderFrom, evt.HeaderDate)
	if err != nil {
		return err
	}
	if existing != nil {
		if err := ec.putUID(ctx, evt, existing.ID, space); err != nil {
			return err
		}
		return ec.updateThreadSpaces(ctx, existing.Room)
	}
	msgID := emailid.MakeMessageID(ec.login.ID, parsed.MessageID)
	if parsed.MessageID == "" {
		msgID = ec.fallbackID(parsed)
	} else if collided, err := ec.main.Bridge.DB.Message.GetFirstPartByID(ctx, ec.login.ID, msgID); err != nil {
		return err
	} else if collided != nil {
		msgID = ec.fallbackID(parsed)
		if again, err := ec.main.Bridge.DB.Message.GetFirstPartByID(ctx, ec.login.ID, msgID); err != nil {
			return err
		} else if again != nil {
			if err := ec.putUID(ctx, evt, again.ID, space); err != nil {
				return err
			}
			return ec.updateThreadSpaces(ctx, again.Room)
		}
	}
	root := parsed.RootMessageID()
	if root == "" {
		root = string(msgID)
	}
	key := emailid.ThreadPortalKey(ec.login.ID, root)
	staged := &stagedMail{msgID: msgID, parsed: parsed, provider: mailcat.Category(evt.GmailCategory), root: root, key: key, seen: hasFlag(evt.Flags, imap.FlagSeen)}
	if ec.stageMail(staged, evt, space) {
		return nil
	}
	if err := ec.bridgeMail(ctx, key, root, msgID, parsed, space, hasFlag(evt.Flags, imap.FlagSeen), mailcat.Category(evt.GmailCategory)); err != nil {
		return err
	}
	if err := ec.putUID(ctx, evt, msgID, space); err != nil {
		return err
	}
	return ec.updateThreadSpaces(ctx, key)
}

func (ec *EmailClient) fallbackID(p *msgconv.Parsed) networkid.MessageID {
	body := p.Text
	if body == "" {
		body = p.HTML
	}
	return emailid.MakeFallbackMessageID(ec.login.ID, p.Date.UTC().Format(time.RFC3339), p.FromAddress(), p.Subject, body)
}

func (ec *EmailClient) ghostID(addr string) networkid.UserID {
	mxid := ec.main.Bridge.Matrix.FormatGhostMXID(networkid.UserID(addr))
	if len(mxid) > emailid.MaxUserIDLength {
		return emailid.HashedUserID(addr)
	}
	return networkid.UserID(addr)
}

func (ec *EmailClient) senderFor(a *msgconv.Address) bridgev2.EventSender {
	if a == nil {
		return bridgev2.EventSender{Sender: "unknown@invalid"}
	}
	if ec.self.Matches(a.Address) {
		return ec.selfSender()
	}
	return bridgev2.EventSender{Sender: ec.ghostID(a.Address)}
}

func (ec *EmailClient) memberFor(a msgconv.Address) bridgev2.ChatMember {
	if ec.self.Matches(a.Address) {
		return ec.selfMember()
	}
	addr := a.Address
	userID := ec.ghostID(addr)
	info := &bridgev2.UserInfo{Identifiers: []string{"mailto:" + addr}}
	if a.Name != "" {
		info.Name = ptr.Ptr(ec.main.Config.FormatDisplayname(a.Name, addr))
	}
	if emailid.IsHashedUserID(userID) {
		info.ExtraUpdates = func(ctx context.Context, ghost *bridgev2.Ghost) bool {
			gm := ghost.Metadata.(*GhostMetadata)
			if gm.Address == addr {
				return false
			}
			gm.Address = addr
			return true
		}
	}
	return bridgev2.ChatMember{
		EventSender: bridgev2.EventSender{Sender: userID},
		Membership:  event.MembershipJoin,
		UserInfo:    info,
	}
}

func (ec *EmailClient) threadMembers(all ...*msgconv.Parsed) *bridgev2.ChatMemberList {
	members := bridgev2.ChatMemberMap{}.Set(ec.selfMember())
	for _, p := range all {
		if p.From != nil {
			members = members.Set(ec.memberFor(*p.From))
		}
		for i, a := range p.To {
			if i >= ec.main.Config.MaxRoomRecipients {
				break
			}
			members = members.Set(ec.memberFor(a))
		}
	}
	return &bridgev2.ChatMemberList{MemberMap: members}
}

func (ec *EmailClient) threadJoinRule(ctx context.Context) *event.JoinRulesEventContent {
	rule := &event.JoinRulesEventContent{JoinRule: event.JoinRuleRestricted}
	for _, role := range spaceRoles {
		space, err := ec.main.Bridge.GetExistingPortalByKey(ctx, emailid.FolderPortalKey(ec.login.ID, string(role)))
		if err == nil && space != nil && space.MXID != "" {
			rule.Allow = append(rule.Allow, event.JoinRuleAllow{Type: event.JoinRuleAllowRoomMembership, RoomID: space.MXID})
		}
	}
	if len(rule.Allow) == 0 {
		return &event.JoinRulesEventContent{JoinRule: event.JoinRuleInvite}
	}
	return rule
}

func (ec *EmailClient) bridgeMail(ctx context.Context, key networkid.PortalKey, root string, msgID networkid.MessageID, p *msgconv.Parsed, space mailclient.Role, seen bool, provider mailcat.Category) error {
	portal, err := ec.main.Bridge.GetPortalByKey(ctx, key)
	if err != nil {
		return err
	}
	isRoot := p.MessageID != "" && p.MessageID == root
	members := ec.threadMembers(p)
	meta := portal.Metadata.(*PortalMetadata)
	sender := ec.senderFor(p.From)
	if portal.MXID == "" {
		info := ec.threadInfo(ctx, root, space, p, []*msgconv.Parsed{p})
		res := ec.login.QueueRemoteEvent(&simplevent.ChatResync{
			EventMeta: simplevent.EventMeta{
				Type:         bridgev2.RemoteEventChatResync,
				PortalKey:    key,
				Sender:       sender,
				CreatePortal: true,
				Timestamp:    p.Date,
			},
			ChatInfo: info,
		})
		if !res.Success {
			return fmt.Errorf("failed to create thread room: %w", res.Error)
		}
	} else {
		change := &bridgev2.ChatInfoChange{MemberChanges: members}
		if isRoot && !meta.HasRoot {
			change.ChatInfo = &bridgev2.ChatInfo{
				ExtraUpdates: func(ctx context.Context, portal *bridgev2.Portal) bool {
					m := portal.Metadata.(*PortalMetadata)
					m.HasRoot = true
					m.Subject = p.Subject
					return true
				},
			}
			if p.Subject != "" {
				change.ChatInfo.Name = ptr.Ptr(p.Subject)
			}
		}
		res := ec.login.QueueRemoteEvent(&simplevent.ChatInfoChange{
			EventMeta: simplevent.EventMeta{
				Type:      bridgev2.RemoteEventChatInfoChange,
				PortalKey: key,
				Sender:    sender,
				Timestamp: p.Date,
			},
			ChatInfoChange: change,
		})
		if res.Error != nil {
			zerolog.Ctx(ctx).Warn().Err(res.Error).Msg("Failed to update thread members")
		}
	}
	res := ec.login.QueueRemoteEvent(&simplevent.Message[*msgconv.Parsed]{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventMessage,
			PortalKey:    key,
			Sender:       sender,
			CreatePortal: true,
			Timestamp:    p.Date,
		},
		ID:   msgID,
		Data: p,
		ConvertMessageFunc: func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, p *msgconv.Parsed) (*bridgev2.ConvertedMessage, error) {
			return ec.convertMail(ctx, portal, intent, p, provider)
		},
	})
	if !res.Success && !res.Ignored {
		if permanentMatrixError(res.Error) {
			zerolog.Ctx(ctx).Error().Err(res.Error).Str("message_id", string(msgID)).Msg("Matrix rejected the mail permanently, skipping it")
			return nil
		}
		return fmt.Errorf("failed to bridge mail: %w", res.Error)
	}
	if seen && !sender.IsFromMe {
		ec.sendReadReceipt(ctx, key, msgID)
	}
	return nil
}

func (ec *EmailClient) sendReadReceipt(ctx context.Context, key networkid.PortalKey, msgID networkid.MessageID) {
	res := ec.login.QueueRemoteEvent(&simplevent.Receipt{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventReadReceipt,
			PortalKey: key,
			Sender:    ec.selfSender(),
			Timestamp: time.Now(),
		},
		LastTarget: msgID,
	})
	if res.Error != nil {
		zerolog.Ctx(ctx).Warn().Err(res.Error).Msg("Failed to bridge read state")
	}
}

func (ec *EmailClient) handleFlags(ctx context.Context, evt *mailclient.EventFlags) error {
	u, err := ec.main.DB.GetUID(ctx, ec.login.ID, string(evt.Role), evt.UIDValidity, uint32(evt.UID))
	if err != nil || u == nil {
		return err
	}
	seen := hasFlag(evt.Flags, imap.FlagSeen)
	space := string(spaceFor(evt.Role, evt.GmailLabels))
	if evt.Role != mailclient.RoleAll || evt.GmailLabels == nil {
		space = u.Space
	}
	flags := flagStrings(evt.Flags)
	if seen == u.Seen && space == u.Space && slices.Equal(flags, u.Flags) {
		return nil
	}
	becameSeen := seen && !u.Seen
	spaceChanged := space != u.Space && space != ""
	u.Seen = seen
	u.Flags = flags
	if space != "" {
		u.Space = space
	}
	if err := ec.main.DB.PutUID(ctx, u); err != nil {
		return err
	}
	if !becameSeen && !spaceChanged {
		return nil
	}
	msg, err := ec.main.Bridge.DB.Message.GetFirstPartByID(ctx, ec.login.ID, u.MessageID)
	if err != nil || msg == nil {
		return err
	}
	if spaceChanged {
		if err := ec.updateThreadSpaces(ctx, msg.Room); err != nil {
			return err
		}
	}
	if becameSeen {
		copies, err := ec.main.DB.ThreadCopies(ctx, msg.Room)
		if err != nil {
			return err
		}
		for _, c := range copies {
			if !c.Seen {
				return nil
			}
		}
		last, err := ec.main.Bridge.DB.Message.GetLastPartAtOrBeforeTime(ctx, msg.Room, time.Now().Add(24*time.Hour))
		if err == nil && last != nil {
			ec.sendReadReceipt(ctx, msg.Room, last.ID)
		}
	}
	return nil
}

func (ec *EmailClient) handleVanished(ctx context.Context, evt *mailclient.EventVanished) error {
	rooms := map[networkid.PortalKey]bool{}
	for _, uid := range evt.UIDs {
		u, err := ec.main.DB.GetUID(ctx, ec.login.ID, string(evt.Role), evt.UIDValidity, uint32(uid))
		if err != nil {
			return err
		}
		if u == nil {
			continue
		}
		if err := ec.main.DB.DeleteUID(ctx, ec.login.ID, string(evt.Role), evt.UIDValidity, uint32(uid)); err != nil {
			return err
		}
		msg, err := ec.main.Bridge.DB.Message.GetFirstPartByID(ctx, ec.login.ID, u.MessageID)
		if err != nil {
			return err
		}
		if msg != nil {
			rooms[msg.Room] = true
		}
	}
	for key := range rooms {
		if err := ec.updateThreadSpaces(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

func permanentMatrixError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mautrix.MTooLarge) || errors.Is(err, mautrix.MBadJSON) || errors.Is(err, mautrix.MNotJSON) {
		return true
	}
	var httpErr mautrix.HTTPError
	return errors.As(err, &httpErr) && httpErr.IsStatus(http.StatusRequestEntityTooLarge)
}
