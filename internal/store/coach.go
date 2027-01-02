package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Errors for invite links and linking attendees to accounts.
var (
	ErrExpired  = errors.New("expired")
	ErrUsed     = errors.New("already used")
	ErrConflict = errors.New("conflict")
)

// CoachSession is one in-person training session.
type CoachSession struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	HeldOn    string    `json:"heldOn"` // YYYY-MM-DD
	CreatedAt time.Time `json:"createdAt"`
}

// Attendance is one person at one session.
type Attendance struct {
	SessionID int64
	TraineeID int64
}

// Trainee is someone who attended a coach session. UID is empty until the
// profile is joined to an account.
type Trainee struct {
	ID        int64      `json:"id"`
	FirstName string     `json:"firstName"`
	LastName  string     `json:"lastName"`
	UID       string     `json:"-"`
	LinkedAt  *time.Time `json:"linkedAt"`
	CreatedAt time.Time  `json:"createdAt"`
}

// TraineeUpdate holds changes; nil fields stay as they are.
type TraineeUpdate struct {
	FirstName *string
	LastName  *string
}

// Recording statuses.
const (
	RecUploading = "uploading"
	RecAnalysing = "analysing"
	RecReview    = "review" // AI draft ready for the coach
	RecShared    = "shared" // the attendee can see the feedback
	RecFailed    = "failed"
)

// Recording is one talk, recorded as a video or as voice only.
type Recording struct {
	ID              int64           `json:"id"`
	TraineeID       int64           `json:"traineeId"`
	SessionID       *int64          `json:"sessionId"`
	Kind            string          `json:"kind"` // video or audio
	Object          string          `json:"-"`
	ContentType     string          `json:"contentType"`
	Topic           string          `json:"topic"`
	UploadedBy      string          `json:"uploadedBy"` // coach or trainee
	Status          string          `json:"status"`
	Error           string          `json:"error,omitempty"`
	DurationSeconds float64         `json:"durationSeconds"`
	AI              json.RawMessage `json:"ai,omitempty"`
	Feedback        json.RawMessage `json:"feedback,omitempty"`
	CoachNote       string          `json:"coachNote"`
	CoachScore      *int            `json:"coachScore"` // the coach's own rating, 1 to 10
	CreatedAt       time.Time       `json:"createdAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
	SharedAt        *time.Time      `json:"sharedAt"`
}

// RecordingUpdate holds changes; nil fields stay as they are.
type RecordingUpdate struct {
	Status          *string
	Error           *string
	DurationSeconds *float64
	AI              json.RawMessage
	Feedback        json.RawMessage
	CoachNote       *string
	CoachScore      *int   // 0 clears it
	SessionID       *int64 // 0 clears it
	Shared          *bool  // true sets shared_at to now, false clears it
}

// UploadWindow lets an attendee record or upload from their own phone until
// ClosesAt, at most MaxUploads times.
type UploadWindow struct {
	ID         int64     `json:"id"`
	TraineeID  int64     `json:"traineeId"`
	OpensAt    time.Time `json:"opensAt"`
	ClosesAt   time.Time `json:"closesAt"`
	MaxUploads int       `json:"maxUploads"`
	Used       int       `json:"used"`
	SessionID  int64     `json:"sessionId"` // where the recordings go, 0 for no session
	OpenCallID int64     `json:"-"`         // 0 when the coach opened it for this person alone
}

// OpenCall lets everyone with an account record or upload until ClosesAt, at
// most MaxUploads times each. Everything goes to one session.
type OpenCall struct {
	ID         int64     `json:"id"`
	SessionID  int64     `json:"sessionId"`
	OpensAt    time.Time `json:"opensAt"`
	ClosesAt   time.Time `json:"closesAt"`
	MaxUploads int       `json:"maxUploads"`
}

// CoachRequest is a signed-in person asking the coach for an upload window.
type CoachRequest struct {
	UID       string    `json:"-"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

// CoachStore holds the Training with a coach data.
type CoachStore interface {
	AddCoachSession(ctx context.Context, title, heldOn string) (CoachSession, error)
	ListCoachSessions(ctx context.Context) ([]CoachSession, error)
	// AddAttendance is fine to repeat. An unknown session or trainee is
	// ErrNotFound.
	AddAttendance(ctx context.Context, sessionID, traineeID int64) error
	RemoveAttendance(ctx context.Context, sessionID, traineeID int64) error
	// ListAttendance returns one trainee's sessions, or everyone's with 0.
	ListAttendance(ctx context.Context, traineeID int64) ([]Attendance, error)

	AddTrainee(ctx context.Context, t Trainee) (Trainee, error)
	ListTrainees(ctx context.Context) ([]Trainee, error)
	GetTrainee(ctx context.Context, id int64) (Trainee, error)
	GetTraineeByUID(ctx context.Context, uid string) (Trainee, error)
	UpdateTrainee(ctx context.Context, id int64, upd TraineeUpdate) (Trainee, error)
	DeleteTrainee(ctx context.Context, id int64) error
	// LinkTrainee joins the profile to the account. If the account already
	// has another profile, this one's recordings move into it and this one
	// is deleted; the profile the account ends up with is returned.
	// ErrConflict means the profile belongs to a different account.
	LinkTrainee(ctx context.Context, id int64, uid string) (Trainee, error)
	UnlinkTrainee(ctx context.Context, id int64) error
	FindUserByEmail(ctx context.Context, email string) (User, error)
	// SearchUsers finds accounts whose name or email contains every word of the
	// query, most recently seen first. An empty query lists the latest ones.
	// Profile pictures are left out.
	SearchUsers(ctx context.Context, query string, limit int) ([]User, error)

	AddRecording(ctx context.Context, r Recording) (Recording, error)
	GetRecording(ctx context.Context, id int64) (Recording, error)
	// ListRecordings returns the trainee's recordings newest first; with
	// traineeID 0 it returns everyone's.
	ListRecordings(ctx context.Context, traineeID int64) ([]Recording, error)
	UpdateRecording(ctx context.Context, id int64, upd RecordingUpdate) (Recording, error)
	DeleteRecording(ctx context.Context, id int64) error

	// AddInvite stores a new invite code hash for the trainee.
	AddInvite(ctx context.Context, codeHash string, traineeID int64, expiresAt time.Time) error
	// UseInvite marks the code used and returns its trainee id. It returns
	// ErrNotFound, ErrExpired or ErrUsed when the code can't be used.
	UseInvite(ctx context.Context, codeHash string, now time.Time) (int64, error)

	// OpenUploadWindow replaces the trainee's window with a new one. An unknown
	// trainee or session is ErrNotFound.
	OpenUploadWindow(ctx context.Context, traineeID int64, closesAt time.Time, maxUploads int, sessionID int64) (UploadWindow, error)
	// CurrentUploadWindow returns the latest window the coach opened for this
	// trainee alone (open or not).
	CurrentUploadWindow(ctx context.Context, traineeID int64) (UploadWindow, error)
	SetUploadWindowSession(ctx context.Context, id, sessionID int64) (UploadWindow, error)
	SetUploadWindowClose(ctx context.Context, id int64, closesAt time.Time) (UploadWindow, error)
	// TakeUploadSlot counts one upload against an open window. It returns
	// false when the window has closed or is full.
	TakeUploadSlot(ctx context.Context, id int64, now time.Time) (bool, error)

	// StartOpenCall closes the one before, if it's still open. An unknown
	// session is ErrNotFound.
	StartOpenCall(ctx context.Context, sessionID int64, closesAt time.Time, maxUploads int) (OpenCall, error)
	// CurrentOpenCall returns the latest open call (open or not).
	CurrentOpenCall(ctx context.Context) (OpenCall, error)
	// SetOpenCallClose also moves the closing time of everyone taking part.
	SetOpenCallClose(ctx context.Context, id int64, closesAt time.Time) (OpenCall, error)
	// GetOpenCallWindow is this trainee's window under an open call, or
	// ErrNotFound; JoinOpenCall makes it the first time.
	GetOpenCallWindow(ctx context.Context, callID, traineeID int64) (UploadWindow, error)
	JoinOpenCall(ctx context.Context, callID, traineeID int64) (UploadWindow, error)

	AddCoachRequest(ctx context.Context, uid string) error
	ListCoachRequests(ctx context.Context) ([]CoachRequest, error)
	DeleteCoachRequest(ctx context.Context, uid string) error
}
