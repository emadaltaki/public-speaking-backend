package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *Postgres) AddCoachSession(ctx context.Context, title, heldOn string) (CoachSession, error) {
	var s CoachSession
	var held time.Time
	err := p.pool.QueryRow(ctx, `
		INSERT INTO coach_sessions (title, held_on) VALUES ($1, $2::date)
		RETURNING id, title, held_on, created_at`, title, heldOn).Scan(&s.ID, &s.Title, &held, &s.CreatedAt)
	s.HeldOn = held.Format("2006-01-02")
	return s, err
}

func (p *Postgres) ListCoachSessions(ctx context.Context) ([]CoachSession, error) {
	rows, err := p.pool.Query(ctx, `SELECT id, title, held_on, created_at FROM coach_sessions ORDER BY held_on DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CoachSession{}
	for rows.Next() {
		var s CoachSession
		var held time.Time
		if err := rows.Scan(&s.ID, &s.Title, &held, &s.CreatedAt); err != nil {
			return nil, err
		}
		s.HeldOn = held.Format("2006-01-02")
		out = append(out, s)
	}
	return out, rows.Err()
}

const traineeCols = `id, first_name, last_name, COALESCE(uid, ''), linked_at, created_at`

func (p *Postgres) AddAttendance(ctx context.Context, sessionID, traineeID int64) error {
	_, err := p.pool.Exec(ctx, `INSERT INTO coach_attendance (session_id, trainee_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, sessionID, traineeID)
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) && pgErr.SQLState() == "23503" { // unknown trainee or session
		return ErrNotFound
	}
	return err
}

func (p *Postgres) RemoveAttendance(ctx context.Context, sessionID, traineeID int64) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM coach_attendance WHERE session_id = $1 AND trainee_id = $2`, sessionID, traineeID)
	return err
}

func (p *Postgres) ListAttendance(ctx context.Context, traineeID int64) ([]Attendance, error) {
	rows, err := p.pool.Query(ctx, `SELECT session_id, trainee_id FROM coach_attendance WHERE $1 = 0 OR trainee_id = $1 ORDER BY created_at`, traineeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Attendance])
}

func scanTrainee(row pgx.Row) (Trainee, error) {
	var t Trainee
	err := row.Scan(&t.ID, &t.FirstName, &t.LastName, &t.UID, &t.LinkedAt, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

func isUniqueViolation(err error) bool {
	var pgErr interface{ SQLState() string }
	return errors.As(err, &pgErr) && pgErr.SQLState() == "23505"
}

func (p *Postgres) AddTrainee(ctx context.Context, t Trainee) (Trainee, error) {
	out, err := scanTrainee(p.pool.QueryRow(ctx, `
		INSERT INTO trainees (first_name, last_name, uid, linked_at)
		VALUES ($1, $2, NULLIF($3, ''), CASE WHEN $3 = '' THEN NULL ELSE now() END)
		RETURNING `+traineeCols, t.FirstName, t.LastName, t.UID))
	if isUniqueViolation(err) {
		return Trainee{}, ErrConflict
	}
	return out, err
}

func (p *Postgres) ListTrainees(ctx context.Context) ([]Trainee, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+traineeCols+` FROM trainees ORDER BY lower(first_name || ' ' || last_name), id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Trainee{}
	for rows.Next() {
		t, err := scanTrainee(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (p *Postgres) GetTrainee(ctx context.Context, id int64) (Trainee, error) {
	return scanTrainee(p.pool.QueryRow(ctx, `SELECT `+traineeCols+` FROM trainees WHERE id = $1`, id))
}

func (p *Postgres) GetTraineeByUID(ctx context.Context, uid string) (Trainee, error) {
	if uid == "" {
		return Trainee{}, ErrNotFound
	}
	return scanTrainee(p.pool.QueryRow(ctx, `SELECT `+traineeCols+` FROM trainees WHERE uid = $1`, uid))
}

func (p *Postgres) UpdateTrainee(ctx context.Context, id int64, upd TraineeUpdate) (Trainee, error) {
	return scanTrainee(p.pool.QueryRow(ctx, `
		UPDATE trainees SET
			first_name = COALESCE($2, first_name),
			last_name = COALESCE($3, last_name)
		WHERE id = $1
		RETURNING `+traineeCols, id, upd.FirstName, upd.LastName))
}

func (p *Postgres) DeleteTrainee(ctx context.Context, id int64) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM trainees WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (p *Postgres) LinkTrainee(ctx context.Context, id int64, uid string) (Trainee, error) {
	var out Trainee
	err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		t, err := scanTrainee(tx.QueryRow(ctx, `SELECT `+traineeCols+` FROM trainees WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if t.UID == uid {
			out = t
			return nil
		}
		if t.UID != "" {
			return ErrConflict
		}
		other, err := scanTrainee(tx.QueryRow(ctx, `SELECT `+traineeCols+` FROM trainees WHERE uid = $1 FOR UPDATE`, uid))
		switch {
		case errors.Is(err, ErrNotFound):
			out, err = scanTrainee(tx.QueryRow(ctx, `
				UPDATE trainees SET uid = $2, linked_at = now() WHERE id = $1 RETURNING `+traineeCols, id, uid))
			return err
		case err != nil:
			return err
		}
		// The account already has a profile: move this one's recordings
		// and sessions there and drop this one.
		if _, err := tx.Exec(ctx, `UPDATE coach_recordings SET trainee_id = $2 WHERE trainee_id = $1`, id, other.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO coach_attendance (session_id, trainee_id)
			SELECT session_id, $2 FROM coach_attendance WHERE trainee_id = $1 ON CONFLICT DO NOTHING`, id, other.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM trainees WHERE id = $1`, id); err != nil {
			return err
		}
		out = other
		return nil
	})
	return out, err
}

func (p *Postgres) UnlinkTrainee(ctx context.Context, id int64) error {
	tag, err := p.pool.Exec(ctx, `UPDATE trainees SET uid = NULL, linked_at = NULL WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (p *Postgres) FindUserByEmail(ctx context.Context, email string) (User, error) {
	return scanUser(p.pool.QueryRow(ctx,
		`SELECT `+userCols+` FROM users WHERE lower(email) = lower($1) AND $1 <> '' ORDER BY last_seen_at DESC LIMIT 1`, email))
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (p *Postgres) SearchUsers(ctx context.Context, query string, limit int) ([]User, error) {
	patterns := []string{}
	for _, w := range strings.Fields(query) {
		patterns = append(patterns, "%"+likeEscaper.Replace(w)+"%")
	}
	rows, err := p.pool.Query(ctx, `
		SELECT uid, email, display_name FROM users
		WHERE (display_name || ' ' || email) ILIKE ALL ($1::text[])
		ORDER BY last_seen_at DESC, uid LIMIT $2`, patterns, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.UID, &u.Email, &u.DisplayName); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

const recordingCols = `id, trainee_id, session_id, kind, object, content_type, topic, uploaded_by, status, error,
	duration_seconds, ai, feedback, coach_note, coach_score, created_at, updated_at, shared_at`

func scanRecording(row pgx.Row) (Recording, error) {
	var r Recording
	var ai, fb []byte
	err := row.Scan(&r.ID, &r.TraineeID, &r.SessionID, &r.Kind, &r.Object, &r.ContentType, &r.Topic, &r.UploadedBy, &r.Status, &r.Error,
		&r.DurationSeconds, &ai, &fb, &r.CoachNote, &r.CoachScore, &r.CreatedAt, &r.UpdatedAt, &r.SharedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	r.AI, r.Feedback = ai, fb
	return r, err
}

func (p *Postgres) AddRecording(ctx context.Context, r Recording) (Recording, error) {
	out, err := scanRecording(p.pool.QueryRow(ctx, `
		INSERT INTO coach_recordings (trainee_id, session_id, kind, object, content_type, topic, uploaded_by, status, duration_seconds)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+recordingCols, r.TraineeID, r.SessionID, r.Kind, r.Object, r.ContentType, r.Topic, r.UploadedBy, r.Status, r.DurationSeconds))
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) && pgErr.SQLState() == "23503" { // unknown trainee or session
		return Recording{}, ErrNotFound
	}
	return out, err
}

func (p *Postgres) GetRecording(ctx context.Context, id int64) (Recording, error) {
	return scanRecording(p.pool.QueryRow(ctx, `SELECT `+recordingCols+` FROM coach_recordings WHERE id = $1`, id))
}

func (p *Postgres) ListRecordings(ctx context.Context, traineeID int64) ([]Recording, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+recordingCols+` FROM coach_recordings
		WHERE $1 = 0 OR trainee_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1000`, traineeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Recording{}
	for rows.Next() {
		r, err := scanRecording(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (p *Postgres) UpdateRecording(ctx context.Context, id int64, upd RecordingUpdate) (Recording, error) {
	var ai, fb []byte
	if upd.AI != nil {
		ai = upd.AI
	}
	if upd.Feedback != nil {
		fb = upd.Feedback
	}
	return scanRecording(p.pool.QueryRow(ctx, `
		UPDATE coach_recordings SET
			status = COALESCE($2, status),
			error = COALESCE($3, error),
			duration_seconds = COALESCE($4, duration_seconds),
			ai = COALESCE($5::jsonb, ai),
			feedback = COALESCE($6::jsonb, feedback),
			coach_note = COALESCE($7, coach_note),
			session_id = CASE WHEN $8::bigint IS NULL THEN session_id ELSE NULLIF($8, 0) END,
			shared_at = CASE WHEN $9::boolean IS NULL THEN shared_at WHEN $9 THEN now() ELSE NULL END,
			coach_score = CASE WHEN $10::int IS NULL THEN coach_score ELSE NULLIF($10::int, 0) END,
			updated_at = now()
		WHERE id = $1
		RETURNING `+recordingCols, id, upd.Status, upd.Error, upd.DurationSeconds, ai, fb, upd.CoachNote, upd.SessionID, upd.Shared, upd.CoachScore))
}

func (p *Postgres) DeleteRecording(ctx context.Context, id int64) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM coach_recordings WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (p *Postgres) AddInvite(ctx context.Context, codeHash string, traineeID int64, expiresAt time.Time) error {
	_, err := p.pool.Exec(ctx, `INSERT INTO trainee_invites (code_hash, trainee_id, expires_at) VALUES ($1, $2, $3)`, codeHash, traineeID, expiresAt)
	return err
}

func (p *Postgres) UseInvite(ctx context.Context, codeHash string, now time.Time) (int64, error) {
	var traineeID int64
	err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		var expires time.Time
		var used *time.Time
		err := tx.QueryRow(ctx, `SELECT trainee_id, expires_at, used_at FROM trainee_invites WHERE code_hash = $1 FOR UPDATE`, codeHash).
			Scan(&traineeID, &expires, &used)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case used != nil:
			return ErrUsed
		case !now.Before(expires):
			return ErrExpired
		}
		_, err = tx.Exec(ctx, `UPDATE trainee_invites SET used_at = $2 WHERE code_hash = $1`, codeHash, now)
		return err
	})
	return traineeID, err
}

const windowCols = `id, trainee_id, opens_at, closes_at, max_uploads, used, COALESCE(session_id, 0), COALESCE(open_call_id, 0)`

func scanWindow(row pgx.Row) (UploadWindow, error) {
	var w UploadWindow
	err := row.Scan(&w.ID, &w.TraineeID, &w.OpensAt, &w.ClosesAt, &w.MaxUploads, &w.Used, &w.SessionID, &w.OpenCallID)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrNotFound
	}
	return w, err
}

func (p *Postgres) OpenUploadWindow(ctx context.Context, traineeID int64, closesAt time.Time, maxUploads int, sessionID int64) (UploadWindow, error) {
	w, err := scanWindow(p.pool.QueryRow(ctx, `
		INSERT INTO upload_windows (trainee_id, closes_at, max_uploads, session_id) VALUES ($1, $2, $3, NULLIF($4::bigint, 0)) RETURNING `+windowCols,
		traineeID, closesAt, maxUploads, sessionID))
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) && pgErr.SQLState() == "23503" {
		return UploadWindow{}, ErrNotFound
	}
	return w, err
}

func (p *Postgres) CurrentUploadWindow(ctx context.Context, traineeID int64) (UploadWindow, error) {
	return scanWindow(p.pool.QueryRow(ctx, `SELECT `+windowCols+` FROM upload_windows WHERE trainee_id = $1 AND open_call_id IS NULL ORDER BY id DESC LIMIT 1`, traineeID))
}

func (p *Postgres) SetUploadWindowSession(ctx context.Context, id, sessionID int64) (UploadWindow, error) {
	w, err := scanWindow(p.pool.QueryRow(ctx, `UPDATE upload_windows SET session_id = NULLIF($2::bigint, 0) WHERE id = $1 RETURNING `+windowCols, id, sessionID))
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) && pgErr.SQLState() == "23503" {
		return UploadWindow{}, ErrNotFound
	}
	return w, err
}

func (p *Postgres) SetUploadWindowClose(ctx context.Context, id int64, closesAt time.Time) (UploadWindow, error) {
	return scanWindow(p.pool.QueryRow(ctx, `UPDATE upload_windows SET closes_at = $2 WHERE id = $1 RETURNING `+windowCols, id, closesAt))
}

func (p *Postgres) TakeUploadSlot(ctx context.Context, id int64, now time.Time) (bool, error) {
	tag, err := p.pool.Exec(ctx, `UPDATE upload_windows SET used = used + 1 WHERE id = $1 AND closes_at > $2 AND used < max_uploads`, id, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

const callCols = `id, session_id, opens_at, closes_at, max_uploads`

func scanCall(row pgx.Row) (OpenCall, error) {
	var c OpenCall
	err := row.Scan(&c.ID, &c.SessionID, &c.OpensAt, &c.ClosesAt, &c.MaxUploads)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (p *Postgres) StartOpenCall(ctx context.Context, sessionID int64, closesAt time.Time, maxUploads int) (OpenCall, error) {
	var c OpenCall
	err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE upload_windows SET closes_at = now() WHERE open_call_id IS NOT NULL AND closes_at > now()`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE coach_open_calls SET closes_at = now() WHERE closes_at > now()`); err != nil {
			return err
		}
		var err error
		c, err = scanCall(tx.QueryRow(ctx, `INSERT INTO coach_open_calls (session_id, closes_at, max_uploads) VALUES ($1, $2, $3) RETURNING `+callCols, sessionID, closesAt, maxUploads))
		return err
	})
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) && pgErr.SQLState() == "23503" {
		return OpenCall{}, ErrNotFound
	}
	return c, err
}

func (p *Postgres) CurrentOpenCall(ctx context.Context) (OpenCall, error) {
	return scanCall(p.pool.QueryRow(ctx, `SELECT `+callCols+` FROM coach_open_calls ORDER BY id DESC LIMIT 1`))
}

func (p *Postgres) SetOpenCallClose(ctx context.Context, id int64, closesAt time.Time) (OpenCall, error) {
	var c OpenCall
	err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		var err error
		if c, err = scanCall(tx.QueryRow(ctx, `UPDATE coach_open_calls SET closes_at = $2 WHERE id = $1 RETURNING `+callCols, id, closesAt)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE upload_windows SET closes_at = $2 WHERE open_call_id = $1`, id, closesAt)
		return err
	})
	return c, err
}

func (p *Postgres) GetOpenCallWindow(ctx context.Context, callID, traineeID int64) (UploadWindow, error) {
	return scanWindow(p.pool.QueryRow(ctx, `SELECT `+windowCols+` FROM upload_windows WHERE open_call_id = $1 AND trainee_id = $2`, callID, traineeID))
}

func (p *Postgres) JoinOpenCall(ctx context.Context, callID, traineeID int64) (UploadWindow, error) {
	// FOR SHARE: closing the call at the same moment closes this window too.
	w, err := scanWindow(p.pool.QueryRow(ctx, `
		WITH c AS (SELECT * FROM coach_open_calls WHERE id = $1 FOR SHARE)
		INSERT INTO upload_windows (trainee_id, closes_at, max_uploads, session_id, open_call_id)
			SELECT $2::bigint, closes_at, max_uploads, session_id, id FROM c
		ON CONFLICT (open_call_id, trainee_id) WHERE open_call_id IS NOT NULL
			DO UPDATE SET closes_at = EXCLUDED.closes_at
		RETURNING `+windowCols, callID, traineeID))
	var pgErr interface{ SQLState() string }
	if errors.As(err, &pgErr) && pgErr.SQLState() == "23503" {
		return UploadWindow{}, ErrNotFound
	}
	return w, err
}

func (p *Postgres) AddCoachRequest(ctx context.Context, uid string) error {
	_, err := p.pool.Exec(ctx, `INSERT INTO coach_requests (uid) VALUES ($1) ON CONFLICT (uid) DO NOTHING`, uid)
	return err
}

func (p *Postgres) ListCoachRequests(ctx context.Context) ([]CoachRequest, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT r.uid, u.email, u.display_name, r.created_at
		FROM coach_requests r JOIN users u ON u.uid = r.uid ORDER BY r.created_at DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CoachRequest{}
	for rows.Next() {
		var c CoachRequest
		if err := rows.Scan(&c.UID, &c.Email, &c.Name, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (p *Postgres) DeleteCoachRequest(ctx context.Context, uid string) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM coach_requests WHERE uid = $1`, uid)
	return err
}
