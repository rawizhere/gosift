-- name: CreateUser :exec
INSERT OR IGNORE INTO users (user_id, username, first_name, chat_id)
VALUES (?, ?, ?, ?);

-- name: CreateRule :exec
INSERT INTO rules (user_id, chat_id, store, query, category, city, min_price, max_price)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: ListRulesByUser :many
SELECT * FROM rules WHERE user_id = ? ORDER BY id;

-- name: ListRulesByUserInChat :many
SELECT * FROM rules WHERE user_id = ? AND chat_id = ? ORDER BY id;

-- name: ListEnabledRules :many
SELECT * FROM rules WHERE enabled = 1 ORDER BY id;

-- name: GetRule :one
SELECT * FROM rules WHERE id = ? AND user_id = ?;

-- name: UpdateRule :exec
UPDATE rules SET query = ?, category = ?, city = ?, min_price = ?, max_price = ?, updated_at = datetime('now')
WHERE id = ? AND user_id = ?;

-- name: SetRuleEnabled :execrows
UPDATE rules SET enabled = ?, updated_at = datetime('now') WHERE id = ? AND user_id = ?;

-- name: DeleteRule :execrows
DELETE FROM rules WHERE id = ? AND user_id = ?;

-- name: UpsertDialogState :exec
INSERT INTO dialog_state (chat_id, user_id, state, data, updated_at)
VALUES (?, ?, ?, ?, datetime('now'))
ON CONFLICT(chat_id, user_id) DO UPDATE SET state = excluded.state, data = excluded.data, updated_at = datetime('now');

-- name: GetDialogState :one
SELECT chat_id, user_id, state, data, updated_at FROM dialog_state WHERE chat_id = ? AND user_id = ?;

-- name: DeleteDialogState :exec
DELETE FROM dialog_state WHERE chat_id = ? AND user_id = ?;

-- name: GetSentOffer :one
SELECT last_price FROM sent_offers WHERE chat_id = ? AND offer_key = ?;

-- name: UpsertSentOffer :exec
INSERT INTO sent_offers (chat_id, offer_key, last_price, last_seen_at)
VALUES (?, ?, ?, datetime('now'))
ON CONFLICT(chat_id, offer_key) DO UPDATE SET last_price = excluded.last_price, last_seen_at = datetime('now');

-- name: TouchSentOffer :exec
UPDATE sent_offers SET last_seen_at = datetime('now') WHERE chat_id = ? AND offer_key = ?;

-- name: PruneSentOffers :execrows
DELETE FROM sent_offers
WHERE rowid IN (
    SELECT so.rowid FROM sent_offers AS so WHERE so.last_seen_at < ? LIMIT ?
);

-- name: UpsertPendingNotification :exec
INSERT INTO pending_notifications (chat_id, offer_key, price, offer_json, attempts, next_attempt_at, created_at)
VALUES (?, ?, ?, ?, 0, datetime('now'), datetime('now'))
ON CONFLICT(chat_id, offer_key) DO UPDATE SET
    price = excluded.price,
    offer_json = excluded.offer_json,
    attempts = 0,
    next_attempt_at = datetime('now')
WHERE pending_notifications.price <> excluded.price;

-- name: ListDuePendingNotifications :many
SELECT chat_id, offer_key, price, offer_json, attempts, next_attempt_at, created_at
FROM pending_notifications
WHERE next_attempt_at <= ?
ORDER BY chat_id, created_at
LIMIT ?;

-- name: DeletePendingNotification :exec
DELETE FROM pending_notifications WHERE chat_id = ? AND offer_key = ?;

-- name: BumpPendingNotification :exec
UPDATE pending_notifications
SET attempts = attempts + 1, next_attempt_at = ?
WHERE chat_id = ? AND offer_key = ?;

-- name: GetScanCheckpoint :one
SELECT watermark FROM scan_checkpoints WHERE scope_key = ?;

-- name: UpsertScanCheckpoint :exec
INSERT INTO scan_checkpoints (scope_key, watermark, updated_at)
VALUES (?, ?, datetime('now'))
ON CONFLICT(scope_key) DO UPDATE SET watermark = excluded.watermark, updated_at = datetime('now');
