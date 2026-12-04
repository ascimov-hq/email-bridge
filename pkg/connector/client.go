package connector

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"

	"github.com/ascimov-hq/email/pkg/emailid"
	"github.com/ascimov-hq/email/pkg/mailclient"
)

type EmailClient struct {
	main    *EmailConnector
	login   *bridgev2.UserLogin
	self    emailid.Self
	account *mailclient.Account

	metaLock  sync.Mutex
	firstSync map[mailclient.Role]bool
	catchUp   map[mailclient.Role]bool
	staging   stagingState
	cancel    context.CancelFunc
	stopped   chan struct{}
}

var (
	_ bridgev2.NetworkAPI                    = (*EmailClient)(nil)
	_ bridgev2.ReadReceiptHandlingNetworkAPI = (*EmailClient)(nil)
)

func NewEmailClient(main *EmailConnector, login *bridgev2.UserLogin) *EmailClient {
	meta := login.Metadata.(*UserLoginMetadata)
	return &EmailClient{
		main:  main,
		login: login,
		self:  emailid.NewSelf(meta.Credentials.Address),
	}
}

func (ec *EmailClient) meta() *UserLoginMetadata {
	return ec.login.Metadata.(*UserLoginMetadata)
}

func (ec *EmailClient) Connect(ctx context.Context) {
	ec.Disconnect()
	runCtx, cancel := context.WithCancel(ec.login.Log.WithContext(ec.main.Bridge.BackgroundCtx))
	ec.cancel = cancel
	ec.stopped = make(chan struct{})
	go ec.run(runCtx, ec.stopped)
}

func (ec *EmailClient) Disconnect() {
	if ec.cancel != nil {
		ec.cancel()
		ec.cancel = nil
	}
	if ec.stopped != nil {
		select {
		case <-ec.stopped:
		case <-time.After(10 * time.Second):
		}
		ec.stopped = nil
	}
}

func (ec *EmailClient) run(ctx context.Context, stopped chan struct{}) {
	defer close(stopped)
	log := zerolog.Ctx(ctx)
	ec.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnecting})
	account := mailclient.NewAccount(ec.meta().Credentials, log.With().Str("component", "mailclient").Logger())
	attempt := 0
	for {
		err := account.Connect(ctx)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, mailclient.ErrAuthFailed) || errors.Is(err, mailclient.ErrLoginDisabled) {
			ec.badCredentials(err)
			return
		}
		attempt++
		wait := time.Duration(min(attempt*attempt, 60)) * 5 * time.Second
		log.Warn().Err(err).Dur("retry_in", wait).Msg("Failed to connect to IMAP server")
		ec.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateTransientDisconnect, Error: "email-connect-failed", Message: err.Error()})
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
	defer account.Close()
	ec.account = account
	log.Info().Str("tier", account.Tier.String()).Any("folders", account.Folders).Msg("Connected to IMAP server")
	if err := ec.syncFolderList(ctx); err != nil {
		log.Err(err).Msg("Failed to save folder list")
	}
	if err := ec.ensureFolderSpaces(ctx); err != nil {
		log.Err(err).Msg("Failed to create folder spaces")
	}
	ec.main.ensureManagementRoom(ctx, ec.login.User, "")
	if ec.markFirstSyncs() {
		ec.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateBackfilling})
	} else {
		ec.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
	}
	opts := &mailclient.SyncOptions{
		Modes:         ec.main.Config.modes,
		InitialLimit:  ec.main.Config.Backfill.MaxInitialMessages,
		OnAuthFailure: ec.badCredentials,
	}
	_ = account.Run(ctx, ec, opts)
}

func (ec *EmailClient) markFirstSyncs() bool {
	ec.metaLock.Lock()
	defer ec.metaLock.Unlock()
	ec.firstSync = map[mailclient.Role]bool{}
	ec.catchUp = map[mailclient.Role]bool{}
	for _, role := range mailclient.SyncedRoles {
		if ec.account.Folders[role] == nil {
			continue
		}
		if _, ok := ec.main.Config.modes[role]; !ok {
			continue
		}
		if fm := ec.meta().Folders[role]; fm != nil && fm.State.UIDNext == 0 {
			ec.firstSync[role] = true
		} else if fm != nil {
			ec.catchUp[role] = true
		}
	}
	ec.staging = newStagingState(len(ec.firstSync) > 0)
	return len(ec.firstSync) > 0 || len(ec.catchUp) > 0
}

func (ec *EmailClient) badCredentials(err error) {
	ec.login.BridgeState.Send(status.BridgeState{
		StateEvent: status.StateBadCredentials,
		Error:      "email-auth-failed",
		Message:    err.Error(),
	})
}

func (ec *EmailClient) syncFolderList(ctx context.Context) error {
	ec.metaLock.Lock()
	defer ec.metaLock.Unlock()
	meta := ec.meta()
	if meta.Folders == nil {
		meta.Folders = map[mailclient.Role]*FolderMeta{}
	}
	for role, fm := range meta.Folders {
		f := ec.account.Folders[role]
		if f == nil || f.Name != fm.Name {
			if err := ec.main.DB.DeleteFolder(ctx, ec.login.ID, string(role)); err != nil {
				return err
			}
			delete(meta.Folders, role)
		}
	}
	for role, f := range ec.account.Folders {
		if role == mailclient.RoleDrafts {
			continue
		}
		if meta.Folders[role] == nil {
			meta.Folders[role] = &FolderMeta{Name: f.Name}
		}
	}
	return ec.login.Save(ctx)
}

func (ec *EmailClient) IsLoggedIn() bool {
	return ec.meta().Credentials.Password != ""
}

func (ec *EmailClient) LogoutRemote(ctx context.Context) {
	ec.Disconnect()
}

func (ec *EmailClient) IsThisUser(ctx context.Context, userID networkid.UserID) bool {
	return ec.self.Matches(string(userID))
}

func (ec *EmailClient) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	addr := string(ghost.ID)
	if gm, ok := ghost.Metadata.(*GhostMetadata); ok && gm.Address != "" {
		addr = gm.Address
	}
	if ghost.Name != "" {
		return &bridgev2.UserInfo{Identifiers: []string{"mailto:" + addr}}, nil
	}
	name := ec.main.Config.FormatDisplayname("", addr)
	return &bridgev2.UserInfo{Identifiers: []string{"mailto:" + addr}, Name: &name}, nil
}
