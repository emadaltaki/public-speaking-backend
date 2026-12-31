-- The session an attendee's own-phone recordings belong to, picked by the
-- coach when opening the window. NULL is no session.
ALTER TABLE upload_windows ADD COLUMN IF NOT EXISTS session_id BIGINT REFERENCES coach_sessions(id) ON DELETE SET NULL;
