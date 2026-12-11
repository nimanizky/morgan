-- +goose Up
INSERT INTO accounts (code, name, kind, institution) VALUES ('jenius', 'Jenius', 'asset', 'Jenius')
ON CONFLICT (code) DO NOTHING;

-- +goose Down
DELETE FROM accounts WHERE code = 'jenius';
