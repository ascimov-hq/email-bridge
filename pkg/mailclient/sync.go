package mailclient

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/ascimov-hq/email/pkg/goimap"
	"github.com/ascimov-hq/email/pkg/goimap/imapclient"
)

type FolderState struct {
	UIDValidity   uint32   `json:"uid_validity"`
	UIDNext       imap.UID `json:"uid_next"`
	HighestModSeq uint64   `json:"highest_modseq,omitempty"`
}

type Event interface {
	FolderRole() Role
}

type EventNew struct {
	Role          Role
	UIDValidity   uint32
	UID           imap.UID
	Flags         []imap.Flag
	MessageID     string
	HeaderFrom    string
	HeaderDate    string
	GmailMsgID    uint64
	GmailLabels   []string
	GmailCategory imap.GmailCategory
	InternalDate  time.Time
	Raw           []byte
}

type EventFlags struct {
	Role        Role
	UIDValidity uint32
	UID         imap.UID
	Flags       []imap.Flag
	GmailLabels []string
}

type EventVanished struct {
	Role        Role
	UIDValidity uint32
	UIDs        []imap.UID
}

type EventReset struct {
	Role           Role
	OldUIDValidity uint32
}

func (e *EventNew) FolderRole() Role      { return e.Role }
func (e *EventFlags) FolderRole() Role    { return e.Role }
func (e *EventVanished) FolderRole() Role { return e.Role }
func (e *EventReset) FolderRole() Role    { return e.Role }

type Store interface {
	FolderState(ctx context.Context, role Role) (FolderState, error)
	SaveFolderState(ctx context.Context, role Role, state FolderState) error
	KnownUIDs(ctx context.Context, role Role, uidValidity uint32) ([]imap.UID, error)
	HasMessage(ctx context.Context, evt *EventNew) (bool, error)
	HandleEvent(ctx context.Context, evt Event) error
}

type FolderMode struct {
	Idle     bool
	Interval time.Duration
}

type SyncOptions struct {
	Modes         map[Role]FolderMode
	InitialLimit  int
	BatchSize     int
	OnAuthFailure func(err error)
}

func (a *Account) isGmail() bool {
	return a.Provider.Gmail || a.Caps.Has("X-GM-EXT-1")
}

type folderSyncer struct {
	a     *Account
	store Store
	opts  *SyncOptions
	lock  *sync.Mutex
}

func (s *folderSyncer) sync(ctx context.Context, c *imapclient.Client, f *Folder, selected bool) error {
	s.lock.Lock()
	defer s.lock.Unlock()
	st, err := s.store.FolderState(ctx, f.Role)
	if err != nil {
		return err
	}
	var data *imap.SelectData
	if !selected || c.Mailbox() == nil || c.Mailbox().Name != f.Name {
		data, err = s.a.selectFolder(c, f.Name, true)
		if err != nil {
			return err
		}
	} else {
		status, err := c.Status(f.Name, &imap.StatusOptions{UIDNext: true, UIDValidity: true, HighestModSeq: s.a.Tier >= TierCondStore}).Wait()
		if err != nil {
			data, err = s.a.selectFolder(c, f.Name, true)
			if err != nil {
				return err
			}
		} else {
			data = &imap.SelectData{UIDValidity: status.UIDValidity, UIDNext: status.UIDNext, HighestModSeq: status.HighestModSeq}
		}
	}
	if st.UIDValidity != 0 && data.UIDValidity != st.UIDValidity {
		if err := s.store.HandleEvent(ctx, &EventReset{Role: f.Role, OldUIDValidity: st.UIDValidity}); err != nil {
			return err
		}
		st = FolderState{}
	}
	if st.UIDNext != 0 {
		if err := s.syncChanges(ctx, c, f, st, data); err != nil {
			return err
		}
	}
	if err := s.syncNew(ctx, c, f, st, data); err != nil {
		return err
	}
	return s.store.SaveFolderState(ctx, f.Role, FolderState{
		UIDValidity:   data.UIDValidity,
		UIDNext:       data.UIDNext,
		HighestModSeq: data.HighestModSeq,
	})
}

func (s *folderSyncer) syncNew(ctx context.Context, c *imapclient.Client, f *Folder, st FolderState, data *imap.SelectData) error {
	if st.UIDNext != 0 && data.UIDNext != 0 && data.UIDNext <= st.UIDNext {
		return nil
	}
	var criteria imap.SearchCriteria
	if st.UIDNext != 0 {
		var set imap.UIDSet
		set.AddRange(st.UIDNext, 0)
		criteria.UID = []imap.UIDSet{set}
	}
	res, err := c.UIDSearch(&criteria, nil).Wait()
	if err != nil {
		return err
	}
	uids := res.AllUIDs()
	uids = slices.DeleteFunc(uids, func(u imap.UID) bool { return u < st.UIDNext })
	slices.Sort(uids)
	if st.UIDNext == 0 && s.opts.InitialLimit > 0 && len(uids) > s.opts.InitialLimit {
		uids = uids[len(uids)-s.opts.InitialLimit:]
	}
	for chunk := range slices.Chunk(uids, s.opts.BatchSize) {
		if err := s.fetchNew(ctx, c, f, data.UIDValidity, chunk); err != nil {
			return err
		}
	}
	return nil
}

var messageIDSection = &imap.FetchItemBodySection{
	Peek:         true,
	Specifier:    imap.PartSpecifierHeader,
	HeaderFields: []string{"Message-ID", "From", "Date"},
}

func (s *folderSyncer) gmailCategories(ctx context.Context, c *imapclient.Client, uids []imap.UID) map[imap.UID]imap.GmailCategory {
	tabs, err := c.GmailCategories(uids)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Gmail category search failed, falling back to header rules")
		return nil
	}
	return tabs
}

func (s *folderSyncer) fetchNew(ctx context.Context, c *imapclient.Client, f *Folder, uidValidity uint32, uids []imap.UID) error {
	gmail := s.a.isGmail()
	opts := &imap.FetchOptions{
		UID:          true,
		Flags:        true,
		InternalDate: true,
		BodySection:  []*imap.FetchItemBodySection{messageIDSection},
		GmailMsgID:   gmail,
		GmailLabels:  gmail,
	}
	heads, err := c.Fetch(imap.UIDSetNum(uids...), opts).Collect()
	if err != nil {
		return err
	}
	var tabs map[imap.UID]imap.GmailCategory
	if gmail && (f.Role == RoleInbox || f.Role == RoleAll) {
		tabs = s.gmailCategories(ctx, c, uids)
	}
	var needBody []imap.UID
	events := make(map[imap.UID]*EventNew, len(heads))
	for _, h := range heads {
		hdr := parseHeaderFields(h.FindBodySection(messageIDSection))
		evt := &EventNew{
			Role:         f.Role,
			UIDValidity:  uidValidity,
			UID:          h.UID,
			Flags:        h.Flags,
			MessageID:    strings.Trim(strings.TrimSpace(hdr.Get("Message-Id")), "<>"),
			HeaderFrom:   hdr.Get("From"),
			HeaderDate:   hdr.Get("Date"),
			GmailMsgID:   h.GmailMsgID,
			GmailLabels:  h.GmailLabels,
			InternalDate: h.InternalDate,
		}
		if tabs != nil {
			evt.GmailCategory = tabs[h.UID]
		}
		events[h.UID] = evt
		known, err := s.store.HasMessage(ctx, evt)
		if err != nil {
			return err
		}
		if !known {
			needBody = append(needBody, h.UID)
		}
	}
	if len(needBody) > 0 {
		body := &imap.FetchItemBodySection{Peek: true}
		msgs, err := c.Fetch(imap.UIDSetNum(needBody...), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{body}}).Collect()
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if evt := events[m.UID]; evt != nil {
				evt.Raw = m.FindBodySection(body)
			}
		}
	}
	for _, uid := range uids {
		evt := events[uid]
		if evt == nil {
			continue
		}
		if err := s.store.HandleEvent(ctx, evt); err != nil {
			return err
		}
	}
	return nil
}

func (s *folderSyncer) syncChanges(ctx context.Context, c *imapclient.Client, f *Folder, st FolderState, data *imap.SelectData) error {
	gmail := s.a.isGmail()
	var known imap.UIDSet
	known.AddRange(1, st.UIDNext-1)
	if s.a.Tier >= TierCondStore && st.HighestModSeq != 0 && data.HighestModSeq != 0 {
		if data.HighestModSeq == st.HighestModSeq {
			return nil
		}
		opts := &imap.FetchOptions{
			UID:          true,
			Flags:        true,
			GmailLabels:  gmail,
			ChangedSince: st.HighestModSeq,
			Vanished:     s.a.Tier == TierQResync,
		}
		cmd := c.Fetch(known, opts)
		msgs, err := cmd.Collect()
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if err := s.store.HandleEvent(ctx, &EventFlags{Role: f.Role, UIDValidity: data.UIDValidity, UID: m.UID, Flags: m.Flags, GmailLabels: m.GmailLabels}); err != nil {
				return err
			}
		}
		if s.a.Tier == TierQResync {
			if vanished, _ := cmd.Vanished().Nums(); len(vanished) > 0 {
				return s.store.HandleEvent(ctx, &EventVanished{Role: f.Role, UIDValidity: data.UIDValidity, UIDs: vanished})
			}
			return nil
		}
		return s.diffDeleted(ctx, c, f, st, data)
	}
	if err := s.diffDeleted(ctx, c, f, st, data); err != nil {
		return err
	}
	knownUIDs, err := s.store.KnownUIDs(ctx, f.Role, data.UIDValidity)
	if err != nil || len(knownUIDs) == 0 {
		return err
	}
	for chunk := range slices.Chunk(knownUIDs, 500) {
		msgs, err := c.Fetch(imap.UIDSetNum(chunk...), &imap.FetchOptions{UID: true, Flags: true, GmailLabels: gmail}).Collect()
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if err := s.store.HandleEvent(ctx, &EventFlags{Role: f.Role, UIDValidity: data.UIDValidity, UID: m.UID, Flags: m.Flags, GmailLabels: m.GmailLabels}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *folderSyncer) diffDeleted(ctx context.Context, c *imapclient.Client, f *Folder, st FolderState, data *imap.SelectData) error {
	knownUIDs, err := s.store.KnownUIDs(ctx, f.Role, data.UIDValidity)
	if err != nil || len(knownUIDs) == 0 {
		return err
	}
	res, err := c.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
	if err != nil {
		return err
	}
	present := res.All
	var gone []imap.UID
	for _, uid := range knownUIDs {
		if set, ok := present.(imap.UIDSet); !ok || !set.Contains(uid) {
			gone = append(gone, uid)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	return s.store.HandleEvent(ctx, &EventVanished{Role: f.Role, UIDValidity: data.UIDValidity, UIDs: gone})
}

func parseHeaderFields(raw []byte) textproto.MIMEHeader {
	if len(raw) == 0 {
		return textproto.MIMEHeader{}
	}
	if !bytes.HasSuffix(raw, []byte("\r\n\r\n")) && !bytes.HasSuffix(raw, []byte("\n\n")) {
		raw = append(raw, '\r', '\n', '\r', '\n')
	}
	r := textproto.NewReader(bufio.NewReader(bytes.NewReader(raw)))
	hdr, _ := r.ReadMIMEHeader()
	if hdr == nil {
		return textproto.MIMEHeader{}
	}
	return hdr
}

func (a *Account) Run(ctx context.Context, store Store, opts *SyncOptions) error {
	if opts.BatchSize <= 0 {
		opts.BatchSize = 50
	}
	syncer := &folderSyncer{a: a, store: store, opts: opts, lock: &sync.Mutex{}}
	var wg sync.WaitGroup
	for _, role := range SyncedRoles {
		f := a.Folders[role]
		if f == nil {
			continue
		}
		mode, ok := opts.Modes[role]
		if !ok {
			continue
		}
		if mode.Idle && a.Caps.Has(imap.CapIdle) {
			wg.Go(func() { a.idleLoop(ctx, syncer, f) })
		} else {
			interval := mode.Interval
			if interval <= 0 {
				interval = 5 * time.Minute
			}
			wg.Go(func() { a.pollLoop(ctx, syncer, f, interval) })
		}
	}
	wg.Wait()
	return ctx.Err()
}

func (a *Account) SyncOnce(ctx context.Context, store Store, opts *SyncOptions, role Role) error {
	f, err := a.Folder(role)
	if err != nil {
		return err
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = 50
	}
	syncer := &folderSyncer{a: a, store: store, opts: opts, lock: &sync.Mutex{}}
	return a.withWorker(ctx, func(c *imapclient.Client) error {
		a.selected = ""
		return syncer.sync(ctx, c, f, false)
	})
}

func backoff(attempt int) time.Duration {
	d := time.Duration(1<<min(attempt, 6)) * time.Second
	return min(d, 5*time.Minute)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (a *Account) pollLoop(ctx context.Context, syncer *folderSyncer, f *Folder, interval time.Duration) {
	log := a.Log.With().Str("folder_role", string(f.Role)).Logger()
	attempt := 0
	for {
		err := a.withWorker(ctx, func(c *imapclient.Client) error {
			a.selected = ""
			return syncer.sync(ctx, c, f, false)
		})
		if ctx.Err() != nil {
			return
		}
		wait := interval
		if err != nil {
			if errors.Is(err, ErrAuthFailed) {
				log.Err(err).Msg("Authentication failed, stopping poller")
				if syncer.opts.OnAuthFailure != nil {
					syncer.opts.OnAuthFailure(err)
				}
				return
			}
			attempt++
			wait = min(interval, backoff(attempt))
			log.Warn().Err(err).Dur("retry_in", wait).Msg("Folder sync failed")
		} else {
			attempt = 0
		}
		if !sleepCtx(ctx, wait) {
			return
		}
	}
}

func (a *Account) idleLoop(ctx context.Context, syncer *folderSyncer, f *Folder) {
	log := a.Log.With().Str("folder_role", string(f.Role)).Str("mode", "idle").Logger()
	attempt := 0
	for ctx.Err() == nil {
		err := a.idleSession(ctx, syncer, f)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, ErrAuthFailed) {
			log.Err(err).Msg("Authentication failed, stopping idle")
			if syncer.opts.OnAuthFailure != nil {
				syncer.opts.OnAuthFailure(err)
			}
			return
		}
		attempt++
		wait := backoff(attempt)
		log.Warn().Err(err).Dur("retry_in", wait).Msg("IDLE connection dropped")
		if !sleepCtx(ctx, wait) {
			return
		}
	}
}

const idleResyncInterval = 10 * time.Minute

func (a *Account) idleSession(ctx context.Context, syncer *folderSyncer, f *Folder) error {
	changed := make(chan struct{}, 1)
	notify := func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	handler := &imapclient.UnilateralDataHandler{
		Expunge:  func(uint32) { notify() },
		Vanished: func(imap.UIDSet, bool) { notify() },
		Mailbox: func(data *imapclient.UnilateralDataMailbox) {
			if data.NumMessages != nil {
				notify()
			}
		},
		Fetch: func(msg *imapclient.FetchMessageData) {
			_, _ = msg.Collect()
			notify()
		},
	}
	c, err := dialIMAP(ctx, &a.Creds, handler)
	if err != nil {
		return err
	}
	defer c.Close()
	enableExtensions(c)
	if err := syncer.sync(ctx, c, f, false); err != nil {
		return err
	}
	resync := time.NewTicker(idleResyncInterval)
	defer resync.Stop()
	for {
		idle, err := c.Idle()
		if err != nil {
			return err
		}
		var stop bool
		select {
		case <-ctx.Done():
			stop = true
		case <-changed:
			sleepCtx(ctx, 2*time.Second)
		case <-resync.C:
		case <-c.Closed():
			return errors.New("connection closed")
		}
		if err := idle.Close(); err != nil {
			return err
		}
		if stop {
			_ = c.Logout().Wait()
			return ctx.Err()
		}
		select {
		case <-changed:
		default:
		}
		if err := syncer.sync(ctx, c, f, true); err != nil {
			return err
		}
	}
}
