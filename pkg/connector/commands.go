package connector

import (
	"context"
	"errors"
	"strings"
	"time"

	"maunium.net/go/mautrix/bridgev2/commands"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/id"

	"github.com/ascimov-hq/email/pkg/emailid"

	"github.com/ascimov-hq/email/pkg/mailclient"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

var HelpSectionEmail = commands.HelpSection{Name: "Email", Order: 25}

const composeUsage = "To compose a mail, send it as one message (Shift+Enter for new lines):\n\n" +
	"```\n$cmdprefix compose\nTo: alice@example.com, Bob <bob@example.net>\nCc: carol@example.org\nSubject: Lunch on Friday\n\nYour message here.\n```\n\n" +
	"`To`, `Cc` and `Bcc` take comma-separated addresses; at least one recipient is needed for a new mail. " +
	"`Subject` and `From` (to pick an account) are optional. In a thread room the headers are optional too: " +
	"recipients default to reply-all, and any header you give overrides that.\n\n" +
	"After the preview, upload files to attach them, then `$cmdprefix confirm` to send or `$cmdprefix cancel` to drop it. " +
	"Any other message in between drops the draft."

func (ec *EmailConnector) registerCommands() {
	proc, ok := ec.Bridge.Commands.(*commands.Processor)
	if !ok {
		return
	}
	move := func(name string, action ThreadAction, desc string) *commands.FullHandler {
		return &commands.FullHandler{
			Func:           ec.moveCommand(action),
			Name:           name,
			Help:           commands.HelpMeta{Section: HelpSectionEmail, Description: desc},
			RequiresPortal: true,
			RequiresLogin:  true,
		}
	}
	proc.AddHandlers(
		&commands.FullHandler{
			Func:          ec.fnCompose,
			Name:          "compose",
			Help:          commands.HelpMeta{Section: HelpSectionEmail, Description: "Write a new mail, or a reply when used in a thread room.", Args: "<draft>"},
			RequiresLogin: true,
		},
		&commands.FullHandler{
			Func:          ec.fnConfirm,
			Name:          "confirm",
			Help:          commands.HelpMeta{Section: HelpSectionEmail, Description: "Send the draft right above, or confirm a permanent delete."},
			RequiresLogin: true,
		},
		&commands.FullHandler{
			Func: ec.fnCancel,
			Name: "cancel",
			Help: commands.HelpMeta{Section: commands.HelpSectionGeneral, Description: "Cancel an ongoing login, draft or permanent delete."},
		},
		move("archive", ActionArchive, "Move this thread to Archive."),
		move("inbox", ActionInbox, "Move this thread back to Inbox."),
		move("junk", ActionJunk, "Move this thread to Junk."),
		move("notjunk", ActionNotJunk, "Move this thread from Junk back to Inbox."),
		move("bin", ActionBin, "Move this thread to Bin."),
		&commands.FullHandler{
			Func:           ec.fnDeleteForever,
			Name:           "delete-forever",
			Help:           commands.HelpMeta{Section: HelpSectionEmail, Description: "Permanently delete this thread's mail. Only for threads in Bin; asks for confirmation."},
			RequiresPortal: true,
			RequiresLogin:  true,
		},
		&commands.FullHandler{
			Func:           ec.fnRead,
			Name:           "read",
			Help:           commands.HelpMeta{Section: HelpSectionEmail, Description: "Mark every mail in this thread as read."},
			RequiresPortal: true,
			RequiresLogin:  true,
		},
		&commands.FullHandler{
			Func:           ec.fnInfo,
			Name:           "info",
			Help:           commands.HelpMeta{Section: HelpSectionEmail, Description: "Show From, To, Cc and Date of this thread's mails (or of the mail you reply to)."},
			RequiresPortal: true,
			RequiresLogin:  true,
		},
		&commands.FullHandler{
			Func:           ec.fnForward,
			Name:           "forward",
			Help:           commands.HelpMeta{Section: HelpSectionEmail, Description: "Forward the mail you reply to, with its attachments.", Args: "<addresses>"},
			RequiresPortal: true,
			RequiresLogin:  true,
		},
	)
}

func (ec *EmailConnector) installCommandWrapper() {
	if _, already := ec.Bridge.Commands.(*commandWrapper); already {
		return
	}
	ec.Bridge.Commands = &commandWrapper{inner: ec.Bridge.Commands, ec: ec}
}

func (ec *EmailConnector) threadClient(ce *commands.Event) (*EmailClient, bool) {
	client, err := ec.resolveThread(ce.User, ce.Portal)
	if err != nil {
		ce.Reply("%s.", capitalize(err.Error()))
		return nil, false
	}
	return client, true
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (ec *EmailConnector) isManagementRoom(ce *commands.Event) bool {
	return ce.RoomID == ce.User.ManagementRoom
}

func (ec *EmailConnector) usage(ce *commands.Event, problems ...string) {
	msg := composeUsage
	if len(problems) > 0 {
		msg += "\n\n" + strings.Join(problems, "\n")
	}
	ce.Reply(msg)
}

func (ec *EmailConnector) recordDraftEvent(ce *commands.Event) {
	if ce.Portal == nil {
		return
	}
	if _, isFolder := emailid.ParseFolderPortalID(ce.Portal.ID); isFolder {
		return
	}
	existing, err := ec.Bridge.DB.Message.GetPartByMXID(ce.Ctx, ce.EventID)
	if err != nil || existing != nil {
		return
	}
	err = ec.Bridge.DB.Message.Insert(ce.Ctx, &database.Message{
		ID:         networkid.MessageID("draft:" + string(ce.EventID)),
		MXID:       ce.EventID,
		Room:       ce.Portal.PortalKey,
		SenderMXID: ce.User.MXID,
		Timestamp:  time.Now(),
		Metadata:   &MessageMetadata{},
	})
	if err != nil {
		ce.Log.Warn().Err(err).Msg("Failed to record compose event")
	}
}

func (ec *EmailConnector) markDraftSent(ce *commands.Event, composeEvent id.EventID) {
	if ce.Portal == nil {
		return
	}
	row, err := ec.Bridge.DB.Message.GetPartByMXID(ce.Ctx, composeEvent)
	if err != nil || row == nil {
		return
	}
	meta, ok := row.Metadata.(*MessageMetadata)
	if !ok {
		meta = &MessageMetadata{}
		row.Metadata = meta
	}
	meta.DraftSent = true
	if err := ec.Bridge.DB.Message.Update(ce.Ctx, row); err != nil {
		ce.Log.Warn().Err(err).Msg("Failed to mark draft as sent")
	}
}

func (ec *EmailConnector) fnCompose(ce *commands.Event) {
	ec.recordDraftEvent(ce)
	state, problems, err := ec.prepareDraft(ce.Ctx, ce.User, ce.Portal, trimCommandWord(ce.RawArgs, "compose"), ce.ReplyTo)
	switch {
	case err != nil:
		ce.Reply("%s", capitalize(err.Error()))
	case problems != nil:
		ec.usage(ce, problems...)
	default:
		ce.Reply("%s", ec.draftSummary(state, 0, false))
	}
}

func (ec *EmailConnector) fnConfirm(ce *commands.Event) {
	open, err := ec.findOpenCommand(ce.Ctx, ce.RoomID, ce.EventID, ce.User.MXID, false, ec.isManagementRoom(ce))
	if err != nil {
		ce.Reply("Couldn't read the room history: %v", err)
		return
	}
	if open == nil {
		ce.Reply("Nothing to confirm. `$cmdprefix confirm` has to come right after a `compose` (and its files) or a `delete-forever`.")
		return
	}
	switch open.kind {
	case openCompose:
		state, problems, err := ec.prepareDraft(ce.Ctx, ce.User, ce.Portal, open.text, open.replyTo)
		if err != nil {
			ce.Reply("%s", capitalize(err.Error()))
			return
		}
		if problems != nil {
			ec.usage(ce, problems...)
			return
		}
		for _, m := range open.media {
			att, err := state.client.downloadAttachment(ce.Ctx, m)
			if err != nil {
				ce.Reply("Couldn't load the attachment %s: %v", mediaName(m), err)
				return
			}
			state.out.Attachments = append(state.out.Attachments, *att)
		}
		portal, err := state.client.SendAndPost(ce.Ctx, state.out)
		if err != nil {
			ce.Reply("Couldn't send the mail: %v", err)
			return
		}
		ec.markDraftSent(ce, open.eventID)
		if !state.inThread && portal != nil && portal.MXID != "" {
			ce.Reply("Sent. The thread is at https://matrix.to/#/%s", portal.MXID)
		} else {
			ce.Reply("Sent.")
		}
	case openDeleteForever:
		client, ok := ec.threadClient(ce)
		if !ok {
			return
		}
		if msg := ec.binCheck(ce, client); msg != "" {
			ce.Reply("%s", msg)
			return
		}
		ce.Reply("Deleting this thread's mail permanently.")
		if err := client.DeleteThreadForever(ce.Ctx, ce.Portal); err != nil {
			ce.Reply("Couldn't delete the mail: %v", err)
		}
	}
}

func (ec *EmailConnector) fnCancel(ce *commands.Event) {
	if commandStateOpen(ce.User) {
		commands.CommandCancel.Func(ce)
		return
	}
	open, err := ec.findOpenCommand(ce.Ctx, ce.RoomID, ce.EventID, ce.User.MXID, false, ec.isManagementRoom(ce))
	switch {
	case err != nil || open == nil:
		ce.Reply("Nothing to cancel.")
	case open.kind == openCompose:
		ce.Reply("Draft dropped.")
	default:
		ce.Reply("Permanent delete cancelled. The mail stays in Bin.")
	}
}

func (ec *EmailConnector) moveCommand(action ThreadAction) func(*commands.Event) {
	return func(ce *commands.Event) {
		client, ok := ec.threadClient(ce)
		if !ok {
			return
		}
		err := client.MoveThread(ce.Ctx, ce.Portal.PortalKey, action)
		switch {
		case errors.Is(err, ErrNothingToMove):
			ce.Reply("Nothing in this thread can be moved there.")
		case err != nil:
			ce.Reply("Couldn't move the thread: %v", err)
		default:
			ce.Reply("Moved to %s.", spaceNames[moveTarget(action)])
		}
	}
}

func moveTarget(action ThreadAction) mailclient.Role {
	switch action {
	case ActionArchive:
		return mailclient.RoleArchive
	case ActionJunk:
		return mailclient.RoleJunk
	case ActionBin:
		return mailclient.RoleBin
	default:
		return mailclient.RoleInbox
	}
}

func (ec *EmailConnector) binCheck(ce *commands.Event, client *EmailClient) string {
	return ec.binProblem(ce.Ctx, client, ce.Portal.PortalKey)
}

func (ec *EmailConnector) binProblem(ctx context.Context, client *EmailClient, key networkid.PortalKey) string {
	space, copies, err := client.threadSpace(ctx, key)
	if err != nil {
		return "Couldn't check the thread: " + err.Error()
	}
	if space != mailclient.RoleBin || len(copies) == 0 {
		return "Only threads in Bin can be deleted forever. Use `$cmdprefix bin` first."
	}
	for _, c := range copies {
		if c.Space != string(mailclient.RoleBin) {
			return "Some of this thread's mail is outside Bin. Use `$cmdprefix bin` first."
		}
	}
	return ""
}

func (ec *EmailConnector) fnDeleteForever(ce *commands.Event) {
	client, ok := ec.threadClient(ce)
	if !ok {
		return
	}
	if msg := ec.binCheck(ce, client); msg != "" {
		ce.Reply("%s", msg)
		return
	}
	copies, _ := ec.DB.ThreadCopies(ce.Ctx, ce.Portal.PortalKey)
	ce.Reply("This permanently deletes %d mail(s) in this thread from the server and removes this room. It can't be undone. Reply `$cmdprefix confirm` to delete, or `$cmdprefix cancel` to keep it.", len(copies))
}

func (ec *EmailConnector) fnRead(ce *commands.Event) {
	client, ok := ec.threadClient(ce)
	if !ok {
		return
	}
	if err := client.MarkThreadRead(ce.Ctx, ce.Portal.PortalKey); err != nil {
		ce.Reply("Couldn't mark the thread read: %v", err)
		return
	}
	ce.Reply("Marked as read.")
}

func (ec *EmailConnector) replyTarget(ce *commands.Event) (networkid.MessageID, error) {
	if ce.ReplyTo == "" {
		return "", nil
	}
	part, err := ec.Bridge.DB.Message.GetPartByMXID(ce.Ctx, ce.ReplyTo)
	if err != nil {
		return "", err
	}
	if part == nil || part.Room != ce.Portal.PortalKey {
		return "", errors.New("the message you replied to isn't a mail in this thread")
	}
	return part.ID, nil
}

func (ec *EmailConnector) fnInfo(ce *commands.Event) {
	client, ok := ec.threadClient(ce)
	if !ok {
		return
	}
	target, err := ec.replyTarget(ce)
	if err != nil {
		ce.Reply("%s.", capitalize(err.Error()))
		return
	}
	mails, err := client.threadMails(ce.Ctx, ce.Portal.PortalKey)
	if err != nil {
		ce.Reply("Couldn't load the thread: %v", err)
		return
	}
	if target != "" {
		for _, m := range mails {
			if m.ID == target {
				mails = mails[:0]
				mails = append(mails, m)
				break
			}
		}
	}
	if len(mails) == 0 {
		ce.Reply("This thread has no mail yet.")
		return
	}
	ce.Reply("%s", client.FormatInfo(ce.Portal.Metadata.(*PortalMetadata).Subject, mails))
}

func (ec *EmailConnector) fnForward(ce *commands.Event) {
	client, ok := ec.threadClient(ce)
	if !ok {
		return
	}
	target, err := ec.replyTarget(ce)
	if err != nil {
		ce.Reply("%s.", capitalize(err.Error()))
		return
	}
	if target == "" {
		ce.Reply("Use this as a reply to the mail you want to forward: `$cmdprefix forward alice@example.com`")
		return
	}
	draft, problems := msgconv.ParseDraft("To: " + strings.TrimSpace(trimCommandWord(ce.RawArgs, "forward")))
	if len(problems) > 0 || len(draft.To) == 0 {
		ce.Reply("Give the addresses to forward to: `$cmdprefix forward alice@example.com, bob@example.net`\n\n%s", strings.Join(problems, "\n"))
		return
	}
	msg, err := ec.Bridge.DB.Message.GetFirstPartByID(ce.Ctx, client.login.ID, target)
	if err != nil || msg == nil {
		ce.Reply("Couldn't find that mail.")
		return
	}
	out, err := client.BuildForward(ce.Ctx, msg, draft.To)
	if err != nil {
		ce.Reply("Couldn't forward the mail: %v", err)
		return
	}
	portal, err := client.SendAndPost(ce.Ctx, out)
	if err != nil {
		ce.Reply("Couldn't forward the mail: %v", err)
		return
	}
	if portal != nil && portal.MXID != "" {
		ce.Reply("Forwarded to %s. The forward is at https://matrix.to/#/%s", msgconv.FormatAddresses(draft.To), portal.MXID)
		return
	}
	ce.Reply("Forwarded to %s.", msgconv.FormatAddresses(draft.To))
}
