-- +goose Up
ALTER TABLE transactions DROP CONSTRAINT transactions_source_check;
ALTER TABLE transactions ADD CONSTRAINT transactions_source_check
    CHECK (source IN ('email', 'mcp', 'rpc', 'statement', 'manual', 'import', 'telegram'));

-- +goose Down
ALTER TABLE transactions DROP CONSTRAINT transactions_source_check;
ALTER TABLE transactions ADD CONSTRAINT transactions_source_check
    CHECK (source IN ('email', 'mcp', 'statement', 'manual', 'import', 'telegram'));
