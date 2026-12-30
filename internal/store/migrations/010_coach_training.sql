-- Training with a coach: in-person sessions where the coach records each
-- attendee. Attendees may have no account yet (uid is NULL until they use an
-- invite link or the coach opens an upload window for their email).
CREATE TABLE IF NOT EXISTS coach_sessions (
    id         BIGSERIAL PRIMARY KEY,
    title      TEXT NOT NULL,
    held_on    DATE NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS trainees (
    id         BIGSERIAL PRIMARY KEY,
    first_name TEXT NOT NULL,
    last_name  TEXT NOT NULL DEFAULT '',
    uid        TEXT REFERENCES users(uid) ON DELETE SET NULL,
    consent_at TIMESTAMPTZ,
    linked_at  TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS trainees_uid ON trainees (uid) WHERE uid IS NOT NULL;

-- One recorded talk: a video, or the voice only. The file lives in cloud
-- storage under object; feedback is what the coach approved, ai the draft.
CREATE TABLE IF NOT EXISTS coach_recordings (
    id               BIGSERIAL PRIMARY KEY,
    trainee_id       BIGINT NOT NULL REFERENCES trainees(id) ON DELETE CASCADE,
    session_id       BIGINT REFERENCES coach_sessions(id) ON DELETE SET NULL,
    kind             TEXT NOT NULL,             -- video or audio
    object           TEXT NOT NULL,
    content_type     TEXT NOT NULL,
    topic            TEXT NOT NULL DEFAULT '',
    uploaded_by      TEXT NOT NULL,             -- coach or trainee
    status           TEXT NOT NULL,             -- uploading, analysing, review, shared, failed
    error            TEXT NOT NULL DEFAULT '',
    duration_seconds DOUBLE PRECISION NOT NULL DEFAULT 0,
    ai               JSONB,
    feedback         JSONB,
    coach_note       TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    shared_at        TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS coach_recordings_trainee ON coach_recordings (trainee_id, created_at DESC);

-- Invite links. Only a hash of the code is kept.
CREATE TABLE IF NOT EXISTS trainee_invites (
    code_hash  TEXT PRIMARY KEY,
    trainee_id BIGINT NOT NULL REFERENCES trainees(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- A time the coach lets an attendee record or upload from their own phone.
CREATE TABLE IF NOT EXISTS upload_windows (
    id          BIGSERIAL PRIMARY KEY,
    trainee_id  BIGINT NOT NULL REFERENCES trainees(id) ON DELETE CASCADE,
    opens_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    closes_at   TIMESTAMPTZ NOT NULL,
    max_uploads INT NOT NULL,
    used        INT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS upload_windows_trainee ON upload_windows (trainee_id, closes_at DESC);

-- "Let my coach record me": signed-in people asking for an upload window.
CREATE TABLE IF NOT EXISTS coach_requests (
    uid        TEXT PRIMARY KEY REFERENCES users(uid) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
