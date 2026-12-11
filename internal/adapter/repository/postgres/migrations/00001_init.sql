-- +goose Up
-- Morgan core schema. All money is BIGINT in the account's minor unit
-- (IDR has no minor unit in practice, so 1 = Rp1). Never use floats for money.
--
-- Sign convention (double-entry, every transaction's postings sum to 0):
--   asset / investment accounts: positive balance = money you have
--   liability accounts (credit cards): negative balance = money you owe
--   expense accounts grow positive, income accounts grow negative
-- Examples:
--   coffee on Jenius CC     jenius-cc -42000      expense:food +42000
--   top up GoPay from Jago  jago -500000          gopay +500000
--   pay CC bill from BCA    bca -3000000          jenius-cc +3000000

CREATE TABLE accounts (
    id           BIGSERIAL PRIMARY KEY,
    code         TEXT NOT NULL UNIQUE,                -- 'jago', 'gopay', 'jenius-cc', 'expense:food'
    name         TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('asset', 'liability', 'investment', 'income', 'expense', 'equity')),
    institution  TEXT,                                -- 'Bank Jago', 'GoTo', 'Jenius (SMBC)'
    currency     TEXT NOT NULL DEFAULT 'IDR',
    archived_at  TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Credit card settings. Statement day and due offset drive the billing cycle.
CREATE TABLE credit_card_profiles (
    account_id       BIGINT PRIMARY KEY REFERENCES accounts (id),
    statement_day    SMALLINT NOT NULL CHECK (statement_day BETWEEN 1 AND 31),
    due_offset_days  SMALLINT NOT NULL CHECK (due_offset_days BETWEEN 1 AND 60),
    credit_limit     BIGINT,
    last4            TEXT
);

-- Files: e-statements (PDF/CSV), screenshots, receipts.
CREATE TABLE documents (
    id            BIGSERIAL PRIMARY KEY,
    kind          TEXT NOT NULL CHECK (kind IN ('statement', 'cc_statement', 'screenshot', 'receipt', 'other')),
    account_id    BIGINT REFERENCES accounts (id),
    period_start  DATE,
    period_end    DATE,
    file_path     TEXT NOT NULL,
    sha256        TEXT NOT NULL UNIQUE,
    parsed_json   JSONB,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- One row per billing cycle of a credit card.
-- amount_due / minimum_due come from the bank's statement (email or e-statement);
-- until it arrives the app shows the computed figure from postings.
CREATE TABLE credit_card_statements (
    id            BIGSERIAL PRIMARY KEY,
    account_id    BIGINT NOT NULL REFERENCES accounts (id),
    period_start  DATE NOT NULL,
    period_end    DATE NOT NULL,                      -- statement date
    due_date      DATE NOT NULL,
    amount_due    BIGINT,
    minimum_due   BIGINT,
    document_id   BIGINT REFERENCES documents (id),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (account_id, period_end)
);

-- Raw inbound messages (emails forwarded to the finance inbox). Kept forever so
-- parsers can be re-run when they improve.
CREATE TABLE inbound_messages (
    id            BIGSERIAL PRIMARY KEY,
    source        TEXT NOT NULL,                      -- 'email'
    external_id   TEXT NOT NULL,                      -- Gmail message id / Message-ID header
    sender        TEXT NOT NULL,
    subject       TEXT NOT NULL,
    received_at   TIMESTAMPTZ NOT NULL,
    body_text     TEXT NOT NULL DEFAULT '',
    body_html     TEXT NOT NULL DEFAULT '',
    parse_status  TEXT NOT NULL DEFAULT 'pending'
                  CHECK (parse_status IN ('pending', 'parsed', 'ignored', 'unknown_sender', 'needs_review', 'failed')),
    parser        TEXT,
    parse_error   TEXT,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (source, external_id)
);

CREATE TABLE transactions (
    id                  BIGSERIAL PRIMARY KEY,
    occurred_at         TIMESTAMPTZ NOT NULL,
    description         TEXT NOT NULL,
    merchant            TEXT,
    category            TEXT,
    kind                TEXT NOT NULL CHECK (kind IN ('expense', 'income', 'transfer', 'cc_payment', 'opening', 'adjustment')),
    source              TEXT NOT NULL CHECK (source IN ('email', 'mcp', 'statement', 'manual', 'import', 'telegram')),
    status              TEXT NOT NULL DEFAULT 'confirmed' CHECK (status IN ('pending', 'confirmed', 'void')),
    external_ref        TEXT,                         -- bank reference number when the email has one
    inbound_message_id  BIGINT REFERENCES inbound_messages (id),
    idempotency_key     TEXT UNIQUE,                  -- 'email:<inbound id>', MCP client key, ...
    note                TEXT,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX transactions_occurred_at_idx ON transactions (occurred_at DESC);

CREATE TABLE postings (
    id              BIGSERIAL PRIMARY KEY,
    transaction_id  BIGINT NOT NULL REFERENCES transactions (id) ON DELETE CASCADE,
    account_id      BIGINT NOT NULL REFERENCES accounts (id),
    amount          BIGINT NOT NULL CHECK (amount <> 0),
    memo            TEXT
);
CREATE INDEX postings_account_idx ON postings (account_id);
CREATE INDEX postings_transaction_idx ON postings (transaction_id);

-- Enforce double-entry at commit time: every transaction's postings sum to 0
-- and it has at least two of them.
-- +goose StatementBegin
CREATE FUNCTION check_transaction_balanced() RETURNS trigger AS $$
DECLARE
    tx_id  BIGINT;
    total  BIGINT;
    n      INT;
BEGIN
    IF TG_OP = 'DELETE' THEN tx_id := OLD.transaction_id; ELSE tx_id := NEW.transaction_id; END IF;
    IF NOT EXISTS (SELECT 1 FROM transactions WHERE id = tx_id) THEN
        RETURN NULL; -- transaction deleted (cascade)
    END IF;
    SELECT COALESCE(SUM(amount), 0), COUNT(*) INTO total, n FROM postings WHERE transaction_id = tx_id;
    IF n < 2 OR total <> 0 THEN
        RAISE EXCEPTION 'transaction % is unbalanced: % postings, sum %', tx_id, n, total;
    END IF;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER postings_balanced
    AFTER INSERT OR UPDATE OR DELETE ON postings
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_transaction_balanced();

-- "Per 30 Nov, Jago's real balance was 4.250.000" (from an e-statement, a
-- screenshot or typed by hand). Computed balance is compared against these.
CREATE TABLE balance_assertions (
    id           BIGSERIAL PRIMARY KEY,
    account_id   BIGINT NOT NULL REFERENCES accounts (id),
    as_of        TIMESTAMPTZ NOT NULL,
    balance      BIGINT NOT NULL,
    source       TEXT NOT NULL CHECK (source IN ('statement', 'screenshot', 'manual', 'email')),
    document_id  BIGINT REFERENCES documents (id),
    note         TEXT,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX balance_assertions_account_idx ON balance_assertions (account_id, as_of DESC);

-- Order detail emails (Shopee, Tokopedia, Grab...). These never create postings:
-- they enrich the bank/CC transaction that actually moved the money, so the
-- same purchase is never counted twice.
CREATE TABLE merchant_orders (
    id                      BIGSERIAL PRIMARY KEY,
    merchant                TEXT NOT NULL,            -- 'shopee'
    order_ref               TEXT NOT NULL,
    ordered_at              TIMESTAMPTZ NOT NULL,
    total                   BIGINT NOT NULL,
    payment_hint            TEXT,                     -- 'BCA Credit Card', 'ShopeePay'...
    items                   JSONB NOT NULL DEFAULT '[]',
    inbound_message_id      BIGINT REFERENCES inbound_messages (id),
    matched_transaction_id  BIGINT REFERENCES transactions (id),
    match_status            TEXT NOT NULL DEFAULT 'unmatched'
                            CHECK (match_status IN ('unmatched', 'suggested', 'confirmed', 'rejected')),
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (merchant, order_ref)
);

-- Investments: market value moves on its own, so we snapshot it.
CREATE TABLE holdings (
    id          BIGSERIAL PRIMARY KEY,
    account_id  BIGINT NOT NULL REFERENCES accounts (id),
    symbol      TEXT NOT NULL,
    quantity    NUMERIC(28, 8) NOT NULL,
    avg_cost    BIGINT,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (account_id, symbol)
);

CREATE TABLE valuations (
    id            BIGSERIAL PRIMARY KEY,
    account_id    BIGINT NOT NULL REFERENCES accounts (id),
    as_of         TIMESTAMPTZ NOT NULL,
    market_value  BIGINT NOT NULL,
    source        TEXT NOT NULL DEFAULT 'manual',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- MCP preview -> confirm. Tokens live in the DB so a restart doesn't lose them.
CREATE TABLE pending_actions (
    token        TEXT PRIMARY KEY,
    action       TEXT NOT NULL,
    payload      JSONB NOT NULL,
    expires_at   TIMESTAMPTZ NOT NULL,
    consumed_at  TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- One-way mirror to Google Sheets (and anything else later).
CREATE TABLE sync_outbox (
    id               BIGSERIAL PRIMARY KEY,
    entity           TEXT NOT NULL,                   -- 'transaction', 'balance_assertion', ...
    entity_id        BIGINT NOT NULL,
    op               TEXT NOT NULL CHECK (op IN ('upsert', 'delete')),
    target           TEXT NOT NULL DEFAULT 'sheets',
    attempts         INT NOT NULL DEFAULT 0,
    last_error       TEXT,
    next_attempt_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at          TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX sync_outbox_due_idx ON sync_outbox (next_attempt_at) WHERE done_at IS NULL;

-- Starter chart of accounts. Edit freely; codes are what parsers and MCP use.
INSERT INTO accounts (code, name, kind, institution) VALUES
    ('jago',                 'Bank Jago',           'asset',      'Bank Jago'),
    ('bca',                  'BCA',                 'asset',      'BCA'),
    ('gopay',                'GoPay',               'asset',      'GoTo'),
    ('cash',                 'Cash',                'asset',      NULL),
    ('jenius-cc',            'Jenius Credit Card',  'liability',  'Jenius'),
    ('bca-cc',               'BCA Credit Card',     'liability',  'BCA'),
    ('stockbit',             'Stockbit',            'investment', 'Stockbit'),
    ('bibit',                'Bibit',               'investment', 'Bibit'),
    ('bybit',                'Bybit',               'investment', 'Bybit'),
    ('equity:opening',       'Opening balances',    'equity',     NULL),
    ('income:salary',        'Salary',              'income',     NULL),
    ('income:other',         'Other income',        'income',     NULL),
    ('expense:food',         'Food',                'expense',    NULL),
    ('expense:groceries',    'Groceries',           'expense',    NULL),
    ('expense:mobility',     'Mobility',            'expense',    NULL),
    ('expense:shopping',     'Shopping',            'expense',    NULL),
    ('expense:subscription', 'Subscriptions',       'expense',    NULL),
    ('expense:bills',        'Bills',               'expense',    NULL),
    ('expense:fees',         'Bank fees & interest','expense',    NULL),
    ('expense:uncategorized','Uncategorized',       'expense',    NULL);

-- +goose Down
DROP TABLE sync_outbox, pending_actions, valuations, holdings, merchant_orders,
    balance_assertions, postings, transactions, inbound_messages,
    credit_card_statements, documents, credit_card_profiles, accounts;
DROP FUNCTION check_transaction_balanced();
