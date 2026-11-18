package mailclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/ascimov-hq/email/pkg/goimap"
	"github.com/ascimov-hq/email/pkg/goimap/imapclient"
)

type Role string

const (
	RoleInbox   Role = "inbox"
	RoleSent    Role = "sent"
	RoleJunk    Role = "junk"
	RoleBin     Role = "bin"
	RoleArchive Role = "archive"
	RoleAll     Role = "gmail_all"
	RoleDrafts  Role = "drafts"
)

var SyncedRoles = []Role{RoleInbox, RoleSent, RoleJunk, RoleBin, RoleArchive, RoleAll}

type Folder struct {
	Role Role   `json:"role"`
	Name string `json:"name"`
}

var ErrNoFolder = errors.New("folder not available on this account")

type Account struct {
	Creds    Credentials
	Provider Provider
	Log      zerolog.Logger

	Tier    Tier
	Caps    imap.CapSet
	Folders map[Role]*Folder

	workerLock sync.Mutex
	worker     *imapclient.Client
	selected   string
}

func NewAccount(creds Credentials, log zerolog.Logger) *Account {
	prov, ok := Providers[creds.Provider]
	if !ok {
		prov = Provider{ID: "generic", IMAPHost: creds.IMAPHost, IMAPPort: creds.IMAPPort, SMTPHost: creds.SMTPHost, SMTPPort: creds.SMTPPort}
	}
	return &Account{Creds: creds, Provider: prov, Log: log, Folders: map[Role]*Folder{}}
}

func (a *Account) Connect(ctx context.Context) error {
	a.workerLock.Lock()
	defer a.workerLock.Unlock()
	if err := a.ensureWorker(ctx); err != nil {
		return err
	}
	folders, err := discoverFolders(a.worker)
	if err != nil {
		return fmt.Errorf("failed to list folders: %w", err)
	}
	if folders[RoleArchive] == nil && folders[RoleAll] == nil {
		name := "Archive"
		err = a.worker.Create(name, nil).Wait()
		var imapErr *imap.Error
		if err != nil && !(errors.As(err, &imapErr) && imapErr.Code == imap.ResponseCodeAlreadyExists) {
			a.Log.Warn().Err(err).Msg("Failed to create Archive folder")
		} else {
			folders[RoleArchive] = &Folder{Role: RoleArchive, Name: name}
		}
	}
	a.Folders = folders
	return nil
}

func (a *Account) IsGmail() bool {
	return a.isGmail()
}

func (a *Account) Close() {
	a.workerLock.Lock()
	defer a.workerLock.Unlock()
	if a.worker != nil {
		_ = a.worker.Logout().Wait()
		_ = a.worker.Close()
		a.worker = nil
	}
}

func (a *Account) Folder(role Role) (*Folder, error) {
	f := a.Folders[role]
	if f == nil {
		return nil, fmt.Errorf("%w: %s", ErrNoFolder, role)
	}
	return f, nil
}

func (a *Account) ensureWorker(ctx context.Context) error {
	if a.worker != nil {
		select {
		case <-a.worker.Closed():
			a.worker = nil
		default:
			return nil
		}
	}
	c, err := dialIMAP(ctx, &a.Creds, nil)
	if err != nil {
		return err
	}
	a.Tier = enableExtensions(c)
	a.Caps = c.Caps()
	a.worker = c
	a.selected = ""
	return nil
}

func (a *Account) withWorker(ctx context.Context, fn func(c *imapclient.Client) error) error {
	a.workerLock.Lock()
	defer a.workerLock.Unlock()
	if err := a.ensureWorker(ctx); err != nil {
		return err
	}
	err := fn(a.worker)
	if IsNetworkError(err) {
		_ = a.worker.Close()
		a.worker = nil
	}
	return err
}

func (a *Account) selectFolder(c *imapclient.Client, name string, readOnly bool) (*imap.SelectData, error) {
	data, err := c.Select(name, &imap.SelectOptions{ReadOnly: readOnly, CondStore: a.Tier >= TierCondStore}).Wait()
	if err != nil {
		a.selected = ""
		return nil, err
	}
	if c == a.worker && !readOnly {
		a.selected = name
	} else if c == a.worker {
		a.selected = ""
	}
	return data, nil
}

func (a *Account) workerSelect(c *imapclient.Client, name string) error {
	if a.selected == name {
		return nil
	}
	_, err := a.selectFolder(c, name, false)
	return err
}

func discoverFolders(c *imapclient.Client) (map[Role]*Folder, error) {
	opts := &imap.ListOptions{}
	if c.Caps().Has(imap.CapSpecialUse) {
		opts.ReturnSpecialUse = true
	}
	list, err := c.List("", "*", opts).Collect()
	if err != nil {
		return nil, err
	}
	out := map[Role]*Folder{}
	byName := map[string]*imap.ListData{}
	for _, l := range list {
		if hasAttr(l.Attrs, imap.MailboxAttrNoSelect) || hasAttr(l.Attrs, imap.MailboxAttrNonExistent) {
			continue
		}
		byName[strings.ToLower(l.Mailbox)] = l
		var role Role
		switch {
		case strings.EqualFold(l.Mailbox, "INBOX"):
			role = RoleInbox
		case hasAttr(l.Attrs, imap.MailboxAttrSent):
			role = RoleSent
		case hasAttr(l.Attrs, imap.MailboxAttrJunk):
			role = RoleJunk
		case hasAttr(l.Attrs, imap.MailboxAttrTrash):
			role = RoleBin
		case hasAttr(l.Attrs, imap.MailboxAttrArchive):
			role = RoleArchive
		case hasAttr(l.Attrs, imap.MailboxAttrAll):
			role = RoleAll
		case hasAttr(l.Attrs, imap.MailboxAttrDrafts):
			role = RoleDrafts
		default:
			continue
		}
		if out[role] == nil {
			out[role] = &Folder{Role: role, Name: l.Mailbox}
		}
	}
	fallbacks := map[Role][]string{
		RoleSent:    {"sent", "sent items", "sent messages", "inbox.sent"},
		RoleJunk:    {"junk", "spam", "bulk mail", "junk e-mail", "inbox.junk", "inbox.spam"},
		RoleBin:     {"trash", "deleted", "deleted items", "deleted messages", "bin", "inbox.trash"},
		RoleArchive: {"archive", "archives", "inbox.archive"},
	}
	for role, names := range fallbacks {
		if out[role] != nil {
			continue
		}
		for _, n := range names {
			if l := byName[n]; l != nil {
				out[role] = &Folder{Role: role, Name: l.Mailbox}
				break
			}
		}
	}
	if out[RoleInbox] == nil {
		out[RoleInbox] = &Folder{Role: RoleInbox, Name: "INBOX"}
	}
	return out, nil
}

func hasAttr(attrs []imap.MailboxAttr, want imap.MailboxAttr) bool {
	for _, a := range attrs {
		if strings.EqualFold(string(a), string(want)) {
			return true
		}
	}
	return false
}

func (a *Account) FetchRaw(ctx context.Context, role Role, uid imap.UID) ([]byte, error) {
	f, err := a.Folder(role)
	if err != nil {
		return nil, err
	}
	var raw []byte
	err = a.withWorker(ctx, func(c *imapclient.Client) error {
		if err := a.workerSelect(c, f.Name); err != nil {
			return err
		}
		section := &imap.FetchItemBodySection{Peek: true}
		msgs, err := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{section}}).Collect()
		if err != nil {
			return err
		}
		if len(msgs) == 0 {
			return fmt.Errorf("message %d not found in %s", uid, f.Name)
		}
		raw = msgs[0].FindBodySection(section)
		return nil
	})
	return raw, err
}

func (a *Account) SetSeen(ctx context.Context, role Role, uids []imap.UID, seen bool) error {
	if len(uids) == 0 {
		return nil
	}
	f, err := a.Folder(role)
	if err != nil {
		return err
	}
	op := imap.StoreFlagsAdd
	if !seen {
		op = imap.StoreFlagsDel
	}
	return a.withWorker(ctx, func(c *imapclient.Client) error {
		if err := a.workerSelect(c, f.Name); err != nil {
			return err
		}
		return c.Store(imap.UIDSetNum(uids...), &imap.StoreFlags{Op: op, Silent: true, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close()
	})
}

type Moved struct {
	UIDValidity uint32
	Source      imap.UID
	Dest        imap.UID
}

func pairUIDs(validity uint32, src, dst imap.NumSet) []Moved {
	srcSet, ok1 := src.(imap.UIDSet)
	dstSet, ok2 := dst.(imap.UIDSet)
	if !ok1 || !ok2 {
		return nil
	}
	srcUIDs, _ := srcSet.Nums()
	dstUIDs, _ := dstSet.Nums()
	if len(srcUIDs) != len(dstUIDs) {
		return nil
	}
	out := make([]Moved, len(srcUIDs))
	for i := range srcUIDs {
		out[i] = Moved{UIDValidity: validity, Source: srcUIDs[i], Dest: dstUIDs[i]}
	}
	return out
}

func (a *Account) Move(ctx context.Context, from Role, uids []imap.UID, to Role) ([]Moved, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	src, err := a.Folder(from)
	if err != nil {
		return nil, err
	}
	dst, err := a.Folder(to)
	if err != nil {
		return nil, err
	}
	var moved []Moved
	err = a.withWorker(ctx, func(c *imapclient.Client) error {
		if err := a.workerSelect(c, src.Name); err != nil {
			return err
		}
		data, err := c.Move(imap.UIDSetNum(uids...), dst.Name).Wait()
		if err != nil {
			return err
		}
		if data != nil {
			moved = pairUIDs(data.UIDValidity, data.SourceUIDs, data.DestUIDs)
		}
		return nil
	})
	return moved, err
}

func (a *Account) Copy(ctx context.Context, from Role, uids []imap.UID, to Role) ([]Moved, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	src, err := a.Folder(from)
	if err != nil {
		return nil, err
	}
	dst, err := a.Folder(to)
	if err != nil {
		return nil, err
	}
	var moved []Moved
	err = a.withWorker(ctx, func(c *imapclient.Client) error {
		if err := a.workerSelect(c, src.Name); err != nil {
			return err
		}
		data, err := c.Copy(imap.UIDSetNum(uids...), dst.Name).Wait()
		if err != nil {
			return err
		}
		if data != nil {
			moved = pairUIDs(data.UIDValidity, data.SourceUIDs, data.DestUIDs)
		}
		return nil
	})
	return moved, err
}

func (a *Account) Expunge(ctx context.Context, role Role, uids []imap.UID) error {
	if len(uids) == 0 {
		return nil
	}
	f, err := a.Folder(role)
	if err != nil {
		return err
	}
	return a.withWorker(ctx, func(c *imapclient.Client) error {
		if err := a.workerSelect(c, f.Name); err != nil {
			return err
		}
		set := imap.UIDSetNum(uids...)
		if err := c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
			return err
		}
		if c.Caps().Has(imap.CapUIDPlus) {
			return c.UIDExpunge(set).Close()
		}
		return c.Expunge().Close()
	})
}

func (a *Account) Append(ctx context.Context, role Role, raw []byte, flags []imap.Flag, date time.Time) (uint32, imap.UID, error) {
	f, err := a.Folder(role)
	if err != nil {
		return 0, 0, err
	}
	var uid imap.UID
	var validity uint32
	err = a.withWorker(ctx, func(c *imapclient.Client) error {
		cmd := c.Append(f.Name, int64(len(raw)), &imap.AppendOptions{Flags: flags, Time: date})
		if _, err := cmd.Write(raw); err != nil {
			_ = cmd.Close()
			return err
		}
		if err := cmd.Close(); err != nil {
			return err
		}
		data, err := cmd.Wait()
		if err != nil {
			return err
		}
		uid = data.UID
		validity = data.UIDValidity
		return nil
	})
	return validity, uid, err
}

func (a *Account) SearchMessageID(ctx context.Context, role Role, messageID string) ([]imap.UID, error) {
	f, err := a.Folder(role)
	if err != nil {
		return nil, err
	}
	var uids []imap.UID
	err = a.withWorker(ctx, func(c *imapclient.Client) error {
		if err := a.workerSelect(c, f.Name); err != nil {
			return err
		}
		data, err := c.UIDSearch(&imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: messageID}}}, nil).Wait()
		if err != nil {
			return err
		}
		uids = data.AllUIDs()
		return nil
	})
	return uids, err
}
