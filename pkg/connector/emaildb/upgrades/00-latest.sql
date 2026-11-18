-- v0 -> v1: Latest revision

CREATE TABLE email_uid (
    bridge_id     TEXT    NOT NULL,
    user_login_id TEXT    NOT NULL,
    folder        TEXT    NOT NULL,
    uid_validity  BIGINT  NOT NULL,
    uid           BIGINT  NOT NULL,
    message_id    TEXT    NOT NULL,
    space         TEXT    NOT NULL,
    seen          BOOLEAN NOT NULL DEFAULT false,
    flags         TEXT    NOT NULL DEFAULT '',
    gmail_msgid   BIGINT,

    PRIMARY KEY (bridge_id, user_login_id, folder, uid_validity, uid),
    CONSTRAINT email_uid_user_login_fkey FOREIGN KEY (bridge_id, user_login_id)
        REFERENCES user_login (bridge_id, id) ON UPDATE CASCADE ON DELETE CASCADE
);

CREATE INDEX email_uid_message_idx ON email_uid (bridge_id, user_login_id, message_id);
CREATE INDEX email_uid_gmail_idx ON email_uid (bridge_id, user_login_id, gmail_msgid);
