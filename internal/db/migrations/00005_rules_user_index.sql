-- +goose Up
CREATE INDEX IF NOT EXISTS idx_rules_user_id ON rules(user_id);

-- +goose Down
DROP INDEX IF EXISTS idx_rules_user_id;
