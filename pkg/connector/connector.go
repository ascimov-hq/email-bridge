package connector

import (
	"context"

	"github.com/google/uuid"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/ascimov-hq/email/pkg/connector/emaildb"
)

type EmailConnector struct {
	Bridge *bridgev2.Bridge
	Config Config
	DB     *emaildb.Database

	requests requestLog
}

var (
	_ bridgev2.NetworkConnector               = (*EmailConnector)(nil)
	_ bridgev2.TransactionIDGeneratingNetwork = (*EmailConnector)(nil)
)

func (ec *EmailConnector) Init(bridge *bridgev2.Bridge) {
	ec.Bridge = bridge
	ec.DB = emaildb.New(bridge.ID, bridge.DB.Database, bridge.Log.With().Str("db_section", "email").Logger())
	ec.registerCommands()
	ec.registerRequestHandler(bridge)
}

func (ec *EmailConnector) Start(ctx context.Context) error {
	if err := ec.DB.Upgrade(ctx); err != nil {
		return bridgev2.DBUpgradeError{Err: err, Section: "email"}
	}
	ec.installCommandWrapper()
	return nil
}

func (ec *EmailConnector) LoadUserLogin(ctx context.Context, login *bridgev2.UserLogin) error {
	login.Client = NewEmailClient(ec, login)
	return nil
}

func (ec *EmailConnector) GetName() bridgev2.BridgeName {
	return bridgev2.BridgeName{
		DisplayName:      "Email",
		NetworkURL:       "https://intbox.ai",
		NetworkID:        "email",
		BeeperBridgeType: "email",
		DefaultPort:      29360,
	}
}

func (ec *EmailConnector) GetBridgeInfoVersion() (info, capabilities int) {
	return 1, 1
}

func (ec *EmailConnector) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return &bridgev2.NetworkGeneralCapabilities{}
}

func (ec *EmailConnector) GenerateTransactionID(userID id.UserID, roomID id.RoomID, eventType event.Type) networkid.RawTransactionID {
	return networkid.RawTransactionID(uuid.NewString())
}
