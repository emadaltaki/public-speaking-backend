-- Recording opened for everyone with an account, for a few hours. What they
-- send goes to the session the coach picked.
CREATE TABLE IF NOT EXISTS coach_open_calls (
    id          BIGSERIAL PRIMARY KEY,
    session_id  BIGINT NOT NULL REFERENCES coach_sessions(id) ON DELETE CASCADE,
    opens_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    closes_at   TIMESTAMPTZ NOT NULL,
    max_uploads INT NOT NULL -- for each person
);
-- Each person who takes part gets their own upload window under it.
ALTER TABLE upload_windows ADD COLUMN IF NOT EXISTS open_call_id BIGINT REFERENCES coach_open_calls(id) ON DELETE CASCADE;
CREATE UNIQUE INDEX IF NOT EXISTS upload_windows_open_call ON upload_windows (open_call_id, trainee_id) WHERE open_call_id IS NOT NULL;
