package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emadaltaki/public-speaking-backend/internal/speech"
	"github.com/emadaltaki/public-speaking-backend/internal/store"
)

type fakeMedia struct {
	mu      sync.Mutex
	deleted []string
}

func (f *fakeMedia) UploadURL(object, ctype string, _ time.Duration) (string, error) {
	return "https://storage.example/" + object + "?put&ct=" + url.QueryEscape(ctype), nil
}
func (f *fakeMedia) ReadURL(object string, _ time.Duration) (string, error) {
	return "https://storage.example/" + object + "?get", nil
}
func (f *fakeMedia) Delete(_ context.Context, object string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, object)
	return nil
}

type fakeURLSTT struct {
	fakeSTT
	gotURL string
}

func (f *fakeURLSTT) TranscribeURL(_ context.Context, u, lang string) ([]speech.Word, error) {
	f.gotURL, f.got.lang = u, lang
	return f.words, f.err
}

func newCoachServer(t *testing.T) (http.Handler, *store.Memory, *fakeMedia, *fakeURLSTT) {
	t.Helper()
	st := store.NewMemory()
	m := &fakeMedia{}
	stt := &fakeURLSTT{fakeSTT: fakeSTT{words: spokenWords(40)}}
	v := fakeVerifier{
		"coach": {UID: "coach", Email: "s.emadaltaki@gmail.com", EmailVerified: true},
		"alice": {UID: "alice", Email: "alice@example.com", Name: "Alice Smith", EmailVerified: true},
		"bob":   {UID: "bob", Email: "bob@example.com", EmailVerified: true},
	}
	srv := NewServer(Config{
		AdminEmails: []string{"s.emadaltaki@gmail.com"}, SiteURL: "https://speakunshaken.com",
		Media: m, Transcriber: stt, Coach: &fakeCoach{},
	}, st, v, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return srv.Handler(), st, m, stt
}

func num(v any) float64 { f, _ := v.(float64); return f }

func TestCoachFlow(t *testing.T) {
	h, _, media, stt := newCoachServer(t)

	// Only the admin reaches the coach routes.
	if rec, _ := do(t, h, "GET", "/v1/admin/coach", "alice", nil); rec.Code != 403 {
		t.Fatalf("non-admin overview: %d", rec.Code)
	}
	_, me := do(t, h, "GET", "/v1/me", "coach", nil)
	if me["isAdmin"] != true {
		t.Fatalf("coach should be admin: %v", me)
	}

	rec, sess := do(t, h, "POST", "/v1/admin/coach/sessions", "coach", map[string]any{"title": "Toronto", "heldOn": "2027-01-10"})
	if rec.Code != 201 {
		t.Fatalf("add session: %d %v", rec.Code, sess)
	}
	rec, tr := do(t, h, "POST", "/v1/admin/coach/trainees", "coach", map[string]any{"firstName": "Sam", "lastName": "Lee"})
	if rec.Code != 201 || tr["linked"] != false {
		t.Fatalf("add trainee: %d %v", rec.Code, tr)
	}
	tid := int64(num(tr["id"]))
	path := "/v1/admin/coach/trainees/" + itoa(tid)

	newRec := map[string]any{"traineeId": tid, "sessionId": num(sess["id"]), "kind": "audio", "contentType": "audio/webm;codecs=opus", "size": 300000, "durationSeconds": 50}
	rec, created := do(t, h, "POST", "/v1/admin/coach/recordings", "coach", newRec)
	if rec.Code != 201 {
		t.Fatalf("new recording: %d %v", rec.Code, created)
	}
	upload := created["upload"].(map[string]any)
	if !strings.Contains(upload["url"].(string), "?put") || upload["headers"].(map[string]any)["Content-Type"] != "audio/webm" {
		t.Fatalf("upload link: %v", upload)
	}
	rid := itoa(int64(num(created["recording"].(map[string]any)["id"])))

	rec, analysed := do(t, h, "POST", "/v1/admin/coach/recordings/"+rid+"/uploaded", "coach", map[string]any{"durationSeconds": 50})
	if rec.Code != 200 || analysed["status"] != "review" || !strings.HasSuffix(stt.gotURL, "?get") || stt.got.lang != "en" {
		t.Fatalf("analyse: %d %v (stt %q)", rec.Code, analysed, stt.gotURL)
	}
	draft := analysed["feedback"].(map[string]any)
	if draft["nextStep"] != "Slow down." || len(draft["workOn"].([]any)) != 1 {
		t.Fatalf("draft: %v", draft)
	}

	// The attendee page has the talk, its numbers and a link to play it together.
	_, page := do(t, h, "GET", path+"/recordings", "coach", nil)
	first := page["recordings"].([]any)[0].(map[string]any)
	score, _ := first["score"].(map[string]any)
	if first["playUrl"] == nil || first["ai"] != nil || score == nil || num(score["durationSeconds"]) != 50 || first["feedback"] == nil {
		t.Fatalf("attendee page: %v", first)
	}

	// Coming to a session is kept apart from talks; someone with a talk there
	// can't be taken off.
	sid := itoa(int64(num(sess["id"])))
	came := func(body map[string]any, id any) map[string]any {
		for _, x := range body["sessions"].([]any) {
			if x := x.(map[string]any); num(x["id"]) == num(id) {
				return x
			}
		}
		return nil
	}
	if at := came(page["trainee"].(map[string]any), sess["id"]); at == nil || num(at["talks"]) != 1 || num(at["toReview"]) != 1 {
		t.Fatalf("a talk counts as coming: %v", page["trainee"])
	}
	if rec, body := do(t, h, "DELETE", "/v1/admin/coach/sessions/"+sid+"/attendees/"+itoa(tid), "coach", nil); rec.Code != 409 || body["code"] != "has_talks" {
		t.Fatalf("remove with talks: %d %v", rec.Code, body)
	}
	_, today := do(t, h, "POST", "/v1/admin/coach/sessions", "coach", map[string]any{"title": "Today", "heldOn": "2027-01-17"})
	todayPath := "/v1/admin/coach/sessions/" + itoa(int64(num(today["id"]))) + "/attendees"
	if rec, _ := do(t, h, "POST", todayPath, "alice", map[string]any{"traineeId": tid}); rec.Code != 403 {
		t.Fatalf("non-admin adding: %d", rec.Code)
	}
	if rec, body := do(t, h, "POST", todayPath, "coach", map[string]any{"traineeId": tid}); rec.Code != 200 || came(body, today["id"]) == nil || num(came(body, today["id"])["talks"]) != 0 {
		t.Fatalf("add attendee: %d %v", rec.Code, body)
	}
	if rec, body := do(t, h, "DELETE", todayPath+"/"+itoa(tid), "coach", nil); rec.Code != 200 || came(body, today["id"]) != nil {
		t.Fatalf("remove attendee: %d %v", rec.Code, body)
	}
	if rec, _ := do(t, h, "POST", todayPath, "coach", map[string]any{"traineeId": 999}); rec.Code != 404 {
		t.Fatalf("unknown attendee: %d", rec.Code)
	}
	if rec, _ := do(t, h, "POST", "/v1/admin/coach/sessions/999/attendees", "coach", map[string]any{"traineeId": tid}); rec.Code != 404 {
		t.Fatalf("unknown session: %d", rec.Code)
	}
	do(t, h, "POST", todayPath, "coach", map[string]any{"traineeId": tid})

	// An invite joins the profile to Alice's account; the link works once.
	rec, inv := do(t, h, "POST", path+"/invite", "coach", nil)
	if rec.Code != 200 || !strings.HasPrefix(inv["url"].(string), "https://speakunshaken.com/training?invite=") {
		t.Fatalf("invite: %d %v", rec.Code, inv)
	}
	code := strings.SplitN(inv["url"].(string), "invite=", 2)[1]
	_, mine := do(t, h, "GET", "/v1/coach/me", "alice", nil)
	if mine["linked"] != false {
		t.Fatalf("alice before claim: %v", mine)
	}
	if rec, body := do(t, h, "POST", "/v1/coach/claim", "alice", map[string]any{"code": code}); rec.Code != 200 {
		t.Fatalf("claim: %d %v", rec.Code, body)
	}
	if rec, body := do(t, h, "POST", "/v1/coach/claim", "bob", map[string]any{"code": code}); rec.Code != 410 || body["code"] != "used" {
		t.Fatalf("second claim: %d %v", rec.Code, body)
	}
	if rec, _ := do(t, h, "POST", "/v1/coach/claim", "alice", map[string]any{"code": code}); rec.Code != 200 {
		t.Fatalf("alice opening her link again: %d", rec.Code)
	}

	// Until the coach shares it, Alice sees the recording without feedback.
	_, mine = do(t, h, "GET", "/v1/coach/me", "alice", nil)
	recs := mine["recordings"].([]any)
	if mine["linked"] != true || len(recs) != 1 || recs[0].(map[string]any)["status"] != "waiting" || recs[0].(map[string]any)["feedback"] != nil {
		t.Fatalf("alice waiting: %v", mine)
	}
	if rec, body := do(t, h, "GET", "/v1/coach/recordings/"+rid, "bob", nil); rec.Code != 404 {
		t.Fatalf("bob reading alice's recording: %d %v", rec.Code, body)
	}

	// A rating stays with the coach until the talk is shared, and is 1 to 10.
	if rec, body := do(t, h, "PATCH", "/v1/admin/coach/recordings/"+rid, "coach", map[string]any{"coachScore": 11}); rec.Code != 400 {
		t.Fatalf("rating of 11: %d %v", rec.Code, body)
	}
	if rec, body := do(t, h, "PATCH", "/v1/admin/coach/recordings/"+rid, "coach", map[string]any{"coachScore": 8}); rec.Code != 200 || num(body["coachScore"]) != 8 {
		t.Fatalf("rating of 8: %d %v", rec.Code, body)
	}
	if _, one := do(t, h, "GET", "/v1/coach/recordings/"+rid, "alice", nil); one["coachScore"] != nil {
		t.Fatalf("alice sees the rating before it's shared: %v", one)
	}

	// The coach edits, adds a note and shares.
	rec, shared := do(t, h, "PATCH", "/v1/admin/coach/recordings/"+rid, "coach", map[string]any{
		"feedback":  map[string]any{"wentWell": []string{"Clear opening", " "}, "workOn": []string{"Fewer ums"}, "nextStep": "Pause."},
		"coachNote": "Great first talk!", "shared": true,
	})
	if rec.Code != 200 || shared["status"] != "shared" {
		t.Fatalf("share: %d %v", rec.Code, shared)
	}
	_, one := do(t, h, "GET", "/v1/coach/recordings/"+rid, "alice", nil)
	fb := one["feedback"].(map[string]any)
	if one["status"] != "shared" || one["coachNote"] != "Great first talk!" || num(one["coachScore"]) != 8 || len(fb["wentWell"].([]any)) != 1 || one["playUrl"] == "" || one["sessionTitle"] != "Toronto" || one["sessionDate"] != "2027-01-10" || num(one["sessionId"]) != num(sess["id"]) {
		t.Fatalf("alice shared view: %v", one)
	}
	_, mine = do(t, h, "GET", "/v1/coach/me", "alice", nil)
	if len(mine["progress"].([]any)) != 1 {
		t.Fatalf("progress: %v", mine["progress"])
	}

	// Recording from her own phone needs a window from the coach.
	self := map[string]any{"kind": "video", "contentType": "video/mp4", "size": 20 << 20, "durationSeconds": 60}
	if rec, body := do(t, h, "POST", "/v1/coach/recordings", "alice", self); rec.Code != 403 || body["code"] != "closed" {
		t.Fatalf("no window: %d %v", rec.Code, body)
	}
	do(t, h, "POST", "/v1/coach/request", "alice", nil)
	_, ov := do(t, h, "GET", "/v1/admin/coach", "coach", nil)
	if reqs := ov["requests"].([]any); len(reqs) != 1 || reqs[0].(map[string]any)["email"] != "alice@example.com" {
		t.Fatalf("requests: %v", ov["requests"])
	}
	if rec, _ := do(t, h, "POST", "/v1/admin/coach/windows", "coach", map[string]any{"email": "alice@example.com", "sessionId": 999}); rec.Code != 404 {
		t.Fatalf("window for an unknown session: %d", rec.Code)
	}
	rec, win := do(t, h, "POST", "/v1/admin/coach/windows", "coach", map[string]any{"email": "ALICE@example.com", "sessionId": num(sess["id"])})
	if rec.Code != 200 || win["window"].(map[string]any)["open"] != true {
		t.Fatalf("open window: %d %v", rec.Code, win)
	}
	_, ov = do(t, h, "GET", "/v1/admin/coach", "coach", nil)
	if len(ov["requests"].([]any)) != 0 || len(ov["trainees"].([]any)) != 1 {
		t.Fatalf("after window: %v", ov)
	}
	// The coach picks another session while it's open; an attendee can't.
	if num(win["window"].(map[string]any)["sessionId"]) != num(sess["id"]) {
		t.Fatalf("window session: %v", win)
	}
	if rec, body := do(t, h, "POST", path+"/window", "coach", map[string]any{"action": "session", "sessionId": num(today["id"])}); rec.Code != 200 || num(body["window"].(map[string]any)["sessionId"]) != num(today["id"]) {
		t.Fatalf("move window: %d %v", rec.Code, body)
	}
	self["sessionId"] = num(sess["id"])
	for i := 0; i < 3; i++ {
		if rec, body := do(t, h, "POST", "/v1/coach/recordings", "alice", self); rec.Code != 201 || num(body["recording"].(map[string]any)["sessionId"]) != num(today["id"]) {
			t.Fatalf("self upload %d: %d %v", i, rec.Code, body)
		}
	}
	if rec, body := do(t, h, "POST", "/v1/coach/recordings", "alice", self); rec.Code != 403 || body["code"] != "full" {
		t.Fatalf("fourth upload: %d %v", rec.Code, body)
	}
	do(t, h, "POST", path+"/window", "coach", map[string]any{"action": "close"})
	_, mine = do(t, h, "GET", "/v1/coach/me", "alice", nil)
	if mine["window"].(map[string]any)["open"] != false {
		t.Fatalf("closed window: %v", mine["window"])
	}

	// Deleting the attendee removes the files too.
	if rec, _ := do(t, h, "DELETE", path, "coach", nil); rec.Code != 200 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if len(media.deleted) != 4 {
		t.Fatalf("deleted files: %v", media.deleted)
	}
	_, mine = do(t, h, "GET", "/v1/coach/me", "alice", nil)
	if mine["linked"] != false {
		t.Fatalf("after delete: %v", mine)
	}
}

func TestCoachAddsPeopleFromUserSearch(t *testing.T) {
	h, _, _, _ := newCoachServer(t)
	for _, who := range []string{"coach", "alice", "bob"} {
		do(t, h, "GET", "/v1/me", who, nil) // signs them up
	}
	search := func(q string) []any {
		t.Helper()
		rec, body := do(t, h, "GET", "/v1/admin/coach/users?q="+url.QueryEscape(q), "coach", nil)
		if rec.Code != 200 {
			t.Fatalf("search %q: %d %v", q, rec.Code, body)
		}
		return body["users"].([]any)
	}
	if rec, _ := do(t, h, "GET", "/v1/admin/coach/users?q=a", "alice", nil); rec.Code != 403 {
		t.Fatalf("an attendee searching users: %d", rec.Code)
	}
	if all := search(""); len(all) != 2 { // everyone but the coach
		t.Fatalf("latest users: %v", all)
	}
	found := search("SMITH al")
	if len(found) != 1 || found[0].(map[string]any)["uid"] != "alice" || found[0].(map[string]any)["traineeId"] != nil {
		t.Fatalf("by last name: %v", found)
	}
	rec, tr := do(t, h, "POST", "/v1/admin/coach/trainees", "coach", map[string]any{"uid": "alice"})
	if rec.Code != 201 || tr["firstName"] != "Alice" || tr["lastName"] != "Smith" || tr["linked"] != true || tr["email"] != "alice@example.com" {
		t.Fatalf("add from search: %d %v", rec.Code, tr)
	}
	if rec, again := do(t, h, "POST", "/v1/admin/coach/trainees", "coach", map[string]any{"uid": "alice"}); rec.Code != 201 || again["id"] != tr["id"] {
		t.Fatalf("adding twice: %d %v", rec.Code, again)
	}
	if found = search("alice@"); num(found[0].(map[string]any)["traineeId"]) != num(tr["id"]) {
		t.Fatalf("already an attendee: %v", found)
	}
	if rec, _ := do(t, h, "POST", "/v1/admin/coach/trainees", "coach", map[string]any{"uid": "nobody"}); rec.Code != 404 {
		t.Fatalf("unknown account: %d", rec.Code)
	}
}

func TestCoachWindowByEmailCreatesProfile(t *testing.T) {
	h, _, _, _ := newCoachServer(t)
	if rec, body := do(t, h, "POST", "/v1/admin/coach/windows", "coach", map[string]any{"email": "nobody@example.com"}); rec.Code != 404 || body["code"] != "no_account" {
		t.Fatalf("unknown email: %d %v", rec.Code, body)
	}
	do(t, h, "GET", "/v1/me", "alice", nil) // Alice has signed in once
	rec, win := do(t, h, "POST", "/v1/admin/coach/windows", "coach", map[string]any{"email": "alice@example.com"})
	if rec.Code != 200 {
		t.Fatalf("window: %d %v", rec.Code, win)
	}
	tr := win["trainee"].(map[string]any)
	if tr["firstName"] != "Alice" || tr["lastName"] != "Smith" || tr["linked"] != true {
		t.Fatalf("trainee: %v", tr)
	}
	_, me := do(t, h, "GET", "/v1/me", "alice", nil)
	if me["coachLinked"] != true {
		t.Fatalf("me: %v", me)
	}
}

func TestCoachInviteMergesIntoExistingProfile(t *testing.T) {
	h, st, _, _ := newCoachServer(t)
	ctx := context.Background()
	do(t, h, "GET", "/v1/me", "alice", nil)
	linked, _ := st.AddTrainee(ctx, store.Trainee{FirstName: "Alice", UID: "alice"})
	other, _ := st.AddTrainee(ctx, store.Trainee{FirstName: "Alicia"})
	r, _ := st.AddRecording(ctx, store.Recording{TraineeID: other.ID, Kind: "audio", Object: "x", ContentType: "audio/webm", UploadedBy: "coach", Status: store.RecReview})
	_, inv := do(t, h, "POST", "/v1/admin/coach/trainees/"+itoa(other.ID)+"/invite", "coach", nil)
	code := strings.SplitN(inv["url"].(string), "invite=", 2)[1]
	if rec, body := do(t, h, "POST", "/v1/coach/claim", "alice", map[string]any{"code": code}); rec.Code != 200 {
		t.Fatalf("claim: %d %v", rec.Code, body)
	}
	got, _ := st.GetRecording(ctx, r.ID)
	if got.TraineeID != linked.ID {
		t.Fatalf("recording should move to alice's profile, is on %d", got.TraineeID)
	}
	if _, err := st.GetTrainee(ctx, other.ID); err != store.ErrNotFound {
		t.Fatalf("merged profile should be gone: %v", err)
	}
}

func TestCoachExpiredInvite(t *testing.T) {
	h, st, _, _ := newCoachServer(t)
	ctx := context.Background()
	tr, _ := st.AddTrainee(ctx, store.Trainee{FirstName: "Sam"})
	_ = st.AddInvite(ctx, hashInvite("old"), tr.ID, time.Now().Add(-time.Minute))
	if rec, body := do(t, h, "POST", "/v1/coach/claim", "alice", map[string]any{"code": "old"}); rec.Code != 410 || body["code"] != "expired" {
		t.Fatalf("expired: %d %v", rec.Code, body)
	}
}

func TestCoachNeedsVerifiedAdmin(t *testing.T) {
	st := store.NewMemory()
	v := fakeVerifier{"fake": {UID: "fake", Email: "s.emadaltaki@gmail.com"}} // email not verified
	h := NewServer(Config{AdminEmails: []string{"s.emadaltaki@gmail.com"}}, st, v, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	if rec, _ := do(t, h, "GET", "/v1/admin/coach", "fake", nil); rec.Code != 403 {
		t.Fatalf("unverified admin email: %d", rec.Code)
	}
	_, me := do(t, h, "GET", "/v1/me", "fake", nil)
	if me["isAdmin"] != false {
		t.Fatalf("isAdmin: %v", me)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestCoachOpenForEveryone(t *testing.T) {
	h, st, _, _ := newCoachServer(t)
	_, sess := do(t, h, "POST", "/v1/admin/coach/sessions", "coach", map[string]any{"title": "Sunday", "heldOn": "2027-01-03"})
	sid := num(sess["id"])
	open := func(body map[string]any) (int, map[string]any) {
		rec, out := do(t, h, "POST", "/v1/admin/coach/open", "coach", body)
		v, _ := out["open"].(map[string]any)
		return rec.Code, v
	}
	talk := map[string]any{"kind": "video", "contentType": "video/mp4", "size": 5000, "durationSeconds": 30, "sessionId": 999}

	if rec, _ := do(t, h, "POST", "/v1/admin/coach/open", "alice", map[string]any{"action": "open", "sessionId": sid, "hours": 1}); rec.Code != 403 {
		t.Fatalf("only the coach opens it: %d", rec.Code)
	}
	for _, bad := range []map[string]any{{"action": "open", "hours": 1}, {"action": "open", "sessionId": sid, "hours": 0}, {"action": "open", "sessionId": sid, "hours": 25}, {"action": "nope", "hours": 1}} {
		if code, _ := open(bad); code != 400 {
			t.Fatalf("%v: %d", bad, code)
		}
	}
	if _, body := do(t, h, "GET", "/v1/coach/open", "", nil); body["open"] != false {
		t.Fatalf("closed to start: %v", body)
	}
	if rec, _ := do(t, h, "POST", "/v1/coach/recordings", "alice", talk); rec.Code != 403 {
		t.Fatalf("closed: %d", rec.Code)
	}
	if code, v := open(map[string]any{"action": "open", "sessionId": sid, "hours": 2}); code != 200 || v["open"] != true || v["sessionTitle"] != "Sunday" {
		t.Fatalf("open: %d %v", code, v)
	}

	// Visitors see it; a brand new account can record and lands in the session.
	if _, body := do(t, h, "GET", "/v1/coach/open", "", nil); body["open"] != true || body["sessionTitle"] != "Sunday" {
		t.Fatalf("visitor: %v", body)
	}
	_, me := do(t, h, "GET", "/v1/coach/me", "alice", nil)
	if win := me["window"].(map[string]any); me["linked"] != false || win["open"] != true || num(win["uploadsLeft"]) != 3 || me["openFor"] != "Sunday" {
		t.Fatalf("new account: %v", me)
	}
	rec, made := do(t, h, "POST", "/v1/coach/recordings", "alice", talk)
	if rec.Code != 201 || num(made["recording"].(map[string]any)["sessionId"]) != sid {
		t.Fatalf("record: %d %v", rec.Code, made)
	}
	rid := itoa(int64(num(made["recording"].(map[string]any)["id"])))
	if rec, _ := do(t, h, "POST", "/v1/coach/recordings/"+rid+"/uploaded", "alice", nil); rec.Code != 200 {
		t.Fatalf("uploaded: %d", rec.Code)
	}
	_, me = do(t, h, "GET", "/v1/coach/me", "alice", nil)
	if win := me["window"].(map[string]any); me["linked"] != true || num(win["uploadsLeft"]) != 2 {
		t.Fatalf("after one: %v", me)
	}

	// The coach sees whose video it is, in that session only.
	_, all := do(t, h, "GET", "/v1/admin/coach", "coach", nil)
	if v := all["open"].(map[string]any); num(v["received"]) != 1 {
		t.Fatalf("received: %v", v)
	}
	_, list := do(t, h, "GET", "/v1/admin/coach/sessions/"+itoa(int64(sid))+"/recordings", "coach", nil)
	got := list["recordings"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["traineeName"] != "Alice Smith" || got[0].(map[string]any)["playUrl"] == nil {
		t.Fatalf("session videos: %v", got)
	}

	// Three each.
	for i, want := range []int{201, 201, 403} {
		rec, body := do(t, h, "POST", "/v1/coach/recordings", "alice", talk)
		if rec.Code != want || (want == 403 && body["code"] != "full") {
			t.Fatalf("talk %d: %d %v", i+2, rec.Code, body)
		}
	}
	// The coach can still open more for one person.
	_, tr := do(t, h, "POST", "/v1/admin/coach/windows", "coach", map[string]any{"email": "alice@example.com"})
	_ = tr
	if rec, body := do(t, h, "POST", "/v1/coach/recordings", "alice", talk); rec.Code != 201 {
		t.Fatalf("own window after three: %d %v", rec.Code, body)
	}

	if code, v := open(map[string]any{"action": "extend", "hours": 1}); code != 200 || v["open"] != true {
		t.Fatalf("extend: %d %v", code, v)
	}
	// Closing takes the button away at once; a talk being recorded still gets in.
	if code, v := open(map[string]any{"action": "close"}); code != 200 || v != nil {
		t.Fatalf("close: %d %v", code, v)
	}
	if _, body := do(t, h, "GET", "/v1/coach/open", "", nil); body["open"] != false {
		t.Fatalf("after closing: %v", body)
	}
	if _, me := do(t, h, "GET", "/v1/coach/me", "bob", nil); me["window"] != nil {
		t.Fatalf("bob after closing: %v", me)
	}
	if rec, _ := do(t, h, "POST", "/v1/coach/recordings", "bob", talk); rec.Code != 201 {
		t.Fatalf("mid-recording when it closed: %d", rec.Code)
	}
	c, _ := st.CurrentOpenCall(context.Background())
	_, _ = st.SetOpenCallClose(context.Background(), c.ID, time.Now().Add(-11*time.Minute))
	if rec, body := do(t, h, "POST", "/v1/coach/recordings", "bob", talk); rec.Code != 403 || body["code"] != "closed" {
		t.Fatalf("long closed: %d %v", rec.Code, body)
	}
	if code, _ := open(map[string]any{"action": "extend", "hours": 1}); code != 409 {
		t.Fatalf("extend after close: %d", code)
	}
}
