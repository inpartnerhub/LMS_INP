-- +goose Up
-- External sign-in identities linked to LMS accounts (ADR-013 stage 2 / Issue #83).
-- An account is recognised by the provider's stable subject, never by email:
-- the LMS does not verify email ownership.

CREATE TABLE user_identities (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    subject TEXT NOT NULL,
    -- Provider email when linked. Display only, never used to find an account.
    email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_user_identities_provider_subject UNIQUE (provider, subject),
    CONSTRAINT uq_user_identities_user_provider UNIQUE (user_id, provider),
    CONSTRAINT chk_user_identities_provider CHECK (provider IN ('google')),
    CONSTRAINT chk_user_identities_subject CHECK (BTRIM(subject) <> '' AND LENGTH(subject) <= 255)
);

-- +goose Down
DROP TABLE IF EXISTS user_identities;
