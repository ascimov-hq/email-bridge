package connector

import (
	"context"
	"sort"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/ptr"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/mailcat"
	"github.com/ascimov-hq/email/pkg/mailclient"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

var _ bridgev2.BackfillingNetworkAPI = (*EmailClient)(nil)

type stagedCopy struct {
	evt   *mailclient.EventNew
	space mailclient.Role
}

type stagedMail struct {
	msgID    networkid.MessageID
	parsed   *msgconv.Parsed
	provider mailcat.Category
	root     string
	key      networkid.PortalKey
	seen     bool
	copies   []stagedCopy
}

type stagingState struct {
	active bool
	mails  []*stagedMail
	byMsg  map[string]*stagedMail
	byGM   map[uint64]*stagedMail
	held   map[mailclient.Role]mailclient.FolderState
}

func newStagingState(active bool) stagingState {
	return stagingState{
		active: active,
		byMsg:  map[string]*stagedMail{},
		byGM:   map[uint64]*stagedMail{},
		held:   map[mailclient.Role]mailclient.FolderState{},
	}
}

func copyOf(evt *mailclient.EventNew, space mailclient.Role) stagedCopy {
	clone := *evt
	clone.Raw = nil
	return stagedCopy{evt: &clone, space: space}
}

func (ec *EmailClient) stageDuplicate(messageID string, evt *mailclient.EventNew, space mailclient.Role) bool {
	ec.metaLock.Lock()
	defer ec.metaLock.Unlock()
	if !ec.staging.active {
		return false
	}
	var found *stagedMail
	if evt.GmailMsgID != 0 {
		found = ec.staging.byGM[evt.GmailMsgID]
	}
	if found == nil && messageID != "" {
		found = ec.staging.byMsg[messageID]
	}
	if found == nil {
		return false
	}
	found.copies = append(found.copies, copyOf(evt, space))
	found.seen = found.seen || hasFlag(evt.Flags, "\\Seen")
	return true
}

func (ec *EmailClient) stageMail(m *stagedMail, evt *mailclient.EventNew, space mailclient.Role) bool {
	ec.metaLock.Lock()
	defer ec.metaLock.Unlock()
	if !ec.staging.active {
		return false
	}
	m.copies = []stagedCopy{copyOf(evt, space)}
	ec.staging.mails = append(ec.staging.mails, m)
	if m.parsed.MessageID != "" {
		ec.staging.byMsg[m.parsed.MessageID] = m
	}
	if evt.GmailMsgID != 0 {
		ec.staging.byGM[evt.GmailMsgID] = m
	}
	return true
}

func (ec *EmailClient) takeStaged() []*stagedMail {
	ec.metaLock.Lock()
	defer ec.metaLock.Unlock()
	mails := ec.staging.mails
	ec.staging = newStagingState(false)
	return mails
}

func (ec *EmailClient) flushStaged(ctx context.Context) error {
	mails := ec.takeStaged()
	groups := map[networkid.PortalKey][]*stagedMail{}
	var order []networkid.PortalKey
	for _, m := range mails {
		if _, ok := groups[m.key]; !ok {
			order = append(order, m.key)
		}
		groups[m.key] = append(groups[m.key], m)
	}
	zerolog.Ctx(ctx).Info().Int("mails", len(mails)).Int("threads", len(order)).Msg("Delivering first sync as backfill")
	var firstErr error
	for _, key := range order {
		group := groups[key]
		sort.SliceStable(group, func(i, j int) bool { return group[i].parsed.Date.Before(group[j].parsed.Date) })
		if err := ec.flushThread(ctx, key, group); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (ec *EmailClient) flushThread(ctx context.Context, key networkid.PortalKey, group []*stagedMail) error {
	portal, err := ec.main.Bridge.GetExistingPortalByKey(ctx, key)
	if err != nil {
		return err
	}
	if portal == nil || portal.MXID == "" {
		ec.createWithBundle(ctx, key, group)
	}
	for _, m := range group {
		existing, err := ec.main.Bridge.DB.Message.GetFirstPartByID(ctx, ec.login.ID, m.msgID)
		if err != nil {
			return err
		}
		if existing == nil {
			if err := ec.bridgeMail(ctx, key, m.root, m.msgID, m.parsed, m.copies[0].space, m.seen, m.provider); err != nil {
				return err
			}
		}
		for _, c := range m.copies {
			if err := ec.putUID(ctx, c.evt, m.msgID, c.space); err != nil {
				return err
			}
		}
	}
	return ec.updateThreadSpaces(ctx, key)
}

func (ec *EmailClient) createWithBundle(ctx context.Context, key networkid.PortalKey, group []*stagedMail) {
	lead := group[0]
	for _, m := range group {
		if m.parsed.MessageID != "" && m.parsed.MessageID == m.root {
			lead = m
			break
		}
	}
	parsed := make([]*msgconv.Parsed, len(group))
	for i, m := range group {
		parsed[i] = m.parsed
	}
	info := ec.threadInfo(ctx, lead.root, lead.copies[0].space, lead.parsed, parsed)
	info.CanBackfill = true
	res := ec.login.QueueRemoteEvent(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventChatResync,
			PortalKey:    key,
			Sender:       ec.senderFor(lead.parsed.From),
			CreatePortal: true,
			Timestamp:    group[0].parsed.Date,
		},
		ChatInfo:            info,
		BundledBackfillData: group,
	})
	if !res.Success {
		zerolog.Ctx(ctx).Warn().Err(res.Error).Msg("Failed to create thread room with bundled backfill, falling back to live delivery")
	}
}

func (ec *EmailClient) FetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
	group, ok := params.BundledData.([]*stagedMail)
	if !params.Forward || !ok || len(group) == 0 {
		return &bridgev2.FetchMessagesResponse{Forward: params.Forward}, nil
	}
	if params.Count > 0 && len(group) > params.Count {
		group = group[len(group)-params.Count:]
	}
	messages := make([]*bridgev2.BackfillMessage, 0, len(group))
	for _, m := range group {
		sender := ec.senderFor(m.parsed.From)
		intent, ok := params.Portal.GetIntentFor(ctx, sender, ec.login, bridgev2.RemoteEventMessage)
		if !ok {
			continue
		}
		converted, err := ec.convertMail(ctx, params.Portal, intent, m.parsed, m.provider, m.msgID)
		if err != nil {
			return nil, err
		}
		messages = append(messages, &bridgev2.BackfillMessage{
			ConvertedMessage: converted,
			Sender:           sender,
			ID:               m.msgID,
			Timestamp:        m.parsed.Date,
		})
	}
	resp := &bridgev2.FetchMessagesResponse{Messages: messages, Forward: true}
	resp.MarkRead, resp.ReadUpTo = ec.stagedReadState(group)
	return resp, nil
}

func (ec *EmailClient) stagedReadState(group []*stagedMail) (bool, time.Time) {
	firstUnseen := -1
	for i, m := range group {
		if m.seen || (m.parsed.From != nil && ec.self.Matches(m.parsed.From.Address)) {
			continue
		}
		firstUnseen = i
		break
	}
	if firstUnseen < 0 {
		return true, time.Time{}
	}
	if firstUnseen == 0 {
		return false, time.Time{}
	}
	return false, group[firstUnseen].parsed.Date.Add(-time.Nanosecond)
}

func (ec *EmailClient) threadInfo(ctx context.Context, root string, space mailclient.Role, lead *msgconv.Parsed, all []*msgconv.Parsed) *bridgev2.ChatInfo {
	parentID := emailid.FolderPortalID(string(space))
	isRoot := lead.MessageID != "" && lead.MessageID == root
	info := &bridgev2.ChatInfo{
		Members:  ec.threadMembers(all...),
		ParentID: &parentID,
		JoinRule: ec.threadJoinRule(ctx),
		ExtraUpdates: func(ctx context.Context, portal *bridgev2.Portal) bool {
			m := portal.Metadata.(*PortalMetadata)
			m.RootMessageID = root
			if isRoot || m.Subject == "" {
				m.Subject = lead.Subject
			}
			m.HasRoot = m.HasRoot || isRoot
			return true
		},
	}
	if lead.Subject != "" {
		info.Name = ptr.Ptr(lead.Subject)
	}
	return info
}
