-- +goose Up
ALTER TABLE sent_offers ADD COLUMN last_seen_at TEXT NOT NULL DEFAULT '';
UPDATE sent_offers SET last_seen_at = datetime('now') WHERE last_seen_at = '';
CREATE INDEX IF NOT EXISTS idx_sent_offers_last_seen_at ON sent_offers(last_seen_at);

CREATE TABLE pending_notifications (
    chat_id INTEGER NOT NULL,
    offer_key TEXT NOT NULL,
    price TEXT NOT NULL,
    offer_json TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT NOT NULL DEFAULT (datetime('now')),
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (chat_id, offer_key)
);
CREATE INDEX IF NOT EXISTS idx_pending_notifications_due ON pending_notifications(next_attempt_at, chat_id);

CREATE TABLE scan_checkpoints (
    scope_key TEXT PRIMARY KEY,
    watermark TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE dialog_state_new (
    chat_id INTEGER NOT NULL,
    user_id INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    data TEXT,
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (chat_id, user_id)
);
INSERT INTO dialog_state_new (chat_id, user_id, state, data, updated_at)
SELECT chat_id, chat_id, state, data, updated_at FROM dialog_state;
DROP TABLE dialog_state;
ALTER TABLE dialog_state_new RENAME TO dialog_state;

-- +goose Down
CREATE TABLE dialog_state_old (
    chat_id INTEGER PRIMARY KEY,
    state TEXT NOT NULL,
    data TEXT,
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);
INSERT OR IGNORE INTO dialog_state_old (chat_id, state, data, updated_at)
SELECT chat_id, state, data, updated_at FROM dialog_state;
DROP TABLE dialog_state;
ALTER TABLE dialog_state_old RENAME TO dialog_state;

DROP TABLE IF EXISTS scan_checkpoints;
DROP INDEX IF EXISTS idx_pending_notifications_due;
DROP TABLE IF EXISTS pending_notifications;
DROP INDEX IF EXISTS idx_sent_offers_last_seen_at;
ALTER TABLE sent_offers DROP COLUMN last_seen_at;
