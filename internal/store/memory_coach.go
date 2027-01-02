package store

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
)

type memInvite struct {
	traineeID int64
	expiresAt time.Time
	usedAt    *time.Time
}

func (m *Memory) AddCoachSession(_ context.Context, title, heldOn string) (CoachSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := CoachSession{ID: m.id(), Title: title, HeldOn: heldOn, CreatedAt: time.Now().UTC()}
	m.coachSessions = append(m.coachSessions, s)
	return s, nil
}

func (m *Memory) AddAttendance(_ context.Context, sessionID, traineeID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.traineeIndex(traineeID) < 0 || !slices.ContainsFunc(m.coachSessions, func(s CoachSession) bool { return s.ID == sessionID }) {
		return ErrNotFound
	}
	if a := (Attendance{sessionID, traineeID}); !slices.Contains(m.attendance, a) {
		m.attendance = append(m.attendance, a)
	}
	return nil
}

func (m *Memory) RemoveAttendance(_ context.Context, sessionID, traineeID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attendance = slices.DeleteFunc(m.attendance, func(a Attendance) bool { return a == Attendance{sessionID, traineeID} })
	return nil
}

func (m *Memory) ListAttendance(_ context.Context, traineeID int64) ([]Attendance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Attendance{}
	for _, a := range m.attendance {
		if traineeID == 0 || a.TraineeID == traineeID {
			out = append(out, a)
		}
	}
	return out, nil
}

func (m *Memory) ListCoachSessions(context.Context) ([]CoachSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]CoachSession{}, m.coachSessions...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].HeldOn != out[j].HeldOn {
			return out[i].HeldOn > out[j].HeldOn
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (m *Memory) AddTrainee(_ context.Context, t Trainee) (Trainee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.UID != "" {
		for _, x := range m.trainees {
			if x.UID == t.UID {
				return Trainee{}, ErrConflict
			}
		}
		now := time.Now().UTC()
		t.LinkedAt = &now
	}
	t.ID = m.id()
	t.CreatedAt = time.Now().UTC()
	m.trainees = append(m.trainees, t)
	return t, nil
}

func (m *Memory) ListTrainees(context.Context) ([]Trainee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]Trainee{}, m.trainees...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].FirstName+" "+out[i].LastName), strings.ToLower(out[j].FirstName+" "+out[j].LastName)
		if a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *Memory) traineeIndex(id int64) int {
	for i, t := range m.trainees {
		if t.ID == id {
			return i
		}
	}
	return -1
}

func (m *Memory) GetTrainee(_ context.Context, id int64) (Trainee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.traineeIndex(id); i >= 0 {
		return m.trainees[i], nil
	}
	return Trainee{}, ErrNotFound
}

func (m *Memory) GetTraineeByUID(_ context.Context, uid string) (Trainee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.trainees {
		if uid != "" && t.UID == uid {
			return t, nil
		}
	}
	return Trainee{}, ErrNotFound
}

func (m *Memory) UpdateTrainee(_ context.Context, id int64, upd TraineeUpdate) (Trainee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.traineeIndex(id)
	if i < 0 {
		return Trainee{}, ErrNotFound
	}
	t := &m.trainees[i]
	if upd.FirstName != nil {
		t.FirstName = *upd.FirstName
	}
	if upd.LastName != nil {
		t.LastName = *upd.LastName
	}
	return *t, nil
}

func (m *Memory) DeleteTrainee(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.traineeIndex(id)
	if i < 0 {
		return ErrNotFound
	}
	m.trainees = append(m.trainees[:i], m.trainees[i+1:]...)
	m.dropTraineeData(id)
	return nil
}

// dropTraineeData removes what belongs to a deleted trainee. Callers hold mu.
func (m *Memory) dropTraineeData(id int64) {
	m.attendance = slices.DeleteFunc(m.attendance, func(a Attendance) bool { return a.TraineeID == id })
	recs := m.recordings[:0]
	for _, r := range m.recordings {
		if r.TraineeID != id {
			recs = append(recs, r)
		}
	}
	m.recordings = recs
	wins := m.windows[:0]
	for _, w := range m.windows {
		if w.TraineeID != id {
			wins = append(wins, w)
		}
	}
	m.windows = wins
	for k, inv := range m.invites {
		if inv.traineeID == id {
			delete(m.invites, k)
		}
	}
}

func (m *Memory) LinkTrainee(_ context.Context, id int64, uid string) (Trainee, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.traineeIndex(id)
	if i < 0 {
		return Trainee{}, ErrNotFound
	}
	t := m.trainees[i]
	if t.UID == uid {
		return t, nil
	}
	if t.UID != "" {
		return Trainee{}, ErrConflict
	}
	for _, other := range m.trainees {
		if other.UID == uid {
			// The account already has a profile: move this one's recordings
			// and sessions there and drop this one.
			for k := range m.recordings {
				if m.recordings[k].TraineeID == id {
					m.recordings[k].TraineeID = other.ID
				}
			}
			for _, a := range slices.Clone(m.attendance) {
				if moved := (Attendance{a.SessionID, other.ID}); a.TraineeID == id && !slices.Contains(m.attendance, moved) {
					m.attendance = append(m.attendance, moved)
				}
			}
			m.trainees = append(m.trainees[:i], m.trainees[i+1:]...)
			m.dropTraineeData(id)
			return m.trainees[m.traineeIndex(other.ID)], nil
		}
	}
	now := time.Now().UTC()
	m.trainees[i].UID = uid
	m.trainees[i].LinkedAt = &now
	return m.trainees[i], nil
}

func (m *Memory) UnlinkTrainee(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.traineeIndex(id)
	if i < 0 {
		return ErrNotFound
	}
	m.trainees[i].UID = ""
	m.trainees[i].LinkedAt = nil
	return nil
}

func (m *Memory) FindUserByEmail(_ context.Context, email string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	email = strings.TrimSpace(email)
	for _, u := range m.users {
		if email != "" && strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return User{}, ErrNotFound
}

func (m *Memory) SearchUsers(_ context.Context, query string, limit int) ([]User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	words := strings.Fields(strings.ToLower(query))
	out := []User{}
	for _, u := range m.users {
		hay := strings.ToLower(u.DisplayName + " " + u.Email)
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(hay, w) }) {
			out = append(out, User{UID: u.UID, Email: u.Email, DisplayName: u.DisplayName, LastSeenAt: u.LastSeenAt})
		}
	}
	slices.SortFunc(out, func(a, b User) int {
		if c := b.LastSeenAt.Compare(a.LastSeenAt); c != 0 {
			return c
		}
		return strings.Compare(a.UID, b.UID)
	})
	for i := range out {
		out[i].LastSeenAt = time.Time{}
	}
	return out[:min(len(out), limit)], nil
}

func (m *Memory) AddRecording(_ context.Context, r Recording) (Recording, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.traineeIndex(r.TraineeID) < 0 {
		return Recording{}, ErrNotFound
	}
	now := time.Now().UTC()
	r.ID, r.CreatedAt, r.UpdatedAt = m.id(), now, now
	m.recordings = append(m.recordings, r)
	return r, nil
}

func (m *Memory) recordingIndex(id int64) int {
	for i, r := range m.recordings {
		if r.ID == id {
			return i
		}
	}
	return -1
}

func (m *Memory) GetRecording(_ context.Context, id int64) (Recording, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.recordingIndex(id); i >= 0 {
		return m.recordings[i], nil
	}
	return Recording{}, ErrNotFound
}

func (m *Memory) ListRecordings(_ context.Context, traineeID int64) ([]Recording, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Recording{}
	for i := len(m.recordings) - 1; i >= 0; i-- {
		if traineeID == 0 || m.recordings[i].TraineeID == traineeID {
			out = append(out, m.recordings[i])
		}
	}
	return out, nil
}

func (m *Memory) UpdateRecording(_ context.Context, id int64, upd RecordingUpdate) (Recording, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.recordingIndex(id)
	if i < 0 {
		return Recording{}, ErrNotFound
	}
	r := &m.recordings[i]
	if upd.Status != nil {
		r.Status = *upd.Status
	}
	if upd.Error != nil {
		r.Error = *upd.Error
	}
	if upd.DurationSeconds != nil {
		r.DurationSeconds = *upd.DurationSeconds
	}
	if upd.AI != nil {
		r.AI = upd.AI
	}
	if upd.Feedback != nil {
		r.Feedback = upd.Feedback
	}
	if upd.CoachNote != nil {
		r.CoachNote = *upd.CoachNote
	}
	if upd.CoachScore != nil {
		if *upd.CoachScore == 0 {
			r.CoachScore = nil
		} else {
			v := *upd.CoachScore
			r.CoachScore = &v
		}
	}
	if upd.SessionID != nil {
		if *upd.SessionID == 0 {
			r.SessionID = nil
		} else {
			v := *upd.SessionID
			r.SessionID = &v
		}
	}
	if upd.Shared != nil {
		if *upd.Shared {
			now := time.Now().UTC()
			r.SharedAt = &now
		} else {
			r.SharedAt = nil
		}
	}
	r.UpdatedAt = time.Now().UTC()
	return *r, nil
}

func (m *Memory) DeleteRecording(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.recordingIndex(id)
	if i < 0 {
		return ErrNotFound
	}
	m.recordings = append(m.recordings[:i], m.recordings[i+1:]...)
	return nil
}

func (m *Memory) AddInvite(_ context.Context, codeHash string, traineeID int64, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.invites[codeHash] = memInvite{traineeID: traineeID, expiresAt: expiresAt}
	return nil
}

func (m *Memory) UseInvite(_ context.Context, codeHash string, now time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inv, ok := m.invites[codeHash]
	switch {
	case !ok:
		return 0, ErrNotFound
	case inv.usedAt != nil:
		return 0, ErrUsed
	case !now.Before(inv.expiresAt):
		return 0, ErrExpired
	}
	inv.usedAt = &now
	m.invites[codeHash] = inv
	return inv.traineeID, nil
}

func (m *Memory) OpenUploadWindow(_ context.Context, traineeID int64, closesAt time.Time, maxUploads int, sessionID int64) (UploadWindow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.traineeIndex(traineeID) < 0 || !m.hasSession(sessionID) {
		return UploadWindow{}, ErrNotFound
	}
	w := UploadWindow{ID: m.id(), TraineeID: traineeID, OpensAt: time.Now().UTC(), ClosesAt: closesAt, MaxUploads: maxUploads, SessionID: sessionID}
	m.windows = append(m.windows, w)
	return w, nil
}

func (m *Memory) CurrentUploadWindow(_ context.Context, traineeID int64) (UploadWindow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.windows) - 1; i >= 0; i-- {
		if m.windows[i].TraineeID == traineeID && m.windows[i].OpenCallID == 0 {
			return m.windows[i], nil
		}
	}
	return UploadWindow{}, ErrNotFound
}

// hasSession says whether the session exists; 0, no session, is fine too.
func (m *Memory) hasSession(id int64) bool {
	return id == 0 || slices.ContainsFunc(m.coachSessions, func(s CoachSession) bool { return s.ID == id })
}

func (m *Memory) SetUploadWindowSession(_ context.Context, id, sessionID int64) (UploadWindow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.windows {
		if m.windows[i].ID == id && m.hasSession(sessionID) {
			m.windows[i].SessionID = sessionID
			return m.windows[i], nil
		}
	}
	return UploadWindow{}, ErrNotFound
}

func (m *Memory) SetUploadWindowClose(_ context.Context, id int64, closesAt time.Time) (UploadWindow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.windows {
		if m.windows[i].ID == id {
			m.windows[i].ClosesAt = closesAt
			return m.windows[i], nil
		}
	}
	return UploadWindow{}, ErrNotFound
}

func (m *Memory) TakeUploadSlot(_ context.Context, id int64, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.windows {
		w := &m.windows[i]
		if w.ID == id {
			if !now.Before(w.ClosesAt) || w.Used >= w.MaxUploads {
				return false, nil
			}
			w.Used++
			return true, nil
		}
	}
	return false, ErrNotFound
}

func (m *Memory) StartOpenCall(_ context.Context, sessionID int64, closesAt time.Time, maxUploads int) (OpenCall, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sessionID == 0 || !m.hasSession(sessionID) {
		return OpenCall{}, ErrNotFound
	}
	now := time.Now().UTC()
	if n := len(m.calls); n > 0 && now.Before(m.calls[n-1].ClosesAt) {
		m.closeCall(n-1, now)
	}
	c := OpenCall{ID: m.id(), SessionID: sessionID, OpensAt: now, ClosesAt: closesAt, MaxUploads: maxUploads}
	m.calls = append(m.calls, c)
	return c, nil
}

func (m *Memory) closeCall(i int, at time.Time) {
	m.calls[i].ClosesAt = at
	for j := range m.windows {
		if m.windows[j].OpenCallID == m.calls[i].ID {
			m.windows[j].ClosesAt = at
		}
	}
}

func (m *Memory) CurrentOpenCall(context.Context) (OpenCall, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.calls) == 0 {
		return OpenCall{}, ErrNotFound
	}
	return m.calls[len(m.calls)-1], nil
}

func (m *Memory) SetOpenCallClose(_ context.Context, id int64, closesAt time.Time) (OpenCall, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.calls {
		if m.calls[i].ID == id {
			m.closeCall(i, closesAt)
			return m.calls[i], nil
		}
	}
	return OpenCall{}, ErrNotFound
}

func (m *Memory) callWindow(callID, traineeID int64) (UploadWindow, error) {
	for _, w := range m.windows {
		if w.OpenCallID == callID && w.TraineeID == traineeID {
			return w, nil
		}
	}
	return UploadWindow{}, ErrNotFound
}

func (m *Memory) GetOpenCallWindow(_ context.Context, callID, traineeID int64) (UploadWindow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.callWindow(callID, traineeID)
}

func (m *Memory) JoinOpenCall(_ context.Context, callID, traineeID int64) (UploadWindow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w, err := m.callWindow(callID, traineeID); err == nil {
		return w, nil
	}
	for _, c := range m.calls {
		if c.ID == callID && m.traineeIndex(traineeID) >= 0 {
			w := UploadWindow{ID: m.id(), TraineeID: traineeID, OpensAt: time.Now().UTC(), ClosesAt: c.ClosesAt, MaxUploads: c.MaxUploads, SessionID: c.SessionID, OpenCallID: c.ID}
			m.windows = append(m.windows, w)
			return w, nil
		}
	}
	return UploadWindow{}, ErrNotFound
}

func (m *Memory) AddCoachRequest(_ context.Context, uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.requests[uid]; !ok {
		m.requests[uid] = time.Now().UTC()
	}
	return nil
}

func (m *Memory) ListCoachRequests(context.Context) ([]CoachRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []CoachRequest{}
	for uid, at := range m.requests {
		u := m.users[uid]
		out = append(out, CoachRequest{UID: uid, Email: u.Email, Name: u.DisplayName, CreatedAt: at})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *Memory) DeleteCoachRequest(_ context.Context, uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.requests, uid)
	return nil
}
