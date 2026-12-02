CREATE TABLE IF NOT EXISTS accounts (
    id TEXT PRIMARY KEY CHECK (length(id) = 32),
    owner_id TEXT NOT NULL,
    balance_paise INTEGER NOT NULL DEFAULT 0 CHECK (balance_paise >= 0),
    created_at TEXT NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS operations (
    id TEXT PRIMARY KEY CHECK (length(id) = 32),
    kind TEXT NOT NULL CHECK (kind IN ('deposit', 'transfer')),
    from_account_id TEXT REFERENCES accounts(id),
    to_account_id TEXT NOT NULL REFERENCES accounts(id),
    amount_paise INTEGER NOT NULL CHECK (amount_paise > 0),
    created_at TEXT NOT NULL,
    CHECK ((kind = 'deposit' AND from_account_id IS NULL)
        OR (kind = 'transfer' AND from_account_id IS NOT NULL AND from_account_id <> to_account_id))
) STRICT;

CREATE TABLE IF NOT EXISTS idempotency (
    principal_id TEXT NOT NULL,
    key TEXT NOT NULL CHECK (length(key) BETWEEN 1 AND 128),
    fingerprint TEXT NOT NULL,
    response_body TEXT NOT NULL CHECK (json_valid(response_body)),
    created_at TEXT NOT NULL,
    PRIMARY KEY (principal_id, key)
) STRICT;

PRAGMA user_version = 1;
