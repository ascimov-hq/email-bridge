package connector

import (
	"context"
	"slices"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/mailclient"
)

var spaceRoles = []mailclient.Role{
	mailclient.RoleInbox,
	mailclient.RoleSent,
	mailclient.RoleArchive,
	mailclient.RoleJunk,
	mailclient.RoleBin,
}

var spaceNames = map[mailclient.Role]string{
	mailclient.RoleInbox:   "Inbox",
	mailclient.RoleSent:    "Sent",
	mailclient.RoleArchive: "Archive",
	mailclient.RoleJunk:    "Junk",
	mailclient.RoleBin:     "Bin",
}

func (ec *EmailClient) selfSender() bridgev2.EventSender {
	return bridgev2.EventSender{
		IsFromMe:    true,
		SenderLogin: ec.login.ID,
		Sender:      networkid.UserID(ec.self.Address()),
	}
}

func (ec *EmailClient) selfMember() bridgev2.ChatMember {
	return bridgev2.ChatMember{EventSender: ec.selfSender(), Membership: event.MembershipJoin}
}

func (ec *EmailClient) hasSpace(role mailclient.Role) bool {
	if role == mailclient.RoleArchive && ec.account != nil && ec.account.Folders[mailclient.RoleAll] != nil {
		return true
	}
	return ec.account != nil && ec.account.Folders[role] != nil
}

func (ec *EmailClient) folderChatInfo(role mailclient.Role) *bridgev2.ChatInfo {
	name := spaceNames[role]
	return &bridgev2.ChatInfo{
		Name: &name,
		Type: ptr.Ptr(database.RoomTypeSpace),
		Members: &bridgev2.ChatMemberList{
			IsFull:    true,
			MemberMap: bridgev2.ChatMemberMap{}.Set(ec.selfMember()),
		},
		ExtraUpdates: func(ctx context.Context, portal *bridgev2.Portal) bool {
			meta := portal.Metadata.(*PortalMetadata)
			if meta.Folder == role {
				return false
			}
			meta.Folder = role
			return true
		},
	}
}

func (ec *EmailClient) ensureFolderSpaces(ctx context.Context) error {
	for _, role := range spaceRoles {
		if !ec.hasSpace(role) {
			continue
		}
		portal, err := ec.main.Bridge.GetPortalByKey(ctx, emailid.FolderPortalKey(ec.login.ID, string(role)))
		if err != nil {
			return err
		}
		if portal.MXID != "" {
			continue
		}
		if err := portal.CreateMatrixRoom(ctx, ec.login, ec.folderChatInfo(role)); err != nil {
			return err
		}
	}
	return nil
}

func (ec *EmailClient) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	if role, ok := emailid.ParseFolderPortalID(portal.ID); ok {
		return ec.folderChatInfo(mailclient.Role(role)), nil
	}
	meta := portal.Metadata.(*PortalMetadata)
	info := &bridgev2.ChatInfo{
		Members: &bridgev2.ChatMemberList{MemberMap: bridgev2.ChatMemberMap{}.Set(ec.selfMember())},
	}
	if meta.Subject != "" {
		info.Name = ptr.Ptr(meta.Subject)
	}
	return info, nil
}

func primarySpace(roles []mailclient.Role) mailclient.Role {
	for _, r := range spaceRoles {
		if slices.Contains(roles, r) {
			return r
		}
	}
	return ""
}

func (ec *EmailClient) updateThreadSpaces(ctx context.Context, key networkid.PortalKey) error {
	portal, err := ec.main.Bridge.GetExistingPortalByKey(ctx, key)
	if err != nil || portal == nil {
		return err
	}
	copies, err := ec.main.DB.ThreadCopies(ctx, key)
	if err != nil {
		return err
	}
	var roles []mailclient.Role
	for _, c := range copies {
		r := mailclient.Role(c.Space)
		if r != "" && !slices.Contains(roles, r) {
			roles = append(roles, r)
		}
	}
	primary := primarySpace(roles)
	if primary == "" {
		return nil
	}
	parentID := emailid.FolderPortalID(string(primary))
	if portal.ParentKey.ID != parentID {
		oldParent := portal.ParentKey
		res := ec.login.QueueRemoteEvent(&simplevent.ChatInfoChange{
			EventMeta: simplevent.EventMeta{
				Type:      bridgev2.RemoteEventChatInfoChange,
				PortalKey: key,
				Sender:    ec.selfSender(),
				Timestamp: time.Now(),
			},
			ChatInfoChange: &bridgev2.ChatInfoChange{ChatInfo: &bridgev2.ChatInfo{ParentID: &parentID}},
		})
		if res.Error != nil {
			return res.Error
		}
		ec.moveSpaceParent(ctx, portal, oldParent, emailid.FolderPortalKey(ec.login.ID, string(primary)))
	}
	var extras []mailclient.Role
	for _, r := range roles {
		if r != primary && slices.Contains(spaceRoles, r) {
			extras = append(extras, r)
		}
	}
	meta := portal.Metadata.(*PortalMetadata)
	slices.Sort(extras)
	if slices.Equal(extras, meta.Spaces) || portal.MXID == "" {
		return nil
	}
	for _, r := range meta.Spaces {
		if !slices.Contains(extras, r) {
			ec.setSpaceChild(ctx, r, portal, false)
		}
	}
	for _, r := range extras {
		if !slices.Contains(meta.Spaces, r) {
			ec.setSpaceChild(ctx, r, portal, true)
		}
	}
	meta.Spaces = extras
	return portal.Save(ctx)
}

func (ec *EmailClient) moveSpaceParent(ctx context.Context, portal *bridgev2.Portal, oldKey, newKey networkid.PortalKey) {
	if portal.MXID == "" {
		return
	}
	send := func(key networkid.PortalKey, content *event.SpaceParentEventContent) {
		if key.ID == "" {
			return
		}
		space, err := ec.main.Bridge.GetExistingPortalByKey(ctx, key)
		if err != nil || space == nil || space.MXID == "" {
			return
		}
		_, err = ec.main.Bridge.Bot.SendState(ctx, portal.MXID, event.StateSpaceParent, space.MXID.String(), &event.Content{Parsed: content}, time.Now())
		if err != nil {
			zerolog.Ctx(ctx).Err(err).Stringer("space_mxid", space.MXID).Msg("Failed to update space parent")
		}
	}
	send(oldKey, &event.SpaceParentEventContent{})
	send(newKey, &event.SpaceParentEventContent{Via: []string{ec.main.Bridge.Matrix.ServerName()}, Canonical: true})
}

func (ec *EmailClient) setSpaceChild(ctx context.Context, role mailclient.Role, portal *bridgev2.Portal, add bool) {
	space, err := ec.main.Bridge.GetExistingPortalByKey(ctx, emailid.FolderPortalKey(ec.login.ID, string(role)))
	if err != nil || space == nil || space.MXID == "" {
		return
	}
	content := &event.SpaceChildEventContent{}
	if add {
		content.Via = []string{ec.main.Bridge.Matrix.ServerName()}
	}
	_, err = ec.main.Bridge.Bot.SendState(ctx, space.MXID, event.StateSpaceChild, portal.MXID.String(), &event.Content{Parsed: content}, time.Now())
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Str("space_role", string(role)).Msg("Failed to update space child")
	}
}

func (ec *EmailClient) GetCapabilities(ctx context.Context, portal *bridgev2.Portal) *event.RoomFeatures {
	if _, ok := emailid.ParseFolderPortalID(portal.ID); ok {
		return &event.RoomFeatures{ID: "com.intbox.email.capabilities.space.2026_11_18"}
	}
	return &event.RoomFeatures{
		ID: "com.intbox.email.capabilities.2026_11_18",
		Formatting: event.FormattingFeatureMap{
			event.FmtBold:          event.CapLevelFullySupported,
			event.FmtItalic:        event.CapLevelFullySupported,
			event.FmtUnderline:     event.CapLevelFullySupported,
			event.FmtStrikethrough: event.CapLevelFullySupported,
			event.FmtInlineLink:    event.CapLevelFullySupported,
			event.FmtBlockquote:    event.CapLevelFullySupported,
			event.FmtUnorderedList: event.CapLevelFullySupported,
			event.FmtOrderedList:   event.CapLevelFullySupported,
		},
		File:          emailFileCaps(),
		MaxTextLength: 1 << 20,
		Reply:         event.CapLevelFullySupported,
		Edit:          event.CapLevelPartialSupport,
		Delete:        event.CapLevelRejected,
		Reaction:      event.CapLevelRejected,
		ReadReceipts:  true,
	}
}

func emailFileCaps() event.FileFeatureMap {
	feature := func() *event.FileFeatures {
		return &event.FileFeatures{
			MimeTypes: map[string]event.CapabilitySupportLevel{"*/*": event.CapLevelFullySupported},
			Caption:   event.CapLevelFullySupported,
			MaxSize:   maxAttachmentSize,
		}
	}
	return event.FileFeatureMap{
		event.MsgImage:      feature(),
		event.MsgVideo:      feature(),
		event.MsgAudio:      feature(),
		event.MsgFile:       feature(),
		event.CapMsgVoice:   feature(),
		event.CapMsgGIF:     feature(),
		event.CapMsgSticker: feature(),
	}
}
