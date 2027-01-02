package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emadaltaki/public-speaking-backend/internal/speech"
	"github.com/emadaltaki/public-speaking-backend/internal/store"
)

// Training with a coach: the coach (an admin) records attendees of in-person
// sessions, the AI drafts voice feedback, the coach edits and shares it, and
// attendees see it once their profile is joined to their account.

const (
	coachMaxSeconds    = 300 // talks are mostly a minute, five at most
	coachMaxVideoBytes = 600 << 20
	coachMaxAudioBytes = 100 << 20
	inviteTTL          = 24 * time.Hour
	uploadWindowLength = time.Hour
	uploadWindowMax    = 3
	openCallMaxHours   = 24
	// Someone in the middle of recording when it closes can still send it.
	openCallGrace = 10 * time.Minute
	playLinkTTL   = 2 * time.Hour
	uploadLinkTTL = 2 * time.Hour
	coachLang     = "en" // coach sessions are in English
)

var coachContentTypes = map[string]map[string]string{
	"video": {"video/mp4": "mp4", "video/webm": "webm", "video/quicktime": "mov", "video/x-m4v": "m4v", "video/3gpp": "3gp"},
	"audio": {"audio/webm": "webm", "audio/mp4": "m4a", "audio/x-m4a": "m4a", "audio/m4a": "m4a", "audio/aac": "aac",
		"audio/mpeg": "mp3", "audio/wav": "wav", "audio/x-wav": "wav", "audio/ogg": "ogg"},
}

// coachFeedback is what the coach approves and the attendee reads.
type coachFeedback struct {
	WentWell []string `json:"wentWell"`
	WorkOn   []string `json:"workOn"`
	NextStep string   `json:"nextStep"`
}

// coachAI is the AI's full result, kept for the coach and for progress.
type coachAI struct {
	speechBody
	Draft coachFeedback `json:"draft"`
}

func draftFeedback(fb speech.Feedback) coachFeedback {
	out := coachFeedback{WentWell: append([]string{}, fb.Strengths...), WorkOn: []string{}, NextStep: fb.NextStep}
	for _, m := range fb.Moments {
		if len(out.WorkOn) == 5 {
			break
		}
		line := strings.TrimSpace(m.Issue)
		if fix := strings.TrimSpace(m.Fix); fix != "" {
			line = strings.TrimSpace(line + " " + fix)
		}
		if m.Quote != "" {
			line = fmt.Sprintf("At %d:%02d (\"%s\"): %s", int(m.At)/60, int(m.At)%60, m.Quote, line)
		}
		out.WorkOn = append(out.WorkOn, line)
	}
	return out
}

func cleanFeedback(fb coachFeedback) coachFeedback {
	clean := func(in []string) []string {
		out := []string{}
		for _, s := range in {
			if s = strings.TrimSpace(s); s != "" && len(out) < 12 {
				out = append(out, clip(s, 600))
			}
		}
		return out
	}
	return coachFeedback{WentWell: clean(fb.WentWell), WorkOn: clean(fb.WorkOn), NextStep: clip(strings.TrimSpace(fb.NextStep), 600)}
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n])
	}
	return s
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func coachError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashInvite(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func (s *Server) coachReady(w http.ResponseWriter) bool {
	if s.cfg.Media == nil {
		coachError(w, http.StatusServiceUnavailable, "not_configured", "video storage isn't set up yet")
		return false
	}
	return true
}

// ------------------------------------------------------------ views

type windowView struct {
	Open        bool      `json:"open"`
	ClosesAt    time.Time `json:"closesAt"`
	UploadsLeft int       `json:"uploadsLeft"`
	SessionID   int64     `json:"sessionId"` // where the recordings go, 0 for no session
}

func viewWindow(w store.UploadWindow, now time.Time) *windowView {
	return &windowView{Open: now.Before(w.ClosesAt) && w.Used < w.MaxUploads, ClosesAt: w.ClosesAt, UploadsLeft: max(0, w.MaxUploads-w.Used), SessionID: w.SessionID}
}

type adminTrainee struct {
	store.Trainee
	Linked          bool        `json:"linked"`
	Email           string      `json:"email"`
	Recordings      int         `json:"recordings"`
	ToReview        int         `json:"toReview"`
	LastRecordingAt *time.Time  `json:"lastRecordingAt"`
	Window          *windowView `json:"window"`
	// Sessions they came to, with or without a talk.
	Sessions []attendedSession `json:"sessions"`
}

type attendedSession struct {
	ID       int64 `json:"id"`
	Talks    int   `json:"talks"`
	ToReview int   `json:"toReview"`
}

// attendanceOf is one attendee's sessions. A failure only leaves out the
// sessions where they have no talk.
func (s *Server) attendanceOf(ctx context.Context, traineeID int64) []store.Attendance {
	att, err := s.store.ListAttendance(ctx, traineeID)
	if err != nil {
		s.log.Error("list attendance", "err", err)
	}
	return att
}

func (s *Server) adminTraineeView(ctx context.Context, t store.Trainee, recs []store.Recording, att []store.Attendance) adminTrainee {
	out := adminTrainee{Trainee: t, Linked: t.UID != "", Sessions: []attendedSession{}}
	attended := func(id int64) *attendedSession {
		for i := range out.Sessions {
			if out.Sessions[i].ID == id {
				return &out.Sessions[i]
			}
		}
		out.Sessions = append(out.Sessions, attendedSession{ID: id})
		return &out.Sessions[len(out.Sessions)-1]
	}
	for _, a := range att {
		if a.TraineeID == t.ID {
			attended(a.SessionID)
		}
	}
	if t.UID != "" {
		if u, err := s.store.GetUser(ctx, t.UID); err == nil {
			out.Email = u.Email
		}
		if win, err := s.store.CurrentUploadWindow(ctx, t.ID); err == nil {
			out.Window = viewWindow(win, time.Now())
		}
	}
	for _, r := range recs {
		if r.TraineeID != t.ID {
			continue
		}
		out.Recordings++
		if r.Status == store.RecReview {
			out.ToReview++
		}
		if r.SessionID != nil {
			as := attended(*r.SessionID)
			as.Talks++
			if r.Status == store.RecReview {
				as.ToReview++
			}
		}
		if out.LastRecordingAt == nil || r.CreatedAt.After(*out.LastRecordingAt) {
			at := r.CreatedAt
			out.LastRecordingAt = &at
		}
	}
	return out
}

type adminRecording struct {
	store.Recording
	TraineeName string `json:"traineeName"`
	PlayURL     string `json:"playUrl,omitempty"`
	// Score is the AI's numbers, for the attendee page's progress.
	Score *scoreLine `json:"score,omitempty"`
}

// scoreLine is one recording's numbers for the progress view.
type scoreLine struct {
	ID             string        `json:"id"`
	At             time.Time     `json:"at"`
	Overall        int           `json:"overall"`
	Scores         speech.Scores `json:"scores"`
	WordsPerMinute int           `json:"wordsPerMinute"`
	FillerCount    int           `json:"fillerCount"`
	LongPauses     int           `json:"longPauses"`
	// Talks differ in length, so filler words are compared per minute.
	DurationSeconds float64 `json:"durationSeconds"`
}

// traineeRecording is what an attendee sees. Feedback appears only once the
// coach has shared it.
type traineeRecording struct {
	ID              string         `json:"id"`
	Kind            string         `json:"kind"`
	ContentType     string         `json:"contentType"`
	Topic           string         `json:"topic"`
	Status          string         `json:"status"` // processing, waiting (for the coach), shared, failed
	DurationSeconds float64        `json:"durationSeconds"`
	CreatedAt       time.Time      `json:"createdAt"`
	SessionID       int64          `json:"sessionId,omitempty"`
	SessionTitle    string         `json:"sessionTitle,omitempty"`
	SessionDate     string         `json:"sessionDate,omitempty"` // YYYY-MM-DD
	PlayURL         string         `json:"playUrl,omitempty"`
	SharedAt        *time.Time     `json:"sharedAt,omitempty"`
	Feedback        *coachFeedback `json:"feedback,omitempty"`
	CoachNote       string         `json:"coachNote,omitempty"`
	CoachScore      *int           `json:"coachScore,omitempty"` // the coach's own rating out of 10
	Score           *scoreLine     `json:"score,omitempty"`
}

func parseAI(r store.Recording) (coachAI, bool) {
	var ai coachAI
	if len(r.AI) == 0 || json.Unmarshal(r.AI, &ai) != nil {
		return ai, false
	}
	return ai, true
}

func scoreOf(r store.Recording) *scoreLine {
	ai, ok := parseAI(r)
	if !ok {
		return nil
	}
	line := &scoreLine{ID: strconv.FormatInt(r.ID, 10), At: r.CreatedAt, Overall: ai.Overall, Scores: ai.Scores,
		DurationSeconds: r.DurationSeconds}
	if ai.Metrics != nil {
		line.WordsPerMinute, line.FillerCount, line.LongPauses = ai.Metrics.WordsPerMinute, ai.Metrics.FillerCount, ai.Metrics.LongPauses
	}
	return line
}

func (s *Server) traineeView(r store.Recording, sessions map[int64]store.CoachSession, withPlay bool) traineeRecording {
	out := traineeRecording{ID: strconv.FormatInt(r.ID, 10), Kind: r.Kind, ContentType: r.ContentType, Topic: r.Topic,
		DurationSeconds: r.DurationSeconds, CreatedAt: r.CreatedAt}
	if r.SessionID != nil {
		cs := sessions[*r.SessionID]
		out.SessionID, out.SessionTitle, out.SessionDate = cs.ID, cs.Title, cs.HeldOn
	}
	switch r.Status {
	case store.RecShared:
		out.Status = "shared"
		var fb coachFeedback
		if json.Unmarshal(r.Feedback, &fb) == nil {
			fb = cleanFeedback(fb)
			out.Feedback = &fb
		}
		out.CoachNote, out.CoachScore, out.SharedAt, out.Score = r.CoachNote, r.CoachScore, r.SharedAt, scoreOf(r)
	case store.RecReview:
		out.Status = "waiting"
	case store.RecFailed:
		out.Status = "failed"
	default:
		out.Status = "processing"
	}
	if withPlay && r.Status != store.RecUploading && s.cfg.Media != nil {
		if u, err := s.cfg.Media.ReadURL(r.Object, playLinkTTL); err == nil {
			out.PlayURL = u
		}
	}
	return out
}

func (s *Server) sessionsByID(ctx context.Context) map[int64]store.CoachSession {
	out := map[int64]store.CoachSession{}
	sessions, err := s.store.ListCoachSessions(ctx)
	if err != nil {
		s.log.Error("list coach sessions", "err", err)
	}
	for _, cs := range sessions {
		out[cs.ID] = cs
	}
	return out
}

// ------------------------------------------------------------ coach (admin)

// GET /v1/admin/coach: sessions, attendees and requests.
func (s *Server) adminCoachOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sessions, err := s.store.ListCoachSessions(ctx)
	if err != nil {
		s.serverError(w, "list coach sessions", err)
		return
	}
	trainees, err := s.store.ListTrainees(ctx)
	if err != nil {
		s.serverError(w, "list trainees", err)
		return
	}
	recs, err := s.store.ListRecordings(ctx, 0)
	if err != nil {
		s.serverError(w, "list recordings", err)
		return
	}
	requests, err := s.store.ListCoachRequests(ctx)
	if err != nil {
		s.serverError(w, "list coach requests", err)
		return
	}
	att, err := s.store.ListAttendance(ctx, 0)
	if err != nil {
		s.serverError(w, "list attendance", err)
		return
	}
	views := make([]adminTrainee, 0, len(trainees))
	for _, t := range trainees {
		views = append(views, s.adminTraineeView(ctx, t, recs, att))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": sessions, "trainees": views, "requests": requests, "storageReady": s.cfg.Media != nil,
		"open": s.openCallView(ctx, recs),
	})
}

func (s *Server) adminAddCoachSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title  string `json:"title"`
		HeldOn string `json:"heldOn"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	in.Title = clip(strings.TrimSpace(in.Title), 120)
	if _, err := time.Parse("2006-01-02", in.HeldOn); err != nil {
		writeError(w, http.StatusBadRequest, "heldOn must be a date like 2027-01-10")
		return
	}
	if in.Title == "" {
		writeError(w, http.StatusBadRequest, "title is required")
		return
	}
	cs, err := s.store.AddCoachSession(r.Context(), in.Title, in.HeldOn)
	if err != nil {
		s.serverError(w, "add coach session", err)
		return
	}
	writeJSON(w, http.StatusCreated, cs)
}

// POST /v1/admin/coach/sessions/{id}/attendees {"traineeId"} or {"uid"}: this
// person came to the session.
func (s *Server) adminAddAttendee(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	var in struct {
		TraineeID int64  `json:"traineeId"`
		UID       string `json:"uid"` // someone with an account, from the user search
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if _, ok := s.sessionsByID(ctx)[id]; !ok {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	var t store.Trainee
	var err error
	if in.UID != "" {
		var u store.User
		if u, err = s.store.GetUser(ctx, in.UID); err == nil {
			t, err = s.traineeForUser(ctx, u)
		}
	} else {
		t, err = s.store.GetTrainee(ctx, in.TraineeID)
	}
	if err == nil {
		err = s.store.AddAttendance(ctx, id, t.ID)
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee or session not found")
		return
	}
	if err != nil {
		s.serverError(w, "add attendance", err)
		return
	}
	s.writeTrainee(w, r, t)
}

// DELETE /v1/admin/coach/sessions/{id}/attendees/{trainee}: takes someone off
// the session. Their talks there come first: those are moved or deleted.
func (s *Server) adminRemoveAttendee(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(r)
	tid, terr := strconv.ParseInt(r.PathValue("trainee"), 10, 64)
	if !ok || terr != nil {
		writeError(w, http.StatusNotFound, "attendee or session not found")
		return
	}
	t, err := s.store.GetTrainee(ctx, tid)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	if err != nil {
		s.serverError(w, "get trainee", err)
		return
	}
	recs, err := s.store.ListRecordings(ctx, tid)
	if err != nil {
		s.serverError(w, "list recordings", err)
		return
	}
	for _, rec := range recs {
		if rec.SessionID != nil && *rec.SessionID == id {
			coachError(w, http.StatusConflict, "has_talks", "they have talks in this session: move or delete those first")
			return
		}
	}
	if err := s.store.RemoveAttendance(ctx, id, tid); err != nil {
		s.serverError(w, "remove attendance", err)
		return
	}
	s.writeTrainee(w, r, t)
}

func (s *Server) writeTrainee(w http.ResponseWriter, r *http.Request, t store.Trainee) {
	recs, err := s.store.ListRecordings(r.Context(), t.ID)
	if err != nil {
		s.serverError(w, "list recordings", err)
		return
	}
	writeJSON(w, http.StatusOK, s.adminTraineeView(r.Context(), t, recs, s.attendanceOf(r.Context(), t.ID)))
}

func (s *Server) adminAddTrainee(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FirstName string `json:"firstName"`
		LastName  string `json:"lastName"`
		UID       string `json:"uid"` // someone with an account, from the user search
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.UID != "" {
		u, err := s.store.GetUser(r.Context(), in.UID)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "that account doesn't exist anymore")
			return
		}
		if err != nil {
			s.serverError(w, "get user to add", err)
			return
		}
		t, err := s.traineeForUser(r.Context(), u)
		if err != nil {
			s.serverError(w, "add trainee for user", err)
			return
		}
		recs, err := s.store.ListRecordings(r.Context(), t.ID)
		if err != nil {
			s.serverError(w, "list recordings", err)
			return
		}
		writeJSON(w, http.StatusCreated, s.adminTraineeView(r.Context(), t, recs, s.attendanceOf(r.Context(), t.ID)))
		return
	}
	t := store.Trainee{FirstName: clip(strings.TrimSpace(in.FirstName), 80), LastName: clip(strings.TrimSpace(in.LastName), 80)}
	if t.FirstName == "" {
		writeError(w, http.StatusBadRequest, "firstName is required")
		return
	}
	t, err := s.store.AddTrainee(r.Context(), t)
	if err != nil {
		s.serverError(w, "add trainee", err)
		return
	}
	writeJSON(w, http.StatusCreated, s.adminTraineeView(r.Context(), t, nil, nil))
}

// traineeForUser is the attendee profile joined to an account, made from the
// account's name the first time.
func (s *Server) traineeForUser(ctx context.Context, u store.User) (store.Trainee, error) {
	t, err := s.store.GetTraineeByUID(ctx, u.UID)
	if !errors.Is(err, store.ErrNotFound) {
		return t, err
	}
	first, last, _ := strings.Cut(strings.TrimSpace(u.DisplayName), " ")
	if first == "" {
		first = strings.Split(u.Email, "@")[0]
	}
	t, err = s.store.AddTrainee(ctx, store.Trainee{FirstName: clip(first, 80), LastName: clip(strings.TrimSpace(last), 80), UID: u.UID})
	if errors.Is(err, store.ErrConflict) { // a second tap got there first
		return s.store.GetTraineeByUID(ctx, u.UID)
	}
	return t, err
}

type userMatch struct {
	UID       string `json:"uid"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	TraineeID int64  `json:"traineeId,omitempty"` // already an attendee
}

// GET /v1/admin/coach/users?q=: accounts to add as attendees, by any part of
// their name or email. Without q, the people seen most recently.
func (s *Server) adminSearchUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.SearchUsers(r.Context(), clip(strings.TrimSpace(r.URL.Query().Get("q")), 100), 21)
	if err != nil {
		s.serverError(w, "search users", err)
		return
	}
	trainees, err := s.store.ListTrainees(r.Context())
	if err != nil {
		s.serverError(w, "list trainees", err)
		return
	}
	byUID := map[string]int64{}
	for _, t := range trainees {
		if t.UID != "" {
			byUID[t.UID] = t.ID
		}
	}
	out := []userMatch{}
	for _, u := range users {
		if len(out) < 20 && u.UID != userFrom(r.Context()).UID { // not the coach
			out = append(out, userMatch{UID: u.UID, Name: u.DisplayName, Email: u.Email, TraineeID: byUID[u.UID]})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (s *Server) adminUpdateTrainee(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	var in struct {
		FirstName *string `json:"firstName"`
		LastName  *string `json:"lastName"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	for _, p := range []*string{in.FirstName, in.LastName} {
		if p != nil {
			*p = clip(strings.TrimSpace(*p), 80)
		}
	}
	if in.FirstName != nil && *in.FirstName == "" {
		writeError(w, http.StatusBadRequest, "firstName can't be empty")
		return
	}
	t, err := s.store.UpdateTrainee(r.Context(), id, store.TraineeUpdate{FirstName: in.FirstName, LastName: in.LastName})
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	if err != nil {
		s.serverError(w, "update trainee", err)
		return
	}
	recs, _ := s.store.ListRecordings(r.Context(), id)
	writeJSON(w, http.StatusOK, s.adminTraineeView(r.Context(), t, recs, s.attendanceOf(r.Context(), t.ID)))
}

// DELETE /v1/admin/coach/trainees/{id}: the profile and every recording.
func (s *Server) adminDeleteTrainee(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	recs, err := s.store.ListRecordings(r.Context(), id)
	if err != nil {
		s.serverError(w, "list recordings", err)
		return
	}
	for _, rec := range recs {
		s.deleteMedia(r.Context(), rec)
	}
	if err := s.store.DeleteTrainee(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	} else if err != nil {
		s.serverError(w, "delete trainee", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) deleteMedia(ctx context.Context, rec store.Recording) {
	if s.cfg.Media == nil || rec.Object == "" {
		return
	}
	if err := s.cfg.Media.Delete(ctx, rec.Object); err != nil {
		s.log.Error("coach: delete media", "recording", rec.ID, "err", err)
	}
}

// POST /v1/admin/coach/trainees/{id}/invite: a link that joins the profile
// to whoever opens it and signs in. It works once, for a day.
func (s *Server) adminInvite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	t, err := s.store.GetTrainee(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	if err != nil {
		s.serverError(w, "get trainee", err)
		return
	}
	if t.UID != "" {
		coachError(w, http.StatusConflict, "linked", "this attendee is already joined to an account")
		return
	}
	code := randomToken(24)
	expires := time.Now().Add(inviteTTL).UTC()
	if err := s.store.AddInvite(r.Context(), hashInvite(code), id, expires); err != nil {
		s.serverError(w, "add invite", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": s.cfg.SiteURL + "/training?invite=" + code, "expiresAt": expires})
}

func (s *Server) adminUnlinkTrainee(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	if err := s.store.UnlinkTrainee(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	} else if err != nil {
		s.serverError(w, "unlink trainee", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"unlinked": true})
}

// POST /v1/admin/coach/windows {"email"}: opens a 1-hour upload window for
// the account with this email, making (or reusing) its attendee profile.
// That also unlocks their Training with a coach section.
func (s *Server) adminOpenWindowByEmail(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email     string `json:"email"`
		SessionID int64  `json:"sessionId"` // where the recordings go, 0 for no session
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	u, err := s.store.FindUserByEmail(r.Context(), strings.TrimSpace(in.Email))
	if errors.Is(err, store.ErrNotFound) {
		coachError(w, http.StatusNotFound, "no_account", "no account uses that email yet: ask them to sign up first")
		return
	}
	if err != nil {
		s.serverError(w, "find user by email", err)
		return
	}
	t, err := s.traineeForUser(r.Context(), u)
	if err != nil {
		s.serverError(w, "trainee for window", err)
		return
	}
	s.windowAction(w, r, t, "open", in.SessionID)
}

// POST /v1/admin/coach/trainees/{id}/window {"action": open|extend|close|session, "sessionId"}.
// open and session say where the recordings go; 0 is no session.
func (s *Server) adminWindow(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	var in struct {
		Action    string `json:"action"`
		SessionID int64  `json:"sessionId"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	t, err := s.store.GetTrainee(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	if err != nil {
		s.serverError(w, "get trainee", err)
		return
	}
	s.windowAction(w, r, t, in.Action, in.SessionID)
}

func (s *Server) windowAction(w http.ResponseWriter, r *http.Request, t store.Trainee, action string, sessionID int64) {
	ctx := r.Context()
	if t.UID == "" {
		coachError(w, http.StatusConflict, "not_linked", "this attendee has no account yet: send them an invite link first")
		return
	}
	now := time.Now().UTC()
	cur, err := s.store.CurrentUploadWindow(ctx, t.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.serverError(w, "current upload window", err)
		return
	}
	hasOpen := err == nil && now.Before(cur.ClosesAt) && cur.Used < cur.MaxUploads
	var win store.UploadWindow
	switch action {
	case "open":
		win, err = s.store.OpenUploadWindow(ctx, t.ID, now.Add(uploadWindowLength), uploadWindowMax, sessionID)
	case "session":
		if !hasOpen {
			coachError(w, http.StatusConflict, "closed", "recording isn't open on their phone")
			return
		}
		win, err = s.store.SetUploadWindowSession(ctx, cur.ID, sessionID)
	case "extend":
		if !hasOpen {
			win, err = s.store.OpenUploadWindow(ctx, t.ID, now.Add(uploadWindowLength), uploadWindowMax, sessionID)
		} else {
			win, err = s.store.SetUploadWindowClose(ctx, cur.ID, cur.ClosesAt.Add(uploadWindowLength))
		}
	case "close":
		if !hasOpen {
			writeJSON(w, http.StatusOK, map[string]any{"window": nil})
			return
		}
		win, err = s.store.SetUploadWindowClose(ctx, cur.ID, now)
	default:
		writeError(w, http.StatusBadRequest, "action must be open, extend, close or session")
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if err != nil {
		s.serverError(w, "upload window", err)
		return
	}
	// Recording for a session means they came to it.
	if (action == "open" || action == "session") && win.SessionID != 0 {
		if err := s.store.AddAttendance(ctx, win.SessionID, t.ID); err != nil {
			s.log.Error("add attendance", "err", err)
		}
	}
	if action != "close" {
		if err := s.store.DeleteCoachRequest(ctx, t.UID); err != nil {
			s.log.Error("delete coach request", "err", err)
		}
	}
	recs, _ := s.store.ListRecordings(ctx, t.ID)
	view := s.adminTraineeView(ctx, t, recs, s.attendanceOf(ctx, t.ID))
	view.Window = viewWindow(win, now)
	writeJSON(w, http.StatusOK, map[string]any{"trainee": view, "window": view.Window})
}

func (s *Server) adminListTraineeRecordings(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	t, err := s.store.GetTrainee(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	}
	if err != nil {
		s.serverError(w, "get trainee", err)
		return
	}
	recs, err := s.store.ListRecordings(r.Context(), id)
	if err != nil {
		s.serverError(w, "list recordings", err)
		return
	}
	out := make([]adminRecording, 0, len(recs))
	for _, rec := range recs {
		v := adminRecording{Recording: rec, TraineeName: strings.TrimSpace(t.FirstName + " " + t.LastName), Score: scoreOf(rec)}
		v.AI = nil // the list stays small; one recording has it all
		if s.cfg.Media != nil && rec.Status != store.RecUploading {
			if u, err := s.cfg.Media.ReadURL(rec.Object, playLinkTTL); err == nil {
				v.PlayURL = u
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"trainee": s.adminTraineeView(r.Context(), t, recs, s.attendanceOf(r.Context(), t.ID)), "recordings": out})
}

// GET /v1/admin/coach/sessions/{id}/recordings: everyone's talks from one
// session, newest first, with who each one is.
func (s *Server) adminListSessionRecordings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	trainees, err := s.store.ListTrainees(ctx)
	if err != nil {
		s.serverError(w, "list trainees", err)
		return
	}
	names := map[int64]string{}
	for _, t := range trainees {
		names[t.ID] = strings.TrimSpace(t.FirstName + " " + t.LastName)
	}
	recs, err := s.store.ListRecordings(ctx, 0)
	if err != nil {
		s.serverError(w, "list recordings", err)
		return
	}
	out := []adminRecording{}
	for _, rec := range recs {
		if rec.SessionID == nil || *rec.SessionID != id || (rec.Status == store.RecUploading && time.Since(rec.CreatedAt) > 3*time.Hour) {
			continue
		}
		v := adminRecording{Recording: rec, TraineeName: names[rec.TraineeID], Score: scoreOf(rec)}
		v.AI, v.Feedback = nil, nil
		if s.cfg.Media != nil && rec.Status != store.RecUploading {
			if u, err := s.cfg.Media.ReadURL(rec.Object, playLinkTTL); err == nil {
				v.PlayURL = u
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"recordings": out})
}

// ------------------------------------------------------------ open for everyone

type openCallView struct {
	Open         bool      `json:"open"`
	OpensAt      time.Time `json:"opensAt"`
	ClosesAt     time.Time `json:"closesAt"`
	SessionID    int64     `json:"sessionId"`
	SessionTitle string    `json:"sessionTitle"`
	Received     int       `json:"received"` // sent from people's phones since it opened
}

// openCallView is what the coach sees: the open call, or nil when none is.
func (s *Server) openCallView(ctx context.Context, recs []store.Recording) *openCallView {
	c, err := s.store.CurrentOpenCall(ctx)
	if err != nil || !time.Now().Before(c.ClosesAt) {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.log.Error("current open call", "err", err)
		}
		return nil
	}
	v := &openCallView{Open: true, OpensAt: c.OpensAt, ClosesAt: c.ClosesAt, SessionID: c.SessionID, SessionTitle: s.sessionsByID(ctx)[c.SessionID].Title}
	for _, r := range recs {
		if r.UploadedBy == "trainee" && r.SessionID != nil && *r.SessionID == c.SessionID && r.Status != store.RecUploading && !r.CreatedAt.Before(c.OpensAt) {
			v.Received++
		}
	}
	return v
}

// POST /v1/admin/coach/open {"action": open|extend|close, "sessionId", "hours"}:
// lets everyone with an account record or upload for some hours. Everything
// they send goes to the session.
func (s *Server) adminOpenCall(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Action    string `json:"action"`
		SessionID int64  `json:"sessionId"`
		Hours     int    `json:"hours"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	ctx, now := r.Context(), time.Now().UTC()
	if in.Action != "close" && (in.Hours < 1 || in.Hours > openCallMaxHours) {
		writeError(w, http.StatusBadRequest, "pick 1 to 24 hours")
		return
	}
	length := time.Duration(in.Hours) * time.Hour
	var err error
	if in.Action == "open" {
		if !s.coachReady(w) {
			return
		}
		if in.SessionID <= 0 {
			writeError(w, http.StatusBadRequest, "pick a session first")
			return
		}
		_, err = s.store.StartOpenCall(ctx, in.SessionID, now.Add(length), uploadWindowMax)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "session not found")
			return
		}
	} else if in.Action == "extend" || in.Action == "close" {
		var c store.OpenCall
		c, err = s.store.CurrentOpenCall(ctx)
		if open := err == nil && now.Before(c.ClosesAt); open && in.Action == "close" {
			_, err = s.store.SetOpenCallClose(ctx, c.ID, now)
		} else if open {
			closes := c.ClosesAt.Add(length)
			if limit := now.Add(openCallMaxHours * time.Hour); closes.After(limit) {
				closes = limit
			}
			_, err = s.store.SetOpenCallClose(ctx, c.ID, closes)
		} else if in.Action == "extend" && (err == nil || errors.Is(err, store.ErrNotFound)) {
			coachError(w, http.StatusConflict, "closed", "it has already closed: open it again")
			return
		} else if errors.Is(err, store.ErrNotFound) {
			err = nil // nothing to close
		}
	} else {
		writeError(w, http.StatusBadRequest, "action must be open, extend or close")
		return
	}
	if err != nil {
		s.serverError(w, "open call", err)
		return
	}
	recs, _ := s.store.ListRecordings(ctx, 0)
	writeJSON(w, http.StatusOK, map[string]any{"open": s.openCallView(ctx, recs)})
}

// GET /v1/coach/open: whether everyone can record right now. Visitors see it
// too, so they can sign up and take part.
func (s *Server) coachOpen(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"open": false}
	c, err := s.store.CurrentOpenCall(r.Context())
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.serverError(w, "current open call", err)
		return
	}
	if err == nil && time.Now().Before(c.ClosesAt) && s.cfg.Media != nil {
		out = map[string]any{"open": true, "closesAt": c.ClosesAt, "sessionTitle": s.sessionsByID(r.Context())[c.SessionID].Title}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

type newRecording struct {
	TraineeID       int64   `json:"traineeId"`
	SessionID       int64   `json:"sessionId"`
	Kind            string  `json:"kind"`
	ContentType     string  `json:"contentType"`
	Size            int64   `json:"size"`
	DurationSeconds float64 `json:"durationSeconds"`
	Topic           string  `json:"topic"`
}

// checkNewRecording validates the request and returns the file extension.
func checkNewRecording(w http.ResponseWriter, in *newRecording) (string, bool) {
	types, ok := coachContentTypes[in.Kind]
	if !ok {
		coachError(w, http.StatusBadRequest, "bad_kind", "kind must be video or audio")
		return "", false
	}
	in.ContentType = strings.ToLower(strings.TrimSpace(strings.SplitN(in.ContentType, ";", 2)[0]))
	ext, ok := types[in.ContentType]
	if !ok {
		coachError(w, http.StatusBadRequest, "bad_type", "this file type isn't supported: "+in.ContentType)
		return "", false
	}
	limit := int64(coachMaxVideoBytes)
	if in.Kind == "audio" {
		limit = coachMaxAudioBytes
	}
	if in.Size <= 0 || in.Size > limit {
		coachError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("files can be at most %d MB", limit>>20))
		return "", false
	}
	if in.DurationSeconds > coachMaxSeconds+5 {
		coachError(w, http.StatusBadRequest, "too_long", "recordings can be at most 5 minutes")
		return "", false
	}
	in.Topic = clip(strings.TrimSpace(in.Topic), 200)
	return ext, true
}

// attend keeps that they came to the talk's session, even if the talk is
// deleted later.
func (s *Server) attend(ctx context.Context, rec store.Recording) {
	if rec.SessionID == nil {
		return
	}
	if err := s.store.AddAttendance(ctx, *rec.SessionID, rec.TraineeID); err != nil {
		s.log.Error("add attendance", "err", err)
	}
}

// createRecording saves the row and returns it with a signed upload link.
func (s *Server) createRecording(w http.ResponseWriter, r *http.Request, in newRecording, ext, by string) {
	rec := store.Recording{
		TraineeID: in.TraineeID, Kind: in.Kind, ContentType: in.ContentType, Topic: in.Topic, UploadedBy: by,
		Status: store.RecUploading, DurationSeconds: max(0, in.DurationSeconds),
		Object: fmt.Sprintf("coach/%d/%s.%s", in.TraineeID, randomToken(12), ext),
	}
	if in.SessionID > 0 {
		sid := in.SessionID
		rec.SessionID = &sid
	}
	rec, err := s.store.AddRecording(r.Context(), rec)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee or session not found")
		return
	}
	if err != nil {
		s.serverError(w, "add recording", err)
		return
	}
	s.attend(r.Context(), rec)
	link, err := s.cfg.Media.UploadURL(rec.Object, rec.ContentType, uploadLinkTTL)
	if err != nil {
		s.serverError(w, "sign upload link", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"recording": rec,
		"upload":    map[string]any{"url": link, "method": "PUT", "headers": map[string]string{"Content-Type": rec.ContentType}},
	})
}

// POST /v1/admin/coach/recordings: starts a recording for an attendee.
func (s *Server) adminNewRecording(w http.ResponseWriter, r *http.Request) {
	if !s.coachReady(w) {
		return
	}
	var in newRecording
	if !decodeJSON(w, r, &in) {
		return
	}
	ext, ok := checkNewRecording(w, &in)
	if !ok {
		return
	}
	if _, err := s.store.GetTrainee(r.Context(), in.TraineeID); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee not found")
		return
	} else if err != nil {
		s.serverError(w, "get trainee", err)
		return
	}
	s.createRecording(w, r, in, ext, "coach")
}

// POST /v1/admin/coach/recordings/{id}/uploaded and .../analyze: runs the
// AI on the uploaded file and answers when the draft is ready.
func (s *Server) adminRecordingUploaded(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	var in struct {
		DurationSeconds float64 `json:"durationSeconds"`
	}
	if r.ContentLength != 0 && !decodeJSON(w, r, &in) {
		return
	}
	rec, err := s.store.GetRecording(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	if err != nil {
		s.serverError(w, "get recording", err)
		return
	}
	if rec.Status == store.RecShared {
		coachError(w, http.StatusConflict, "shared", "this feedback is already shared: stop sharing it first to run the AI again")
		return
	}
	s.finishUpload(w, r, rec, in.DurationSeconds, true)
}

func (s *Server) finishUpload(w http.ResponseWriter, r *http.Request, rec store.Recording, duration float64, admin bool) {
	if !s.coachReady(w) {
		return
	}
	if duration > 0 && rec.DurationSeconds == 0 {
		d := min(duration, coachMaxSeconds+5)
		rec.DurationSeconds = d
		if _, err := s.store.UpdateRecording(r.Context(), rec.ID, store.RecordingUpdate{DurationSeconds: &d}); err != nil {
			s.serverError(w, "update recording", err)
			return
		}
	}
	// Keep going if the phone leaves the page: the coach sees the result later.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Minute)
	defer cancel()
	rec = s.analyzeRecording(ctx, rec)
	if admin {
		out := adminRecording{Recording: rec}
		if u, err := s.cfg.Media.ReadURL(rec.Object, playLinkTTL); err == nil {
			out.PlayURL = u
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	writeJSON(w, http.StatusOK, s.traineeView(rec, s.sessionsByID(ctx), true))
}

// analyzeRecording transcribes the file from storage and has the coach AI
// draft the feedback. Failures are saved on the recording.
func (s *Server) analyzeRecording(ctx context.Context, rec store.Recording) store.Recording {
	fail := func(msg string, err error) store.Recording {
		if err != nil {
			s.log.Error("coach: analyze", "recording", rec.ID, "err", err)
		}
		st := store.RecFailed
		out, uerr := s.store.UpdateRecording(ctx, rec.ID, store.RecordingUpdate{Status: &st, Error: &msg})
		if uerr != nil {
			s.log.Error("coach: save failure", "err", uerr)
			rec.Status, rec.Error = st, msg
			return rec
		}
		return out
	}
	urlT, ok := s.cfg.Transcriber.(speech.URLTranscriber)
	if !ok || s.cfg.Coach == nil {
		return fail("The AI coach isn't set up on the server yet.", nil)
	}
	st, none := store.RecAnalysing, ""
	if updated, err := s.store.UpdateRecording(ctx, rec.ID, store.RecordingUpdate{Status: &st, Error: &none}); err == nil {
		rec = updated
	}
	link, err := s.cfg.Media.ReadURL(rec.Object, 30*time.Minute)
	if err != nil {
		return fail("The recording couldn't be read.", err)
	}
	sttCtx, cancel := context.WithTimeout(ctx, 150*time.Second)
	words, err := urlT.TranscribeURL(sttCtx, link, coachLang)
	cancel()
	if errors.Is(err, speech.ErrBadAudio) {
		return fail("The recording couldn't be read. Check that the upload finished, then try again.", err)
	}
	if err != nil {
		return fail("Transcription failed. Please try again.", err)
	}
	tokens, metrics := speech.Analyze(words, coachLang)
	if metrics.WordCount < minSpeechWords {
		return fail("We couldn't hear enough speech in this recording.", nil)
	}
	duration := rec.DurationSeconds
	if duration <= 0 {
		duration = tokens[len(tokens)-1].E
	}
	if duration > coachMaxSeconds+10 {
		return fail("This recording is longer than 5 minutes.", nil)
	}
	duration = min(duration, coachMaxSeconds)
	coachCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	fb, err := s.cfg.Coach.Evaluate(coachCtx, speech.CoachInput{
		Topic: rec.Topic, Lang: coachLang, DurationSeconds: duration, Metrics: metrics,
		Transcript: speech.PromptTranscript(tokens),
	})
	cancel()
	if err != nil {
		return fail("The AI couldn't review this recording. Please try again.", err)
	}
	ai := coachAI{
		speechBody: speechBody{Topic: rec.Topic, Lang: coachLang, DurationSeconds: duration, Overall: fb.Overall, Scores: fb.Scores,
			Story: &fb.Story, Metrics: &metrics, Moments: fb.Moments, Strengths: fb.Strengths, NextStep: fb.NextStep, Transcript: tokens},
		Draft: draftFeedback(fb),
	}
	aiRaw, _ := json.Marshal(ai)
	draftRaw, _ := json.Marshal(ai.Draft)
	review := store.RecReview
	out, err := s.store.UpdateRecording(ctx, rec.ID, store.RecordingUpdate{
		Status: &review, Error: &none, DurationSeconds: &duration, AI: aiRaw, Feedback: draftRaw,
	})
	if err != nil {
		s.log.Error("coach: save analysis", "err", err)
		return rec
	}
	return out
}

func (s *Server) adminGetRecording(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	rec, err := s.store.GetRecording(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	if err != nil {
		s.serverError(w, "get recording", err)
		return
	}
	out := adminRecording{Recording: rec}
	if t, err := s.store.GetTrainee(r.Context(), rec.TraineeID); err == nil {
		out.TraineeName = strings.TrimSpace(t.FirstName + " " + t.LastName)
	}
	if s.cfg.Media != nil && rec.Status != store.RecUploading {
		if u, err := s.cfg.Media.ReadURL(rec.Object, playLinkTTL); err == nil {
			out.PlayURL = u
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// PATCH /v1/admin/coach/recordings/{id}: edit the feedback and note, move it
// to another session, and share it with the attendee (or stop sharing).
func (s *Server) adminUpdateRecording(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	var in struct {
		Feedback   *coachFeedback `json:"feedback"`
		CoachNote  *string        `json:"coachNote"`
		CoachScore *int           `json:"coachScore"` // 1 to 10, 0 clears it
		SessionID  *int64         `json:"sessionId"`
		Shared     *bool          `json:"shared"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	rec, err := s.store.GetRecording(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	if err != nil {
		s.serverError(w, "get recording", err)
		return
	}
	var upd store.RecordingUpdate
	if in.Feedback != nil {
		upd.Feedback, _ = json.Marshal(cleanFeedback(*in.Feedback))
	}
	if in.CoachNote != nil {
		note := clip(strings.TrimSpace(*in.CoachNote), 2000)
		upd.CoachNote = &note
	}
	if in.CoachScore != nil {
		if *in.CoachScore < 0 || *in.CoachScore > 10 {
			writeError(w, http.StatusBadRequest, "the rating is from 1 to 10")
			return
		}
		upd.CoachScore = in.CoachScore
	}
	if in.SessionID != nil {
		upd.SessionID = in.SessionID
	}
	if in.Shared != nil {
		if rec.Status != store.RecReview && rec.Status != store.RecShared {
			coachError(w, http.StatusConflict, "not_ready", "the AI feedback isn't ready yet")
			return
		}
		st := store.RecReview
		if *in.Shared {
			st = store.RecShared
		}
		upd.Status, upd.Shared = &st, in.Shared
		if *in.Shared && rec.Status == store.RecShared {
			upd.Shared = nil // keep the first shared time
		}
	}
	rec, err = s.store.UpdateRecording(r.Context(), id, upd)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "attendee or session not found")
		return
	}
	if err != nil {
		s.serverError(w, "update recording", err)
		return
	}
	if in.SessionID != nil {
		s.attend(r.Context(), rec)
	}
	writeJSON(w, http.StatusOK, adminRecording{Recording: rec})
}

func (s *Server) adminDeleteRecording(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	rec, err := s.store.GetRecording(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}
	if err != nil {
		s.serverError(w, "get recording", err)
		return
	}
	s.deleteMedia(r.Context(), rec)
	if err := s.store.DeleteRecording(r.Context(), id); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.serverError(w, "delete recording", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// ------------------------------------------------------------ attendees

// GET /v1/coach/me: whether the section is unlocked, the upload window, and
// the attendee's recordings and progress.
func (s *Server) coachMe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(ctx)
	out := map[string]any{"linked": false, "requested": false, "window": nil, "recordings": []traineeRecording{}, "progress": []scoreLine{}}
	reqs, err := s.store.ListCoachRequests(ctx)
	if err != nil {
		s.serverError(w, "list coach requests", err)
		return
	}
	for _, q := range reqs {
		if q.UID == u.UID {
			out["requested"] = true
		}
	}
	now := time.Now()
	call, err := s.store.CurrentOpenCall(ctx)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.serverError(w, "current open call", err)
		return
	}
	everyone := err == nil && now.Before(call.ClosesAt) && s.cfg.Media != nil
	if everyone {
		// No window of their own until they send something.
		out["window"] = viewWindow(store.UploadWindow{ClosesAt: call.ClosesAt, MaxUploads: call.MaxUploads, SessionID: call.SessionID}, now)
		out["openFor"] = s.sessionsByID(ctx)[call.SessionID].Title
	}
	t, err := s.store.GetTraineeByUID(ctx, u.UID)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if err != nil {
		s.serverError(w, "get trainee", err)
		return
	}
	out["linked"], out["firstName"] = true, t.FirstName
	sentAll := false
	if everyone {
		if win, err := s.store.GetOpenCallWindow(ctx, call.ID, t.ID); err == nil {
			out["window"] = viewWindow(win, now)
			sentAll = win.Used >= win.MaxUploads
		}
	}
	if win, err := s.store.CurrentUploadWindow(ctx, t.ID); err == nil {
		own := viewWindow(win, now)
		if !everyone || (sentAll && own.Open) {
			out["window"] = own
			delete(out, "openFor")
		}
	}
	recs, err := s.store.ListRecordings(ctx, t.ID)
	if err != nil {
		s.serverError(w, "list recordings", err)
		return
	}
	sessions := s.sessionsByID(ctx)
	views := []traineeRecording{}
	progress := []scoreLine{}
	for _, rec := range recs {
		if rec.Status == store.RecUploading && time.Since(rec.CreatedAt) > 3*time.Hour {
			continue // an upload that never finished
		}
		v := s.traineeView(rec, sessions, false)
		views = append(views, v)
		if v.Score != nil {
			progress = append([]scoreLine{*v.Score}, progress...) // oldest first
		}
	}
	out["recordings"], out["progress"] = views, progress
	writeJSON(w, http.StatusOK, out)
}

// POST /v1/coach/claim {"code"}: joins the invite's profile to this account.
func (s *Server) coachClaim(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	code := strings.TrimSpace(in.Code)
	if code == "" || len(code) > 100 {
		coachError(w, http.StatusBadRequest, "invalid", "this link isn't valid")
		return
	}
	u := userFrom(r.Context())
	// Opening the same link again after it worked is fine.
	traineeID, err := s.store.UseInvite(r.Context(), hashInvite(code), time.Now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		coachError(w, http.StatusNotFound, "invalid", "this link isn't valid")
		return
	case errors.Is(err, store.ErrUsed):
		if _, terr := s.store.GetTraineeByUID(r.Context(), u.UID); terr == nil {
			writeJSON(w, http.StatusOK, map[string]bool{"linked": true})
			return
		}
		coachError(w, http.StatusGone, "used", "this link has already been used: ask your coach for a new one")
		return
	case errors.Is(err, store.ErrExpired):
		coachError(w, http.StatusGone, "expired", "this link has expired: ask your coach for a new one")
		return
	case err != nil:
		s.serverError(w, "use invite", err)
		return
	}
	if _, err := s.store.LinkTrainee(r.Context(), traineeID, u.UID); errors.Is(err, store.ErrConflict) {
		coachError(w, http.StatusConflict, "other_account", "this link belongs to another account")
		return
	} else if errors.Is(err, store.ErrNotFound) {
		coachError(w, http.StatusNotFound, "invalid", "this link isn't valid")
		return
	} else if err != nil {
		s.serverError(w, "link trainee", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"linked": true})
}

// POST /v1/coach/request: "Let my coach record me".
func (s *Server) coachRequest(w http.ResponseWriter, r *http.Request) {
	if err := s.store.AddCoachRequest(r.Context(), userFrom(r.Context()).UID); err != nil {
		s.serverError(w, "add coach request", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"requested": true})
}

// POST /v1/coach/recordings: an attendee starts an upload during their window.
func (s *Server) coachNewRecording(w http.ResponseWriter, r *http.Request) {
	if !s.coachReady(w) {
		return
	}
	var in newRecording
	if !decodeJSON(w, r, &in) {
		return
	}
	ext, ok := checkNewRecording(w, &in)
	if !ok {
		return
	}
	u := userFrom(r.Context())
	done, full := s.openCallRecording(w, r, *u, in, ext)
	if done {
		return
	}
	t, err := s.store.GetTraineeByUID(r.Context(), u.UID)
	if errors.Is(err, store.ErrNotFound) {
		coachError(w, http.StatusForbidden, "locked", "ask your coach to open recording for you")
		return
	}
	if err != nil {
		s.serverError(w, "get trainee", err)
		return
	}
	win, err := s.store.CurrentUploadWindow(r.Context(), t.ID)
	if errors.Is(err, store.ErrNotFound) {
		if full {
			coachError(w, http.StatusForbidden, "full", "you've sent the most recordings for now")
			return
		}
		coachError(w, http.StatusForbidden, "closed", "recording is closed: ask your coach to open it again")
		return
	}
	if err != nil {
		s.serverError(w, "current upload window", err)
		return
	}
	took, err := s.store.TakeUploadSlot(r.Context(), win.ID, time.Now())
	if err != nil {
		s.serverError(w, "take upload slot", err)
		return
	}
	if !took {
		code, msg := "closed", "recording is closed: ask your coach to open it again"
		if full || time.Now().Before(win.ClosesAt) {
			code, msg = "full", "you've sent the most recordings for this hour: ask your coach for more"
		}
		coachError(w, http.StatusForbidden, code, msg)
		return
	}
	in.TraineeID, in.SessionID = t.ID, win.SessionID
	s.createRecording(w, r, in, ext, "trainee")
}

// openCallRecording starts an upload while recording is open for everyone,
// making the person's attendee profile the first time. done means it
// answered; full means they've already sent the most they can.
func (s *Server) openCallRecording(w http.ResponseWriter, r *http.Request, u store.User, in newRecording, ext string) (done, full bool) {
	ctx := r.Context()
	call, err := s.store.CurrentOpenCall(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return false, false
	}
	if err != nil {
		s.serverError(w, "current open call", err)
		return true, false
	}
	at := time.Now().Add(-openCallGrace)
	if !at.Before(call.ClosesAt) {
		return false, false
	}
	t, err := s.traineeForUser(ctx, u)
	if err != nil {
		s.serverError(w, "trainee for open call", err)
		return true, false
	}
	win, err := s.store.JoinOpenCall(ctx, call.ID, t.ID)
	if err != nil {
		s.serverError(w, "join open call", err)
		return true, false
	}
	took, err := s.store.TakeUploadSlot(ctx, win.ID, at)
	if err != nil {
		s.serverError(w, "take upload slot", err)
		return true, false
	}
	if !took {
		return false, true
	}
	if err := s.store.DeleteCoachRequest(ctx, u.UID); err != nil {
		s.log.Error("delete coach request", "err", err)
	}
	in.TraineeID, in.SessionID = t.ID, call.SessionID
	s.createRecording(w, r, in, ext, "trainee")
	return true, false
}

// ownRecording loads one of the signed-in attendee's recordings.
func (s *Server) ownRecording(w http.ResponseWriter, r *http.Request) (store.Recording, bool) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "recording not found")
		return store.Recording{}, false
	}
	t, err := s.store.GetTraineeByUID(r.Context(), userFrom(r.Context()).UID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "recording not found")
		return store.Recording{}, false
	}
	if err != nil {
		s.serverError(w, "get trainee", err)
		return store.Recording{}, false
	}
	rec, err := s.store.GetRecording(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && rec.TraineeID != t.ID) {
		writeError(w, http.StatusNotFound, "recording not found")
		return store.Recording{}, false
	}
	if err != nil {
		s.serverError(w, "get recording", err)
		return store.Recording{}, false
	}
	return rec, true
}

// POST /v1/coach/recordings/{id}/uploaded: the attendee's upload finished.
func (s *Server) coachRecordingUploaded(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.ownRecording(w, r)
	if !ok {
		return
	}
	var in struct {
		DurationSeconds float64 `json:"durationSeconds"`
	}
	if r.ContentLength != 0 && !decodeJSON(w, r, &in) {
		return
	}
	if rec.Status != store.RecUploading || rec.UploadedBy != "trainee" {
		writeJSON(w, http.StatusOK, s.traineeView(rec, s.sessionsByID(r.Context()), true))
		return
	}
	s.finishUpload(w, r, rec, in.DurationSeconds, false)
}

func (s *Server) coachGetRecording(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.ownRecording(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.traineeView(rec, s.sessionsByID(r.Context()), true))
}
