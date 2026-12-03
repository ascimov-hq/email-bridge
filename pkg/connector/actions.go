package connector

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/ascimov-hq/email/pkg/connector/emaildb"
	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/goimap"
	"github.com/ascimov-hq/email/pkg/mailclient"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

type ThreadAction string

const (
	ActionArchive ThreadAction = "archive"
	ActionInbox   ThreadAction = "inbox"
	ActionJunk    ThreadAction = "junk"
	ActionNotJunk ThreadAction = "notjunk"
	ActionBin     ThreadAction = "bin"
)

var (
	ErrAccountOffline = errors.New("the email account isn't connected right now, try again in a moment")
	ErrNothingToMove  = errors.New("nothing in this thread can be moved there")
	ErrNotInBin       = errors.New("only threads in Bin can be deleted forever; use `$cmdprefix bin` first")
)

type moveStep struct {
	from  mailclient.Role
	to    mailclient.Role
	copy  bool
	space mailclient.Role
}

func (ec *EmailClient) planMove(action ThreadAction, copies []*emaildb.UID) ([]moveStep, mailclient.Role) {
	gmail := ec.account.IsGmail()
	folders := map[mailclient.Role]bool{}
	spaces := map[mailclient.Role]bool{}
	for _, c := range copies {
		folders[mailclient.Role(c.Folder)] = true
		spaces[mailclient.Role(c.Space)] = true
	}
	var steps []moveStep
	add := func(from, to mailclient.Role, copy bool, space mailclient.Role) {
		if folders[from] && from != to {
			steps = append(steps, moveStep{from: from, to: to, copy: copy, space: space})
		}
	}
	switch action {
	case ActionArchive:
		if gmail {
			add(mailclient.RoleInbox, mailclient.RoleAll, false, mailclient.RoleArchive)
		} else {
			add(mailclient.RoleInbox, mailclient.RoleArchive, false, mailclient.RoleArchive)
		}
		return steps, mailclient.RoleArchive
	case ActionInbox:
		if gmail && spaces[mailclient.RoleArchive] {
			add(mailclient.RoleAll, mailclient.RoleInbox, true, mailclient.RoleInbox)
		}
		for _, r := range []mailclient.Role{mailclient.RoleArchive, mailclient.RoleBin, mailclient.RoleJunk} {
			add(r, mailclient.RoleInbox, false, mailclient.RoleInbox)
		}
		return steps, mailclient.RoleInbox
	case ActionJunk:
		for _, r := range []mailclient.Role{mailclient.RoleInbox, mailclient.RoleArchive, mailclient.RoleAll} {
			add(r, mailclient.RoleJunk, false, mailclient.RoleJunk)
		}
		return steps, mailclient.RoleJunk
	case ActionNotJunk:
		add(mailclient.RoleJunk, mailclient.RoleInbox, false, mailclient.RoleInbox)
		return steps, mailclient.RoleInbox
	case ActionBin:
		for _, r := range []mailclient.Role{mailclient.RoleInbox, mailclient.RoleArchive, mailclient.RoleSent, mailclient.RoleJunk, mailclient.RoleAll} {
			if gmail && r == mailclient.RoleInbox && folders[mailclient.RoleAll] {
				continue
			}
			add(r, mailclient.RoleBin, false, mailclient.RoleBin)
		}
		return steps, mailclient.RoleBin
	}
	return nil, ""
}

func (ec *EmailClient) MoveThread(ctx context.Context, key networkid.PortalKey, action ThreadAction) error {
	if ec.account == nil {
		return ErrAccountOffline
	}
	copies, err := ec.main.DB.ThreadCopies(ctx, key)
	if err != nil {
		return err
	}
	steps, target := ec.planMove(action, copies)
	if len(steps) == 0 {
		return ErrNothingToMove
	}
	for _, step := range steps {
		if ec.account.Folders[step.to] == nil {
			return fmt.Errorf("this account has no %s folder", spaceNames[step.space])
		}
		var group []*emaildb.UID
		var uids []imap.UID
		for _, c := range copies {
			if mailclient.Role(c.Folder) == step.from {
				group = append(group, c)
				uids = append(uids, imap.UID(c.UID))
			}
		}
		var moved []mailclient.Moved
		if step.copy {
			moved, err = ec.account.Copy(ctx, step.from, uids, step.to)
		} else {
			moved, err = ec.account.Move(ctx, step.from, uids, step.to)
		}
		if err != nil {
			return fmt.Errorf("failed to move mail: %w", err)
		}
		dest := map[imap.UID]mailclient.Moved{}
		for _, m := range moved {
			dest[m.Source] = m
		}
		for _, c := range group {
			if !step.copy {
				if err := ec.main.DB.DeleteUID(ctx, ec.login.ID, c.Folder, c.UIDValidity, c.UID); err != nil {
					return err
				}
			}
			if m, ok := dest[imap.UID(c.UID)]; ok && step.to != mailclient.RoleAll {
				row := *c
				row.Folder = string(step.to)
				row.UIDValidity = m.UIDValidity
				row.UID = uint32(m.Dest)
				row.Space = string(step.space)
				if err := ec.main.DB.PutUID(ctx, &row); err != nil {
					return err
				}
			}
		}
	}
	if ec.account.IsGmail() {
		for _, c := range copies {
			if mailclient.Role(c.Folder) == mailclient.RoleAll && c.Space != string(target) && c.Space != string(mailclient.RoleSent) {
				c.Space = string(target)
				if err := ec.main.DB.PutUID(ctx, c); err != nil {
					return err
				}
			}
		}
	}
	return ec.updateThreadSpaces(ctx, key)
}

func (ec *EmailClient) threadSpace(ctx context.Context, key networkid.PortalKey) (mailclient.Role, []*emaildb.UID, error) {
	copies, err := ec.main.DB.ThreadCopies(ctx, key)
	if err != nil {
		return "", nil, err
	}
	var roles []mailclient.Role
	for _, c := range copies {
		roles = append(roles, mailclient.Role(c.Space))
	}
	return primarySpace(roles), copies, nil
}

func (ec *EmailClient) DeleteThreadForever(ctx context.Context, portal *bridgev2.Portal) error {
	if ec.account == nil {
		return ErrAccountOffline
	}
	copies, err := ec.main.DB.ThreadCopies(ctx, portal.PortalKey)
	if err != nil {
		return err
	}
	if len(copies) == 0 {
		return ErrNotInBin
	}
	byFolder := map[mailclient.Role][]imap.UID{}
	for _, c := range copies {
		if c.Space != string(mailclient.RoleBin) {
			return ErrNotInBin
		}
		byFolder[mailclient.Role(c.Folder)] = append(byFolder[mailclient.Role(c.Folder)], imap.UID(c.UID))
	}
	for role, uids := range byFolder {
		if err := ec.account.Expunge(ctx, role, uids); err != nil {
			return fmt.Errorf("failed to delete mail: %w", err)
		}
	}
	for _, c := range copies {
		if err := ec.main.DB.DeleteUID(ctx, ec.login.ID, c.Folder, c.UIDValidity, c.UID); err != nil {
			return err
		}
	}
	if portal.MXID != "" {
		if err := ec.main.Bridge.Bot.DeleteRoom(ctx, portal.MXID, false); err != nil {
			zerolog.Ctx(ctx).Err(err).Msg("Failed to delete thread room")
		}
	}
	return portal.Delete(ctx)
}

func (ec *EmailClient) MarkThreadRead(ctx context.Context, key networkid.PortalKey) error {
	if ec.account == nil {
		return ErrAccountOffline
	}
	copies, err := ec.main.DB.ThreadCopies(ctx, key)
	if err != nil {
		return err
	}
	byFolder := map[mailclient.Role][]imap.UID{}
	for _, c := range copies {
		if !c.Seen {
			byFolder[mailclient.Role(c.Folder)] = append(byFolder[mailclient.Role(c.Folder)], imap.UID(c.UID))
		}
	}
	for role, uids := range byFolder {
		if err := ec.account.SetSeen(ctx, role, uids, true); err != nil {
			return err
		}
	}
	for _, c := range copies {
		if !c.Seen {
			c.Seen = true
			if err := ec.main.DB.PutUID(ctx, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func (ec *EmailClient) MarkThreadUnread(ctx context.Context, key networkid.PortalKey) error {
	if ec.account == nil {
		return ErrAccountOffline
	}
	copies, err := ec.main.DB.ThreadCopies(ctx, key)
	if err != nil {
		return err
	}
	byFolder := map[mailclient.Role][]imap.UID{}
	for _, c := range copies {
		if c.Seen {
			byFolder[mailclient.Role(c.Folder)] = append(byFolder[mailclient.Role(c.Folder)], imap.UID(c.UID))
		}
	}
	for role, uids := range byFolder {
		if err := ec.account.SetSeen(ctx, role, uids, false); err != nil {
			return err
		}
	}
	for _, c := range copies {
		if c.Seen {
			c.Seen = false
			if err := ec.main.DB.PutUID(ctx, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func (ec *EmailClient) threadMails(ctx context.Context, key networkid.PortalKey) ([]*database.Message, error) {
	msgs, err := ec.main.Bridge.DB.Message.GetMessagesBetweenTimeQuery(ctx, key, time.Unix(0, 0), time.Now().Add(100*365*24*time.Hour))
	if err != nil {
		return nil, err
	}
	out := msgs[:0]
	for _, m := range msgs {
		if meta, ok := m.Metadata.(*MessageMetadata); ok && m.PartID == "" && (meta.MessageID != "" || meta.From != nil) {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp.Before(out[j].Timestamp) })
	return out, nil
}

func (ec *EmailClient) latestMail(ctx context.Context, key networkid.PortalKey) (*database.Message, error) {
	mails, err := ec.threadMails(ctx, key)
	if err != nil || len(mails) == 0 {
		return nil, err
	}
	return mails[len(mails)-1], nil
}

func (ec *EmailClient) displayAddress(a msgconv.Address) string {
	if ec.self.Matches(a.Address) {
		return "you"
	}
	if a.Name != "" {
		return fmt.Sprintf("%s <%s>", a.Name, a.Address)
	}
	return a.Address
}

func (ec *EmailClient) displayList(list []msgconv.Address) string {
	parts := make([]string, len(list))
	for i, a := range list {
		parts[i] = ec.displayAddress(a)
	}
	return strings.Join(parts, ", ")
}

func (ec *EmailClient) FormatInfo(subject string, mails []*database.Message) string {
	var sb strings.Builder
	if subject != "" {
		fmt.Fprintf(&sb, "**%s**\n\n", subject)
	}
	for i, m := range mails {
		meta := m.Metadata.(*MessageMetadata)
		from := "unknown sender"
		if meta.From != nil {
			from = ec.displayAddress(*meta.From)
		}
		date := m.Timestamp
		if !meta.Date.IsZero() {
			date = meta.Date
		}
		fmt.Fprintf(&sb, "%d. %s · %s  \n", i+1, from, date.Local().Format("2 Jan 2006 15:04"))
		if len(meta.To) > 0 {
			fmt.Fprintf(&sb, "   To: %s  \n", ec.displayList(meta.To))
		}
		if len(meta.Cc) > 0 {
			fmt.Fprintf(&sb, "   Cc: %s  \n", ec.displayList(meta.Cc))
		}
		if meta.Subject != "" && meta.Subject != subject {
			fmt.Fprintf(&sb, "   Subject: %s  \n", meta.Subject)
		}
	}
	return strings.TrimSpace(sb.String())
}

type deliveryResult struct {
	sentValidity uint32
	sentUID      imap.UID
}

func (ec *EmailClient) deliver(ctx context.Context, out *msgconv.Outgoing) (*deliveryResult, error) {
	if ec.account == nil {
		return nil, ErrAccountOffline
	}
	creds := ec.meta().Credentials
	wire, sentCopy, err := out.Build()
	if err != nil {
		return nil, fmt.Errorf("failed to build mail: %w", err)
	}
	rcpts := out.Recipients()
	if len(rcpts) == 0 {
		return nil, errors.New("the mail has no recipients")
	}
	if err := mailclient.SendWithRetry(ctx, &creds, out.From.Address, rcpts, wire, sendRetries); err != nil {
		return nil, err
	}
	res := &deliveryResult{}
	if !ec.account.Provider.SavesSent && ec.account.Folders[mailclient.RoleSent] != nil {
		appendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		res.sentValidity, res.sentUID, err = ec.account.Append(appendCtx, mailclient.RoleSent, sentCopy, []imap.Flag{imap.FlagSeen}, out.Date)
		if err != nil {
			zerolog.Ctx(ctx).Err(err).Msg("Failed to save sent mail to the Sent folder")
		}
	}
	return res, nil
}

func (ec *EmailClient) recordSent(ctx context.Context, msgID networkid.MessageID, res *deliveryResult) error {
	if res == nil || res.sentUID == 0 {
		return nil
	}
	return ec.main.DB.PutUID(ctx, &emaildb.UID{
		LoginID:     ec.login.ID,
		Folder:      string(mailclient.RoleSent),
		UIDValidity: res.sentValidity,
		UID:         uint32(res.sentUID),
		MessageID:   msgID,
		Space:       string(mailclient.RoleSent),
		Seen:        true,
		Flags:       []string{string(imap.FlagSeen)},
	})
}

func (ec *EmailClient) newOutgoing() *msgconv.Outgoing {
	_, domain := emailid.SplitAddress(ec.self.Address())
	return &msgconv.Outgoing{
		MessageID: msgconv.NewMessageID(domain),
		From:      msgconv.Address{Address: ec.self.Address()},
		Date:      time.Now().Truncate(time.Second),
	}
}

func outgoingToParsed(out *msgconv.Outgoing) *msgconv.Parsed {
	p := &msgconv.Parsed{
		MessageID:   out.MessageID,
		Subject:     out.Subject,
		HasSubject:  true,
		From:        &out.From,
		To:          out.To,
		Cc:          out.Cc,
		Bcc:         out.Bcc,
		Date:        out.Date,
		HasDate:     true,
		References:  out.References,
		Text:        out.Text,
		HTML:        out.HTML,
		Attachments: out.Attachments,
	}
	if out.InReplyTo != "" {
		p.InReplyTo = []string{out.InReplyTo}
	}
	return p
}

func (ec *EmailClient) SendAndPost(ctx context.Context, out *msgconv.Outgoing) (*bridgev2.Portal, error) {
	res, err := ec.deliver(ctx, out)
	if err != nil {
		return nil, err
	}
	p := outgoingToParsed(out)
	root := p.RootMessageID()
	key := emailid.ThreadPortalKey(ec.login.ID, root)
	msgID := emailid.MakeMessageID(ec.login.ID, out.MessageID)
	if err := ec.bridgeMail(ctx, key, root, msgID, p, mailclient.RoleSent, true, ""); err != nil {
		return nil, fmt.Errorf("the mail was sent, but bridging it failed: %w", err)
	}
	if err := ec.recordSent(ctx, msgID, res); err != nil {
		return nil, err
	}
	if err := ec.updateThreadSpaces(ctx, key); err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to update thread spaces after sending")
	}
	return ec.main.Bridge.GetExistingPortalByKey(ctx, key)
}

func (ec *EmailClient) ReplyDefaults(ctx context.Context, key networkid.PortalKey, parentID networkid.MessageID) (*msgconv.Outgoing, error) {
	var parent *database.Message
	var err error
	if parentID != "" {
		parent, err = ec.main.Bridge.DB.Message.GetFirstPartByID(ctx, ec.login.ID, parentID)
	} else {
		parent, err = ec.latestMail(ctx, key)
	}
	if err != nil {
		return nil, err
	}
	if parent == nil {
		return nil, errors.New("this thread has no mail to reply to")
	}
	meta, _ := parent.Metadata.(*MessageMetadata)
	if meta == nil {
		meta = &MessageMetadata{}
	}
	out := ec.newOutgoing()
	out.To, out.Cc = msgconv.ReplyAll(&msgconv.Parsed{From: meta.From, ReplyTo: meta.ReplyTo, To: meta.To, Cc: meta.Cc}, ec.self)
	subject := meta.Subject
	if subject == "" {
		if portal, err := ec.main.Bridge.GetExistingPortalByKey(ctx, key); err == nil && portal != nil {
			subject = portal.Metadata.(*PortalMetadata).Subject
		}
	}
	out.Subject = msgconv.ReplySubject(subject)
	out.InReplyTo = meta.MessageID
	out.References = append([]string{}, meta.References...)
	if meta.MessageID != "" && !slices.Contains(out.References, meta.MessageID) {
		out.References = append(out.References, meta.MessageID)
	}
	return out, nil
}

func (ec *EmailClient) BuildForward(ctx context.Context, target *database.Message, to []msgconv.Address) (*msgconv.Outgoing, error) {
	if ec.account == nil {
		return nil, ErrAccountOffline
	}
	copies, err := ec.main.DB.CopiesOf(ctx, ec.login.ID, target.ID)
	if err != nil {
		return nil, err
	}
	var raw []byte
	for _, c := range copies {
		raw, err = ec.account.FetchRaw(ctx, mailclient.Role(c.Folder), imap.UID(c.UID))
		if err == nil && len(raw) > 0 {
			break
		}
	}
	if len(raw) == 0 {
		return nil, errors.New("couldn't load that mail from the server")
	}
	orig, err := msgconv.Parse(raw)
	if orig == nil {
		return nil, fmt.Errorf("couldn't read that mail: %w", err)
	}
	header := fmt.Sprintf("---------- Forwarded message ----------\nFrom: %s\nDate: %s\nSubject: %s\nTo: %s\n",
		msgconv.FormatAddresses(addrList(orig.From)), orig.Date.Format(time.RFC1123Z), orig.Subject, msgconv.FormatAddresses(orig.To))
	if len(orig.Cc) > 0 {
		header += "Cc: " + msgconv.FormatAddresses(orig.Cc) + "\n"
	}
	out := ec.newOutgoing()
	out.To = to
	out.Subject = msgconv.ForwardSubject(orig.Subject)
	out.Text = header + "\n" + orig.Text
	if orig.HTML != "" {
		out.HTML = "<div>" + strings.ReplaceAll(htmlEscape(header), "\n", "<br>") + "</div><br>" + orig.HTML
	}
	out.Attachments = orig.Attachments
	return out, nil
}

func addrList(a *msgconv.Address) []msgconv.Address {
	if a == nil {
		return nil
	}
	return []msgconv.Address{*a}
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}
