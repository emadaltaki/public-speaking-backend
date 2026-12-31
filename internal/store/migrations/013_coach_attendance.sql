-- Who came to each session, whether or not they recorded a talk there.
CREATE TABLE IF NOT EXISTS coach_attendance (
    session_id BIGINT NOT NULL REFERENCES coach_sessions(id) ON DELETE CASCADE,
    trainee_id BIGINT NOT NULL REFERENCES trainees(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, trainee_id)
);
CREATE INDEX IF NOT EXISTS coach_attendance_trainee ON coach_attendance (trainee_id);
INSERT INTO coach_attendance (session_id, trainee_id)
    SELECT DISTINCT session_id, trainee_id FROM coach_recordings WHERE session_id IS NOT NULL
    ON CONFLICT DO NOTHING;
