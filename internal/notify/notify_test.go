package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

// --- FCM ---

func fcmError(status, code, msg string) string {
	b, _ := json.Marshal(map[string]any{"error": map[string]any{
		"code": 0, "message": msg, "status": status,
		"details": []map[string]string{{"@type": "type.googleapis.com/google.firebase.fcm.v1.FcmError", "errorCode": code}},
	}})
	return string(b)
}

func TestFCMSend(t *testing.T) {
	var got map[string]map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		switch got["message"]["token"] {
		case "ok":
			w.Write([]byte(`{"name":"projects/p/messages/1"}`))
		case "gone":
			w.WriteHeader(404)
			w.Write([]byte(fcmError("NOT_FOUND", "UNREGISTERED", "Requested entity was not found.")))
		case "bad-token":
			w.WriteHeader(400)
			w.Write([]byte(fcmError("INVALID_ARGUMENT", "INVALID_ARGUMENT", "The registration token is not a valid FCM registration token")))
		case "bad-message":
			w.WriteHeader(400)
			w.Write([]byte(fcmError("INVALID_ARGUMENT", "INVALID_ARGUMENT", "Invalid value at 'message.data'")))
		case "busy":
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(429)
			w.Write([]byte(fcmError("RESOURCE_EXHAUSTED", "QUOTA_EXCEEDED", "Quota exceeded")))
		case "down":
			w.WriteHeader(503)
			w.Write([]byte(`<html>unavailable</html>`))
		case "auth":
			w.WriteHeader(401)
			w.Write([]byte(fcmError("UNAUTHENTICATED", "THIRD_PARTY_AUTH_ERROR", "auth")))
		}
	}))
	defer srv.Close()
	f := &FCM{client: srv.Client(), url: srv.URL}
	ctx := context.Background()

	if err := f.Send(ctx, Message{Token: "ok", Title: "T", Body: "B", Data: map[string]string{"k": "v"}}); err != nil {
		t.Fatalf("ok: %v", err)
	}
	if got["message"]["notification"].(map[string]any)["title"] != "T" || got["message"]["data"].(map[string]any)["k"] != "v" {
		t.Fatalf("message not sent as expected: %v", got)
	}

	for token, want := range map[string]struct {
		gone, permanent bool
		retryAfter      time.Duration
	}{
		"gone":        {gone: true},
		"bad-token":   {gone: true},
		"bad-message": {permanent: true},
		"busy":        {retryAfter: 30 * time.Second},
		"down":        {},
		"auth":        {},
	} {
		err := f.Send(ctx, Message{Token: token})
		if want.gone {
			if !errors.Is(err, ErrTokenGone) {
				t.Errorf("%s: got %v, want ErrTokenGone", token, err)
			}
			continue
		}
		var se *SendError
		if !errors.As(err, &se) {
			t.Fatalf("%s: got %v, want *SendError", token, err)
		}
		if se.Permanent != want.permanent || se.RetryAfter != want.retryAfter {
			t.Errorf("%s: got permanent=%v retryAfter=%v", token, se.Permanent, se.RetryAfter)
		}
	}
}

// --- push worker ---

type fakeStore struct {
	target  *pushTarget
	err     error
	deleted []string
}

func (f *fakeStore) PushTarget(context.Context, uuid.UUID, uuid.UUID) (*pushTarget, error) {
	return f.target, f.err
}

func (f *fakeStore) DeleteDevice(_ context.Context, _ uuid.UUID, token string) error {
	f.deleted = append(f.deleted, token)
	return nil
}

type fakeSender struct {
	err  error
	sent []Message
}

func (f *fakeSender) Send(_ context.Context, m Message) error {
	f.sent = append(f.sent, m)
	return f.err
}

func target() *pushTarget {
	u := uuid.New()
	return &pushTarget{
		Notification: Notification{ID: uuid.New(), Type: "checkin_reminder", Title: "Due", Body: "Pre-trip check",
			Data: map[string]string{"template_id": "t1"}},
		UserID: u, UserActive: true, DeviceUserID: u, Token: "tok",
	}
}

func work(store *fakeStore, sender *fakeSender) error {
	w := &PushWorker{store: store, sender: sender}
	return w.Work(context.Background(), &river.Job[PushArgs]{Args: PushArgs{NotificationID: uuid.New(), DeviceID: uuid.New()}})
}

func TestPushWorkerSends(t *testing.T) {
	store, sender := &fakeStore{target: target()}, &fakeSender{}
	if err := work(store, sender); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("sent %d", len(sender.sent))
	}
	m := sender.sent[0]
	if m.Token != "tok" || m.Data["type"] != "checkin_reminder" || m.Data["notification_id"] != store.target.ID.String() || m.Data["template_id"] != "t1" {
		t.Fatalf("message: %+v", m)
	}
}

func TestPushWorkerSkips(t *testing.T) {
	moved := target()
	moved.DeviceUserID = uuid.New() // the token now belongs to someone else
	disabled := target()
	disabled.UserActive = false
	for name, store := range map[string]*fakeStore{
		"device or notification gone": {err: pgx.ErrNoRows},
		"token moved to another user": {target: moved},
		"user disabled":               {target: disabled},
	} {
		sender := &fakeSender{}
		if err := work(store, sender); err != nil || len(sender.sent) != 0 {
			t.Errorf("%s: err=%v sent=%d, want nil and nothing sent", name, err, len(sender.sent))
		}
	}
}

func TestPushWorkerErrors(t *testing.T) {
	store := &fakeStore{target: target()}
	if err := work(store, &fakeSender{err: ErrTokenGone}); err != nil || len(store.deleted) != 1 || store.deleted[0] != "tok" {
		t.Fatalf("dead token: err=%v deleted=%v", err, store.deleted)
	}

	err := work(&fakeStore{target: target()}, &fakeSender{err: &SendError{Status: 400, Permanent: true}})
	var cancel *river.JobCancelError
	if !errors.As(err, &cancel) {
		t.Fatalf("permanent: got %v, want a JobCancel error", err)
	}

	err = work(&fakeStore{target: target()}, &fakeSender{err: &SendError{Status: 429, RetryAfter: time.Minute}})
	var snooze *river.JobSnoozeError
	if !errors.As(err, &snooze) {
		t.Fatalf("retry-after: got %v, want a JobSnooze error", err)
	}

	temp := &SendError{Status: 503}
	if err := work(&fakeStore{target: target()}, &fakeSender{err: temp}); !errors.Is(err, temp) {
		t.Fatalf("temporary: got %v, want the error returned for a retry", err)
	}
}

// --- input ---

func TestDeviceInput(t *testing.T) {
	in := DeviceInput{Platform: " Android ", FCMToken: " tok ", AppVersion: "1.2.3", Locale: "th-TH"}
	if errs := in.normalise(); len(errs) != 0 || in.Platform != "android" || in.FCMToken != "tok" {
		t.Fatalf("got %+v %v", in, errs)
	}
	in = DeviceInput{Platform: "symbian", FCMToken: strings.Repeat("x", maxTokenLen+1)}
	if errs := in.normalise(); errs["platform"] == "" || errs["fcm_token"] == "" {
		t.Fatalf("got %v", errs)
	}
}

func TestSendInput(t *testing.T) {
	ok := SendInput{Role: "driver", Title: " Hello ", Data: map[string]string{"template_id": "t1"}}
	if errs := ok.normalise(); len(errs) != 0 || ok.Type != TypeAnnouncement || ok.Title != "Hello" {
		t.Fatalf("got %+v %v", ok, errs)
	}
	big := map[string]string{}
	for i := 0; i < maxDataKeys+1; i++ {
		big[strings.Repeat("k", i+1)] = "v"
	}
	cases := map[string]struct {
		in    SendInput
		field string
	}{
		"no audience":   {SendInput{Title: "x"}, "role"},
		"both":          {SendInput{Role: "driver", UserIDs: []uuid.UUID{uuid.New()}, Title: "x"}, "role"},
		"no title":      {SendInput{Role: "driver"}, "title"},
		"bad type":      {SendInput{Role: "driver", Title: "x", Type: "Bad Type"}, "type"},
		"reserved key":  {SendInput{Role: "driver", Title: "x", Data: map[string]string{"notification_id": "1"}}, "data"},
		"google prefix": {SendInput{Role: "driver", Title: "x", Data: map[string]string{"google.x": "1"}}, "data"},
		"too many keys": {SendInput{Role: "driver", Title: "x", Data: big}, "data"},
		"body too long": {SendInput{Role: "driver", Title: "x", Body: strings.Repeat("b", maxBodyLen+1)}, "body"},
	}
	for name, tc := range cases {
		if errs := tc.in.normalise(); errs[tc.field] == "" {
			t.Errorf("%s: want an error for %s, got %v", name, tc.field, errs)
		}
	}
}

func TestCursorRoundTrip(t *testing.T) {
	c := Cursor{CreatedAt: time.Date(2026, 12, 22, 8, 0, 0, 123456000, time.UTC), ID: uuid.New()}
	got, err := decodeCursor(encodeCursor(c))
	if err != nil || !got.CreatedAt.Equal(c.CreatedAt) || got.ID != c.ID {
		t.Fatalf("got %+v %v", got, err)
	}
	if _, err := decodeCursor("junk"); err == nil {
		t.Fatal("junk cursor should fail")
	}
}
