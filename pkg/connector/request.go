package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/matrix"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

var (
	EventMailRequest = event.Type{Type: "app.intbox.mail.request", Class: event.MessageEventType}
)

const (
	requestMemory  = 15 * time.Minute
	maxAttachments = 25
)

type MailRequestAttachment struct {
	Name string                   `json:"name"`
	Mime string                   `json:"mime"`
	Size int64                    `json:"size"`
	URL  id.ContentURIString      `json:"url,omitempty"`
	File *event.EncryptedFileInfo `json:"file,omitempty"`
}

type MailRequest struct {
	RequestID   string                  `json:"request_id"`
	Action      string                  `json:"action"`
	Thread      id.RoomID               `json:"thread,omitempty"`
	InReplyTo   id.EventID              `json:"in_reply_to,omitempty"`
	From        string                  `json:"from,omitempty"`
	To          *[]msgconv.Address      `json:"to,omitempty"`
	Cc          *[]msgconv.Address      `json:"cc,omitempty"`
	Bcc         *[]msgconv.Address      `json:"bcc,omitempty"`
	Subject     *string                 `json:"subject,omitempty"`
	Body        string                  `json:"body,omitempty"`
	HTML        string                  `json:"html,omitempty"`
	Attachments []MailRequestAttachment `json:"attachments,omitempty"`
}

type MailResult struct {
	RequestID string    `json:"request_id"`
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
	Thread    id.RoomID `json:"thread,omitempty"`
}

type requestMemoryEntry struct {
	result MailResult
	at     time.Time
	done   bool
}

type requestLog struct {
	mu      sync.Mutex
	entries map[string]*requestMemoryEntry
}

func (rl *requestLog) begin(key string) (*MailResult, bool) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.entries == nil {
		rl.entries = map[string]*requestMemoryEntry{}
	}
	now := time.Now()
	for k, e := range rl.entries {
		if now.Sub(e.at) > requestMemory {
			delete(rl.entries, k)
		}
	}
	if e, ok := rl.entries[key]; ok {
		if !e.done {
			return nil, true
		}
		res := e.result
		return &res, true
	}
	rl.entries[key] = &requestMemoryEntry{at: now}
	return nil, false
}

func (rl *requestLog) finish(key string, res MailResult) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if e, ok := rl.entries[key]; ok {
		e.result, e.done, e.at = res, true, time.Now()
	}
}

func (ec *EmailConnector) registerRequestHandler(bridge *bridgev2.Bridge) {
	mc, ok := bridge.Matrix.(*matrix.Connector)
	if !ok {
		return
	}
	mc.EventProcessor.On(EventMailRequest, ec.handleMailRequest)
}

func parseMailRequest(raw map[string]any) (*MailRequest, error) {
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var req MailRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, err
	}
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	req.RequestID = strings.TrimSpace(req.RequestID)
	return &req, nil
}

func normalizeAddresses(list *[]msgconv.Address) ([]msgconv.Address, bool) {
	if list == nil {
		return nil, false
	}
	out := make([]msgconv.Address, 0, len(*list))
	for _, a := range *list {
		if norm, err := emailid.NormalizeAddress(a.Address); err == nil {
			out = append(out, msgconv.Address{Name: a.Name, Address: norm})
		}
	}
	return out, true
}

func (ec *EmailConnector) handleMailRequest(ctx context.Context, evt *event.Event) {
	if evt.Sender == ec.Bridge.Bot.GetMXID() || ec.Bridge.IsGhostMXID(evt.Sender) {
		return
	}
	log := zerolog.Ctx(ctx).With().Str("event_id", evt.ID.String()).Str("sender", evt.Sender.String()).Logger()
	ctx = log.WithContext(ctx)
	user, err := ec.Bridge.GetExistingUserByMXID(ctx, evt.Sender)
	if err != nil || user == nil || user.ManagementRoom == "" || user.ManagementRoom != evt.RoomID {
		log.Debug().Msg("Ignoring mail request outside the management room")
		return
	}
	req, err := parseMailRequest(evt.Content.Raw)
	if err != nil {
		ec.sendMailResult(ctx, evt, MailResult{Error: "The request couldn't be read."})
		return
	}
	if req.RequestID == "" {
		req.RequestID = string(evt.ID)
	}
	key := string(evt.Sender) + "\x00" + req.RequestID
	if cached, seen := ec.requests.begin(key); seen {
		if cached != nil {
			ec.sendMailResult(ctx, evt, *cached)
		}
		return
	}
	res := MailResult{RequestID: req.RequestID}
	portal, err := ec.runMailRequest(ctx, user, req)
	if err != nil {
		log.Warn().Err(err).Str("action", req.Action).Msg("Mail request failed")
		res.Error = capitalize(err.Error())
	} else {
		res.OK = true
		if portal != nil && portal.MXID != "" {
			res.Thread = portal.MXID
		}
	}
	ec.requests.finish(key, res)
	ec.sendMailResult(ctx, evt, res)
}

func (ec *EmailConnector) sendMailResult(ctx context.Context, evt *event.Event, res MailResult) {
	body := "Done."
	if !res.OK {
		body = res.Error
	}
	content := map[string]any{
		"msgtype":                     string(event.MsgNotice),
		"body":                        body,
		fieldPrefix + "request_id":    res.RequestID,
		fieldPrefix + "ok":            res.OK,
		fieldPrefix + "request_event": string(evt.ID),
	}
	if res.Error != "" {
		content[fieldPrefix+"error"] = res.Error
	}
	if res.Thread != "" {
		content[fieldPrefix+"thread"] = string(res.Thread)
	}
	if _, err := ec.Bridge.Bot.SendMessage(ctx, evt.RoomID, event.EventMessage, &event.Content{Raw: content}, nil); err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to send mail request result")
	}
}

func (ec *EmailConnector) requestThread(ctx context.Context, user *bridgev2.User, req *MailRequest) (*bridgev2.Portal, *EmailClient, error) {
	if req.Thread == "" {
		return nil, nil, errors.New("this action needs a thread")
	}
	portal, err := ec.Bridge.GetPortalByMXID(ctx, req.Thread)
	if err != nil {
		return nil, nil, err
	}
	client, err := ec.resolveThread(user, portal)
	if err != nil {
		return nil, nil, err
	}
	return portal, client, nil
}

func (ec *EmailConnector) runMailRequest(ctx context.Context, user *bridgev2.User, req *MailRequest) (*bridgev2.Portal, error) {
	switch req.Action {
	case "archive", "inbox", "junk", "not_junk", "bin":
		portal, client, err := ec.requestThread(ctx, user, req)
		if err != nil {
			return nil, err
		}
		action := ThreadAction(req.Action)
		if req.Action == "not_junk" {
			action = ActionInbox
		}
		if err := client.MoveThread(ctx, portal.PortalKey, action); err != nil {
			return nil, err
		}
		return portal, nil
	case "delete_forever":
		portal, client, err := ec.requestThread(ctx, user, req)
		if err != nil {
			return nil, err
		}
		if msg := ec.binProblem(ctx, client, portal.PortalKey); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, client.DeleteThreadForever(ctx, portal)
	case "mark_read", "mark_unread":
		portal, client, err := ec.requestThread(ctx, user, req)
		if err != nil {
			return nil, err
		}
		if req.Action == "mark_read" {
			return portal, client.MarkThreadRead(ctx, portal.PortalKey)
		}
		return portal, client.MarkThreadUnread(ctx, portal.PortalKey)
	case "compose", "reply", "reply_all", "forward":
		return ec.sendMailRequest(ctx, user, req)
	default:
		return nil, fmt.Errorf("unknown action %q", req.Action)
	}
}

func (ec *EmailConnector) parentOf(ctx context.Context, portal *bridgev2.Portal, eventID id.EventID) (networkid.MessageID, error) {
	if eventID == "" {
		return "", nil
	}
	part, err := ec.Bridge.DB.Message.GetPartByMXID(ctx, eventID)
	if err != nil {
		return "", err
	}
	if part == nil || part.Room != portal.PortalKey {
		return "", errors.New("the mail you replied to isn't in this thread")
	}
	return part.ID, nil
}

func (ec *EmailConnector) sendMailRequest(ctx context.Context, user *bridgev2.User, req *MailRequest) (*bridgev2.Portal, error) {
	to, hasTo := normalizeAddresses(req.To)
	cc, hasCc := normalizeAddresses(req.Cc)
	bcc, hasBcc := normalizeAddresses(req.Bcc)
	var out *msgconv.Outgoing
	var client *EmailClient
	switch req.Action {
	case "compose":
		c, err := ec.composeClient(user, req.From)
		if err != nil {
			return nil, err
		}
		client, out = c, c.newOutgoing()
	case "reply", "reply_all":
		portal, c, err := ec.requestThread(ctx, user, req)
		if err != nil {
			return nil, err
		}
		parentID, err := ec.parentOf(ctx, portal, req.InReplyTo)
		if err != nil {
			return nil, err
		}
		o, err := c.ReplyDefaults(ctx, portal.PortalKey, parentID)
		if err != nil {
			return nil, err
		}
		if req.Action == "reply" {
			o.Cc = nil
		}
		client, out = c, o
	case "forward":
		portal, c, err := ec.requestThread(ctx, user, req)
		if err != nil {
			return nil, err
		}
		parentID, err := ec.parentOf(ctx, portal, req.InReplyTo)
		if err != nil {
			return nil, err
		}
		if parentID == "" || !hasTo || len(to) == 0 {
			return nil, errors.New("a forward needs the mail and a recipient")
		}
		msg, err := ec.Bridge.DB.Message.GetFirstPartByID(ctx, c.login.ID, parentID)
		if err != nil || msg == nil {
			return nil, errors.New("couldn't find that mail")
		}
		o, err := c.BuildForward(ctx, msg, to)
		if err != nil {
			return nil, err
		}
		client, out = c, o
	}
	if hasTo && req.Action != "forward" {
		out.To = to
	}
	if hasCc {
		out.Cc = cc
	}
	if hasBcc {
		out.Bcc = bcc
	}
	if req.Subject != nil && req.Action != "forward" {
		out.Subject = *req.Subject
	}
	if req.Action != "forward" {
		out.Text = req.Body
		out.HTML = req.HTML
	} else if strings.TrimSpace(req.Body) != "" {
		out.Text = req.Body + "\n\n" + out.Text
	}
	if len(req.Attachments) > maxAttachments {
		return nil, fmt.Errorf("a mail can carry at most %d files", maxAttachments)
	}
	for _, a := range req.Attachments {
		att, err := client.downloadRequestAttachment(ctx, a)
		if err != nil {
			return nil, fmt.Errorf("couldn't load the attachment %s: %w", a.Name, err)
		}
		out.Attachments = append(out.Attachments, *att)
	}
	if len(out.Recipients()) == 0 {
		return nil, errors.New("the mail has no recipients")
	}
	if req.Action != "forward" && strings.TrimSpace(out.Text) == "" && strings.TrimSpace(out.HTML) == "" && len(out.Attachments) == 0 {
		return nil, errors.New("the mail is empty")
	}
	return client.SendAndPost(ctx, out)
}

func (ec *EmailClient) downloadRequestAttachment(ctx context.Context, a MailRequestAttachment) (*msgconv.Attachment, error) {
	url := a.URL
	if a.File != nil {
		url = a.File.URL
	}
	if url == "" {
		return nil, errors.New("no file reference")
	}
	data, err := ec.main.Bridge.Bot.DownloadMedia(ctx, url, a.File)
	if err != nil {
		return nil, err
	}
	name := a.Name
	if name == "" {
		name = "attachment"
	}
	mime := a.Mime
	if mime == "" {
		mime = "application/octet-stream"
	}
	return &msgconv.Attachment{Filename: name, ContentType: mime, Data: data}, nil
}

func (ec *EmailConnector) ensureManagementRoom(ctx context.Context, user *bridgev2.User, announce string) {
	roomID, err := user.GetManagementRoom(ctx)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to ensure the management room")
		return
	}
	if announce != "" {
		ec.sendNotice(ctx, roomID, announce)
	}
}
