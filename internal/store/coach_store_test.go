package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCoachStoreContract(t *testing.T) {
	for name, st := range testStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			uid := fmt.Sprintf("coach-test-%d", time.Now().UnixNano())
			email := uid + "@Example.com"
			if _, err := st.UpsertUser(ctx, User{UID: uid, Email: email, DisplayName: "Pat Doe"}); err != nil {
				t.Fatal(err)
			}
			if u, err := st.FindUserByEmail(ctx, uid+"@example.COM"); err != nil || u.UID != uid {
				t.Fatalf("find by email: %v %+v", err, u)
			}
			// Any part of the name or email finds them; every word has to match.
			for q, want := range map[string]bool{"doe " + uid: true, strings.ToUpper(uid): true, "pat " + uid + "@exam": true, uid + " nobody": false, uid + "%": false} {
				found, err := st.SearchUsers(ctx, q, 5)
				if err != nil || (len(found) == 1 && found[0].UID == uid) != want {
					t.Fatalf("search %q: %v %+v", q, err, found)
				}
			}
			if all, err := st.SearchUsers(ctx, "", 1); err != nil || len(all) != 1 {
				t.Fatalf("latest users: %v %+v", err, all)
			}

			cs, err := st.AddCoachSession(ctx, "Toronto", "2027-01-10")
			if err != nil || cs.HeldOn != "2027-01-10" {
				t.Fatalf("session: %v %+v", err, cs)
			}
			a, err := st.AddTrainee(ctx, Trainee{FirstName: "Pat", LastName: "Doe"})
			if err != nil || a.UID != "" {
				t.Fatalf("trainee: %v %+v", err, a)
			}
			yes := true
			last := "Dow"
			if a, err = st.UpdateTrainee(ctx, a.ID, TraineeUpdate{LastName: &last}); err != nil || a.FirstName != "Pat" || a.LastName != "Dow" {
				t.Fatalf("rename: %v %+v", err, a)
			}
			sid := cs.ID
			r, err := st.AddRecording(ctx, Recording{TraineeID: a.ID, SessionID: &sid, Kind: "video", Object: "coach/x.mp4",
				ContentType: "video/mp4", UploadedBy: "coach", Status: RecUploading, DurationSeconds: 61})
			if err != nil || r.ID == 0 || r.SessionID == nil {
				t.Fatalf("recording: %v %+v", err, r)
			}
			if _, err := st.AddRecording(ctx, Recording{TraineeID: 999999999, Kind: "video", Object: "y", ContentType: "video/mp4", UploadedBy: "coach", Status: RecUploading}); err != ErrNotFound {
				t.Fatalf("recording for unknown trainee: %v", err)
			}
			st1, note, zero := RecReview, "Nice", int64(0)
			fb := json.RawMessage(`{"wentWell":["a"],"workOn":[],"nextStep":"b"}`)
			r, err = st.UpdateRecording(ctx, r.ID, RecordingUpdate{Status: &st1, Feedback: fb, AI: json.RawMessage(`{"overall":7}`), CoachNote: &note, SessionID: &zero, Shared: &yes})
			if err != nil || r.Status != RecReview || r.SessionID != nil || r.SharedAt == nil || r.CoachNote != "Nice" || len(r.Feedback) == 0 || len(r.AI) == 0 {
				t.Fatalf("update recording: %v %+v", err, r)
			}

			// The coach's rating is kept, survives other changes, and 0 clears it.
			eight, none := 8, 0
			if r, err = st.UpdateRecording(ctx, r.ID, RecordingUpdate{CoachScore: &eight}); err != nil || r.CoachScore == nil || *r.CoachScore != 8 {
				t.Fatalf("rate: %v %+v", err, r)
			}
			if r, err = st.UpdateRecording(ctx, r.ID, RecordingUpdate{CoachNote: &note}); err != nil || r.CoachScore == nil {
				t.Fatalf("rating lost: %v %+v", err, r)
			}
			if r, err = st.UpdateRecording(ctx, r.ID, RecordingUpdate{CoachScore: &none}); err != nil || r.CoachScore != nil {
				t.Fatalf("clear rating: %v %+v", err, r)
			}

			// Who came is kept once per person, and can be undone.
			for range 2 {
				if err := st.AddAttendance(ctx, cs.ID, a.ID); err != nil {
					t.Fatalf("attend: %v", err)
				}
			}
			if err := st.AddAttendance(ctx, 999999999, a.ID); err != ErrNotFound {
				t.Fatalf("attend unknown session: %v", err)
			}
			if at, err := st.ListAttendance(ctx, a.ID); err != nil || len(at) != 1 || at[0] != (Attendance{cs.ID, a.ID}) {
				t.Fatalf("attendance: %v %+v", err, at)
			}
			if err := st.RemoveAttendance(ctx, cs.ID, a.ID); err != nil {
				t.Fatal(err)
			}
			if at, err := st.ListAttendance(ctx, a.ID); err != nil || len(at) != 0 {
				t.Fatalf("attendance after removing: %v %+v", err, at)
			}

			// Invites work once, until they expire.
			if err := st.AddInvite(ctx, uid+"-code", a.ID, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if id, err := st.UseInvite(ctx, uid+"-code", time.Now()); err != nil || id != a.ID {
				t.Fatalf("use invite: %v %d", err, id)
			}
			if _, err := st.UseInvite(ctx, uid+"-code", time.Now()); err != ErrUsed {
				t.Fatalf("reuse invite: %v", err)
			}
			_ = st.AddInvite(ctx, uid+"-old", a.ID, time.Now().Add(-time.Second))
			if _, err := st.UseInvite(ctx, uid+"-old", time.Now()); err != ErrExpired {
				t.Fatalf("expired invite: %v", err)
			}
			if _, err := st.UseInvite(ctx, uid+"-none", time.Now()); err != ErrNotFound {
				t.Fatalf("unknown invite: %v", err)
			}

			// Linking, and merging a second profile into the first.
			if a, err = st.LinkTrainee(ctx, a.ID, uid); err != nil || a.UID != uid || a.LinkedAt == nil {
				t.Fatalf("link: %v %+v", err, a)
			}
			if got, err := st.GetTraineeByUID(ctx, uid); err != nil || got.ID != a.ID {
				t.Fatalf("by uid: %v %+v", err, got)
			}
			b, _ := st.AddTrainee(ctx, Trainee{FirstName: "Patty"})
			rb, _ := st.AddRecording(ctx, Recording{TraineeID: b.ID, Kind: "audio", Object: "z", ContentType: "audio/webm", UploadedBy: "coach", Status: RecReview})
			_ = st.AddAttendance(ctx, cs.ID, b.ID)
			merged, err := st.LinkTrainee(ctx, b.ID, uid)
			if err != nil || merged.ID != a.ID {
				t.Fatalf("merge: %v %+v", err, merged)
			}
			if got, _ := st.GetRecording(ctx, rb.ID); got.TraineeID != a.ID {
				t.Fatalf("merged recording on %d", got.TraineeID)
			}
			if at, _ := st.ListAttendance(ctx, a.ID); len(at) != 1 || at[0].SessionID != cs.ID {
				t.Fatalf("merged attendance: %+v", at)
			}
			if _, err := st.GetTrainee(ctx, b.ID); err != ErrNotFound {
				t.Fatalf("merged profile: %v", err)
			}
			if recs, _ := st.ListRecordings(ctx, a.ID); len(recs) != 2 {
				t.Fatalf("recordings: %d", len(recs))
			}

			// Upload windows.
			w, err := st.OpenUploadWindow(ctx, a.ID, time.Now().Add(time.Hour), 2, cs.ID)
			if err != nil || w.SessionID != cs.ID {
				t.Fatalf("window: %v %+v", err, w)
			}
			if _, err := st.SetUploadWindowSession(ctx, w.ID, 999999999); err != ErrNotFound {
				t.Fatalf("window to unknown session: %v", err)
			}
			if w, err = st.SetUploadWindowSession(ctx, w.ID, 0); err != nil || w.SessionID != 0 {
				t.Fatalf("window to no session: %v %+v", err, w)
			}
			for i, want := range []bool{true, true, false} {
				if ok, err := st.TakeUploadSlot(ctx, w.ID, time.Now()); err != nil || ok != want {
					t.Fatalf("slot %d: %v %v", i, err, ok)
				}
			}
			w2, _ := st.OpenUploadWindow(ctx, a.ID, time.Now().Add(time.Hour), 3, 0)
			if cur, err := st.CurrentUploadWindow(ctx, a.ID); err != nil || cur.ID != w2.ID || cur.Used != 0 {
				t.Fatalf("current window: %v %+v", err, cur)
			}
			if w2, err = st.SetUploadWindowClose(ctx, w2.ID, time.Now().Add(-time.Second)); err != nil {
				t.Fatal(err)
			}
			if ok, _ := st.TakeUploadSlot(ctx, w2.ID, time.Now()); ok {
				t.Fatal("closed window gave a slot")
			}

			// Open for everyone.
			if _, err := st.StartOpenCall(ctx, 999999999, time.Now().Add(time.Hour), 2); err != ErrNotFound {
				t.Fatalf("open call for unknown session: %v", err)
			}
			call, err := st.StartOpenCall(ctx, cs.ID, time.Now().Add(time.Hour), 2)
			if err != nil || call.SessionID != cs.ID {
				t.Fatalf("open call: %v %+v", err, call)
			}
			if _, err := st.GetOpenCallWindow(ctx, call.ID, a.ID); err != ErrNotFound {
				t.Fatalf("window before joining: %v", err)
			}
			j, err := st.JoinOpenCall(ctx, call.ID, a.ID)
			if err != nil || j.SessionID != cs.ID || j.OpenCallID != call.ID || j.MaxUploads != 2 {
				t.Fatalf("join: %v %+v", err, j)
			}
			if ok, err := st.TakeUploadSlot(ctx, j.ID, time.Now()); err != nil || !ok {
				t.Fatalf("call slot: %v %v", err, ok)
			}
			if again, err := st.JoinOpenCall(ctx, call.ID, a.ID); err != nil || again.ID != j.ID || again.Used != 1 {
				t.Fatalf("join again: %v %+v", err, again)
			}
			if cur, _ := st.CurrentUploadWindow(ctx, a.ID); cur.ID != w2.ID {
				t.Fatalf("an open call isn't the person's own window: %+v", cur)
			}
			if _, err := st.SetOpenCallClose(ctx, call.ID, time.Now().Add(-time.Second)); err != nil {
				t.Fatal(err)
			}
			if ok, _ := st.TakeUploadSlot(ctx, j.ID, time.Now()); ok {
				t.Fatal("closed call gave a slot")
			}
			c2, _ := st.StartOpenCall(ctx, cs.ID, time.Now().Add(time.Hour), 2)
			c3, _ := st.StartOpenCall(ctx, cs.ID, time.Now().Add(2*time.Hour), 2)
			if cur, err := st.CurrentOpenCall(ctx); err != nil || cur.ID != c3.ID || cur.ID == c2.ID {
				t.Fatalf("current call: %v %+v", err, cur)
			}

			// Requests.
			_ = st.AddCoachRequest(ctx, uid)
			_ = st.AddCoachRequest(ctx, uid)
			reqs, _ := st.ListCoachRequests(ctx)
			n := 0
			for _, q := range reqs {
				if q.UID == uid {
					n++
					if q.Name != "Pat Doe" {
						t.Fatalf("request name %q", q.Name)
					}
				}
			}
			if n != 1 {
				t.Fatalf("requests for user: %d", n)
			}
			_ = st.DeleteCoachRequest(ctx, uid)

			if err := st.DeleteTrainee(ctx, a.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := st.GetRecording(ctx, r.ID); err != ErrNotFound {
				t.Fatalf("recording after trainee delete: %v", err)
			}
		})
	}
}
