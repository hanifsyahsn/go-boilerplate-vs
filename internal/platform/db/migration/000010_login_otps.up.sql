-- login_otps are the pending second steps of a login (decision 0023): the right password opens a challenge, the
-- 6-digit code sent by email closes it. Only hashes are stored: the challenge token's SHA-256, and the code's
-- SHA-256 keyed by the plain challenge token (never stored), so a leaked table can't be walked through the 10^6
-- codes. A challenge ends once (ended_at + end_reason); a live one is unended and unexpired.
CREATE TABLE login_otps
(
    id                   uuid PRIMARY KEY,
    user_id              bigint      NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    challenge_token_hash varchar     NOT NULL,
    code_hash            varchar     NOT NULL,
    trust_device         boolean     NOT NULL,
    attempts             integer     NOT NULL DEFAULT 0,
    resend_count         integer     NOT NULL DEFAULT 0,
    last_sent_at         timestamptz NOT NULL DEFAULT now(),
    expires_at           timestamptz NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    ended_at             timestamptz,
    end_reason           varchar(32)
        CONSTRAINT login_otps_end_reason_check
            CHECK (end_reason IN ('verified', 'superseded', 'too_many_attempts', 'password_changed', 'password_reset')),
    CONSTRAINT login_otps_ended_check CHECK ((ended_at IS NULL) = (end_reason IS NULL))
);

CREATE UNIQUE INDEX login_otps_challenge_token_hash_key ON login_otps (challenge_token_hash);
-- A new login ends the user's live challenges.
CREATE INDEX login_otps_user_live_idx ON login_otps (user_id) WHERE ended_at IS NULL;
-- The cleanup worker deletes expired challenges.
CREATE INDEX login_otps_expires_at_idx ON login_otps (expires_at);
