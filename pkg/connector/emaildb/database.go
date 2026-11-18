package emaildb

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/rs/zerolog"
	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/ascimov-hq/email/pkg/connector/emaildb/upgrades"
)

type Database struct {
	*dbutil.Database
	BridgeID networkid.BridgeID
}

func New(bridgeID networkid.BridgeID, db *dbutil.Database, log zerolog.Logger) *Database {
	return &Database{
		Database: db.Child("email_version", upgrades.Table, dbutil.ZeroLogger(log)),
		BridgeID: bridgeID,
	}
}

type UID struct {
	LoginID     networkid.UserLoginID
	Folder      string
	UIDValidity uint32
	UID         uint32
	MessageID   networkid.MessageID
	Space       string
	Seen        bool
	Flags       []string
	GmailMsgID  uint64
}

const uidColumns = "user_login_id, folder, uid_validity, uid, message_id, space, seen, flags, gmail_msgid"

func scanUID(row dbutil.Scannable) (*UID, error) {
	var u UID
	var flags string
	var gmail sql.NullInt64
	err := row.Scan(&u.LoginID, &u.Folder, &u.UIDValidity, &u.UID, &u.MessageID, &u.Space, &u.Seen, &flags, &gmail)
	if err != nil {
		return nil, err
	}
	if flags != "" {
		u.Flags = strings.Split(flags, " ")
	}
	u.GmailMsgID = uint64(gmail.Int64)
	return &u, nil
}

func (db *Database) collect(ctx context.Context, query string, args ...any) ([]*UID, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*UID
	for rows.Next() {
		u, err := scanUID(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (db *Database) PutUID(ctx context.Context, u *UID) error {
	var gmail sql.NullInt64
	if u.GmailMsgID != 0 {
		gmail = sql.NullInt64{Int64: int64(u.GmailMsgID), Valid: true}
	}
	_, err := db.Exec(ctx, `
		INSERT INTO email_uid (bridge_id, `+uidColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (bridge_id, user_login_id, folder, uid_validity, uid) DO UPDATE
		SET message_id=excluded.message_id, space=excluded.space, seen=excluded.seen, flags=excluded.flags, gmail_msgid=excluded.gmail_msgid
	`, db.BridgeID, u.LoginID, u.Folder, u.UIDValidity, u.UID, u.MessageID, u.Space, u.Seen, strings.Join(u.Flags, " "), gmail)
	return err
}

func (db *Database) GetUID(ctx context.Context, login networkid.UserLoginID, folder string, uidValidity, uid uint32) (*UID, error) {
	row := db.QueryRow(ctx, `SELECT `+uidColumns+` FROM email_uid WHERE bridge_id=$1 AND user_login_id=$2 AND folder=$3 AND uid_validity=$4 AND uid=$5`,
		db.BridgeID, login, folder, uidValidity, uid)
	u, err := scanUID(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

func (db *Database) KnownUIDs(ctx context.Context, login networkid.UserLoginID, folder string, uidValidity uint32) ([]uint32, error) {
	rows, err := db.Query(ctx, `SELECT uid FROM email_uid WHERE bridge_id=$1 AND user_login_id=$2 AND folder=$3 AND uid_validity=$4 ORDER BY uid`,
		db.BridgeID, login, folder, uidValidity)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uint32
	for rows.Next() {
		var uid uint32
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, uid)
	}
	return out, rows.Err()
}

func (db *Database) DeleteUID(ctx context.Context, login networkid.UserLoginID, folder string, uidValidity, uid uint32) error {
	_, err := db.Exec(ctx, `DELETE FROM email_uid WHERE bridge_id=$1 AND user_login_id=$2 AND folder=$3 AND uid_validity=$4 AND uid=$5`,
		db.BridgeID, login, folder, uidValidity, uid)
	return err
}

func (db *Database) DeleteFolder(ctx context.Context, login networkid.UserLoginID, folder string) error {
	_, err := db.Exec(ctx, `DELETE FROM email_uid WHERE bridge_id=$1 AND user_login_id=$2 AND folder=$3`, db.BridgeID, login, folder)
	return err
}

func (db *Database) MessageIDByGmailID(ctx context.Context, login networkid.UserLoginID, gmailMsgID uint64) (networkid.MessageID, error) {
	var msgID networkid.MessageID
	err := db.QueryRow(ctx, `SELECT message_id FROM email_uid WHERE bridge_id=$1 AND user_login_id=$2 AND gmail_msgid=$3 LIMIT 1`,
		db.BridgeID, login, int64(gmailMsgID)).Scan(&msgID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return msgID, err
}

func (db *Database) CopiesOf(ctx context.Context, login networkid.UserLoginID, msgID networkid.MessageID) ([]*UID, error) {
	return db.collect(ctx, `SELECT `+uidColumns+` FROM email_uid WHERE bridge_id=$1 AND user_login_id=$2 AND message_id=$3`,
		db.BridgeID, login, msgID)
}

func (db *Database) ThreadCopies(ctx context.Context, portal networkid.PortalKey) ([]*UID, error) {
	return db.collect(ctx, `
		SELECT u.user_login_id, u.folder, u.uid_validity, u.uid, u.message_id, u.space, u.seen, u.flags, u.gmail_msgid
		FROM email_uid u
		JOIN message m ON m.bridge_id=u.bridge_id AND m.room_receiver=u.user_login_id AND m.id=u.message_id AND m.part_id=''
		WHERE u.bridge_id=$1 AND u.user_login_id=$2 AND m.room_id=$3
	`, db.BridgeID, portal.Receiver, portal.ID)
}

func (db *Database) AddressOwner(ctx context.Context, address string) (string, networkid.UserLoginID, error) {
	var owner string
	var loginID networkid.UserLoginID
	err := db.QueryRow(ctx, `SELECT user_mxid, id FROM user_login WHERE bridge_id=$1 AND remote_name=$2 LIMIT 1`, db.BridgeID, address).Scan(&owner, &loginID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return owner, loginID, err
}
