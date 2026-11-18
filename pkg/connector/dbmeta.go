package connector

import (
	"time"

	"maunium.net/go/mautrix/bridgev2/database"

	"github.com/ascimov-hq/email/pkg/mailclient"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

func (ec *EmailConnector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		Portal: func() any {
			return &PortalMetadata{}
		},
		Message: func() any {
			return &MessageMetadata{}
		},
		Ghost: func() any {
			return &GhostMetadata{}
		},
		UserLogin: func() any {
			return &UserLoginMetadata{}
		},
	}
}

type FolderMeta struct {
	Name  string                 `json:"name"`
	State mailclient.FolderState `json:"state"`
}

type UserLoginMetadata struct {
	Credentials mailclient.Credentials              `json:"credentials"`
	Folders     map[mailclient.Role]*FolderMeta     `json:"folders,omitempty"`
}

type PortalMetadata struct {
	Folder        mailclient.Role   `json:"folder,omitempty"`
	RootMessageID string            `json:"root_message_id,omitempty"`
	Subject       string            `json:"subject,omitempty"`
	HasRoot       bool              `json:"has_root,omitempty"`
	Spaces        []mailclient.Role `json:"spaces,omitempty"`
}

type MessageMetadata struct {
	MessageID  string            `json:"message_id,omitempty"`
	From       *msgconv.Address  `json:"from,omitempty"`
	ReplyTo    []msgconv.Address `json:"reply_to,omitempty"`
	To         []msgconv.Address `json:"to,omitempty"`
	Cc         []msgconv.Address `json:"cc,omitempty"`
	Date       time.Time         `json:"date,omitzero"`
	Subject    string            `json:"subject,omitempty"`
	References []string          `json:"references,omitempty"`
	GmailMsgID uint64            `json:"gmail_msgid,omitempty"`
	DraftSent  bool              `json:"draft_sent,omitempty"`
}

type GhostMetadata struct {
	Address string `json:"address,omitempty"`
}
