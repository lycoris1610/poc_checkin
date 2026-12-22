//go:build integration

// Integration tests: the whole API against a real Postgres in Docker
// (testcontainers). Run with:  make test-integration
package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/yourorg/checkin-api/internal/config"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/notify"
	"github.com/yourorg/checkin-api/internal/server"
	"github.com/yourorg/checkin-api/internal/storage"
)

const adminEmail = "admin@it.test"

var (
	baseURL string
	dbURL   string
	pool    *pgxpool.Pool
	pushes  = &recordingSender{}
)

// recordingSender stands in for FCM.
type recordingSender struct {
	mu   sync.Mutex
	sent []notify.Message
}

func (r *recordingSender) Send(_ context.Context, m notify.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, m)
	return nil
}

func (r *recordingSender) to(token string) []notify.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []notify.Message
	for _, m := range r.sent {
		if m.Token == token {
			out = append(out, m)
		}
	}
	return out
}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx := context.Background()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	gin.SetMode(gin.ReleaseMode)
	pg, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("checkin"), tcpostgres.WithUsername("checkin"), tcpostgres.WithPassword("checkin"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		fmt.Fprintln(os.Stderr, "start postgres (is Docker running?):", err)
		return 1
	}
	defer func() { _ = pg.Terminate(ctx) }()
	if dbURL, err = pg.ConnectionString(ctx, "sslmode=disable"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := db.Migrate(ctx, dbURL, "up"); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		return 1
	}
	if pool, err = db.Connect(ctx, dbURL); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer pool.Close()

	cfg, err := config.LoadFrom(func(k string) (string, bool) {
		v, ok := map[string]string{
			"DATABASE_URL":               dbURL,
			"JWT_SECRET":                 strings.Repeat("s", 40),
			"SYSTEM_ADMIN_EMAILS":        adminEmail,
			"DEV_LOGIN_ENABLED":          "true",
			"RATE_LIMIT_AUTH_PER_MINUTE": "0", // every test logs in from 127.0.0.1
		}[k]
		return v, ok
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	dir, err := os.MkdirTemp("", "checkin-it-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	store, err := storage.NewLocal(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	api, err := server.New(ctx, cfg, pool, server.Options{Store: store, Sender: pushes})
	if err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		return 1
	}
	if err := api.Jobs.Start(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "jobs:", err)
		return 1
	}
	defer func() { _ = api.Jobs.Stop(context.Background()) }()
	srv := httptest.NewServer(api.Handler)
	defer srv.Close()
	baseURL = srv.URL + "/api/v1"
	return m.Run()
}

// --- HTTP helpers ---

type resp struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r resp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("not JSON (%d): %s", r.Status, r.Body)
	}
	return m
}

// get follows a dotted path into a JSON object: "data.items.0.id".
func get(t *testing.T, v any, path string) any {
	t.Helper()
	for _, p := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[p]
		case []any:
			var i int
			if _, err := fmt.Sscan(p, &i); err != nil || i >= len(x) {
				t.Fatalf("bad index %q in %s", p, path)
			}
			v = x[i]
		default:
			t.Fatalf("can't take %q of %v (path %s)", p, v, path)
		}
	}
	return v
}

func str(t *testing.T, v any, path string) string {
	t.Helper()
	s, _ := get(t, v, path).(string)
	return s
}

func do(t *testing.T, method, path, token string, body any, headers ...string) resp {
	t.Helper()
	var rd io.Reader
	ct := "application/json"
	switch b := body.(type) {
	case nil:
	case *multipartBody:
		rd, ct = &b.buf, b.contentType
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, baseURL+path, rd)
	req.Header.Set("Content-Type", ct)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{Status: res.StatusCode, Header: res.Header, Body: b}
}

func expect(t *testing.T, r resp, status int) resp {
	t.Helper()
	if r.Status != status {
		t.Fatalf("got %d, want %d: %s", r.Status, status, r.Body)
	}
	return r
}

func errCode(t *testing.T, r resp) string {
	t.Helper()
	return str(t, r.json(t), "error.code")
}

type session struct{ access, refresh string }

func login(t *testing.T, email, deviceID string) session {
	t.Helper()
	r := expect(t, do(t, "POST", "/auth/dev-login", "", map[string]string{"email": email, "device_id": deviceID}), 200)
	m := r.json(t)
	return session{str(t, m, "data.access_token"), str(t, m, "data.refresh_token")}
}

// newUser provisions a user with a role and signs them in.
func newUser(t *testing.T, admin, role, tz string) (string, session) {
	t.Helper()
	email := fmt.Sprintf("%s-%s@it.test", role, uuid.NewString()[:8])
	r := expect(t, do(t, "POST", "/admin/users", admin, map[string]string{"email": email, "name": "IT " + role, "role": role, "timezone": tz}), 201)
	return str(t, r.json(t), "data.id"), login(t, email, "dev-"+email)
}

func adminToken(t *testing.T) string { return login(t, adminEmail, "admin-console").access }

type template struct {
	ID, Checkbox, Photo string
	Version             int
}

func newTemplate(t *testing.T, admin, role string, geofence bool) template {
	t.Helper()
	r := expect(t, do(t, "POST", "/admin/templates", admin, map[string]any{
		"role": role, "name": "IT " + uuid.NewString()[:6], "geofence": geofence,
		"items": []map[string]any{
			{"label": "Tyres OK", "item_type": "checkbox", "is_required": true},
			{"label": "Odometer photo", "item_type": "photo", "is_required": true, "options": map[string]int{"min_count": 1, "max_count": 2}},
		},
	}), 201).json(t)
	return template{ID: str(t, r, "data.id"), Checkbox: str(t, r, "data.items.0.id"), Photo: str(t, r, "data.items.1.id"), Version: 1}
}

func checkinBody(tp template, base int, at time.Time, lat, lng float64, note string) map[string]any {
	ts := at.UTC().Format(time.RFC3339Nano)
	return map[string]any{
		"template_id": tp.ID, "template_version": tp.Version, "base_revision": base,
		"client_created_at": ts, "client_updated_at": ts, "note": note,
		"location": map[string]any{"lat": lat, "lng": lng, "accuracy_m": 8, "captured_at": ts, "is_mocked": false},
		"answers":  []map[string]any{{"item_id": tp.Checkbox, "value": true}},
	}
}

type multipartBody struct {
	buf         bytes.Buffer
	contentType string
}

func pngBytes(t *testing.T, seed uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	img.Pix[0], img.Pix[3] = seed, 255 // opaque: transparent pixels all encode alike
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func upload(t *testing.T, token, checkinID, id, itemID string, data []byte) resp {
	t.Helper()
	mb := &multipartBody{}
	w := multipart.NewWriter(&mb.buf)
	sum := sha256.Sum256(data)
	for k, v := range map[string]string{"id": id, "item_id": itemID, "taken_at": time.Now().UTC().Format(time.RFC3339), "sha256": hex.EncodeToString(sum[:])} {
		_ = w.WriteField(k, v)
	}
	fw, _ := w.CreateFormFile("file", "odo.png")
	_, _ = fw.Write(data)
	_ = w.Close()
	mb.contentType = w.FormDataContentType()
	return do(t, "POST", "/checkins/"+checkinID+"/attachments", token, mb)
}

// --- tests ---

func TestAuthAndUsers(t *testing.T) {
	admin := adminToken(t)
	if r := do(t, "POST", "/auth/dev-login", "", map[string]string{"email": "nobody@it.test"}); r.Status != 403 || errCode(t, r) != "NOT_PROVISIONED" {
		t.Fatalf("unknown email: %d %s", r.Status, r.Body)
	}
	id, driver := newUser(t, admin, "driver", "Asia/Bangkok")
	me := expect(t, do(t, "GET", "/me", driver.access, nil), 200).json(t)
	if str(t, me, "data.role.code") != "driver" || str(t, me, "data.timezone") != "Asia/Bangkok" {
		t.Fatalf("me: %v", me)
	}
	if r := do(t, "GET", "/admin/users", driver.access, nil); r.Status != 403 {
		t.Fatalf("driver on admin route: %d", r.Status)
	}
	// Refresh rotates; reusing the old refresh token revokes the session.
	r := expect(t, do(t, "POST", "/auth/refresh", "", map[string]string{"refresh_token": driver.refresh}), 200).json(t)
	newAccess := str(t, r, "data.access_token")
	if r := do(t, "POST", "/auth/refresh", "", map[string]string{"refresh_token": driver.refresh}); errCode(t, r) != "REFRESH_TOKEN_REUSED" {
		t.Fatalf("reuse: %s", r.Body)
	}
	if r := do(t, "GET", "/me", newAccess, nil); errCode(t, r) != "SESSION_REVOKED" {
		t.Fatalf("after reuse the family's access tokens stop at once: %s", r.Body)
	}
	// Disabling a user ends their sessions.
	other, s2 := newUser(t, admin, "driver", "UTC")
	expect(t, do(t, "PATCH", "/admin/users/"+other, admin, map[string]string{"status": "disabled"}), 200)
	if r := do(t, "GET", "/me", s2.access, nil); r.Status != 401 && r.Status != 403 {
		t.Fatalf("disabled user still in: %d %s", r.Status, r.Body)
	}
	_ = id
}

func TestCheckinLifecycle(t *testing.T) {
	admin := adminToken(t)
	_, driver := newUser(t, admin, "driver", "UTC")
	tp := newTemplate(t, admin, "driver", false)
	id := uuid.Must(uuid.NewV7()).String()
	at := time.Now().Add(-time.Minute)
	body := checkinBody(tp, 0, at, 13.75, 100.5, "first")

	r := expect(t, do(t, "PUT", "/checkins/"+id, driver.access, body), 201).json(t)
	if r["result"] != "created" || get(t, r, "data.media_complete") != false || str(t, r, "data.geofence_status") != "not_required" {
		t.Fatalf("create: %v", r)
	}
	if r := expect(t, do(t, "PUT", "/checkins/"+id, driver.access, body), 200).json(t); r["result"] != "unchanged" {
		t.Fatalf("retry: %v", r["result"])
	}
	edit := checkinBody(tp, 1, at, 13.75, 100.5, "edited")
	edit["client_updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if r := expect(t, do(t, "PUT", "/checkins/"+id, driver.access, edit), 200).json(t); r["result"] != "updated" || get(t, r, "data.revision") != 2.0 {
		t.Fatalf("edit: %v", r)
	}
	stale := checkinBody(tp, 1, at, 13.75, 100.5, "offline edit made earlier")
	stale["client_updated_at"] = at.Add(10 * time.Second).UTC().Format(time.RFC3339Nano)
	if r := do(t, "PUT", "/checkins/"+id, driver.access, stale); r.Status != 409 || errCode(t, r) != "CHECKIN_CONFLICT" {
		t.Fatalf("stale edit: %d %s", r.Status, r.Body)
	}
	revs := expect(t, do(t, "GET", "/checkins/"+id+"/revisions", driver.access, nil), 200).json(t)
	if n := len(get(t, revs, "data").([]any)); n != 2 {
		t.Fatalf("want 2 revisions (edited, conflict_lost), got %d", n)
	}
	future := checkinBody(tp, 0, time.Now().Add(time.Hour), 13.75, 100.5, "")
	if r := do(t, "PUT", "/checkins/"+uuid.NewString(), driver.access, future); errCode(t, r) != "CHECKIN_TIME_IN_FUTURE" {
		t.Fatalf("future: %s", r.Body)
	}

	// Batch: one good, one for another role's template.
	officerTp := newTemplate(t, admin, "officer", false)
	good := checkinBody(tp, 0, at, 13.7, 100.5, "batch")
	good["id"] = uuid.Must(uuid.NewV7()).String()
	bad := checkinBody(officerTp, 0, at, 13.7, 100.5, "")
	bad["id"] = uuid.Must(uuid.NewV7()).String()
	res := expect(t, do(t, "POST", "/checkins/sync", driver.access, map[string]any{"checkins": []any{good, bad}}), 200).json(t)
	if str(t, res, "results.0.result") != "created" || str(t, res, "results.1.result") != "rejected" {
		t.Fatalf("batch: %s", res)
	}

	// Delta sync sees both, and nothing after server_time.
	list := expect(t, do(t, "GET", "/checkins", driver.access, nil), 200).json(t)
	if n := len(get(t, list, "data").([]any)); n != 2 {
		t.Fatalf("delta: %d check-ins", n)
	}

	// Another user can't see it.
	_, other := newUser(t, admin, "driver", "UTC")
	if r := do(t, "GET", "/checkins/"+id, other.access, nil); r.Status != 404 {
		t.Fatalf("other user: %d", r.Status)
	}
	// An admin can.
	expect(t, do(t, "GET", "/admin/checkins/"+id, admin, nil), 200)
}

func TestPhotos(t *testing.T) {
	admin := adminToken(t)
	_, driver := newUser(t, admin, "driver", "UTC")
	tp := newTemplate(t, admin, "driver", false)
	cid := uuid.Must(uuid.NewV7()).String()
	expect(t, do(t, "PUT", "/checkins/"+cid, driver.access, checkinBody(tp, 0, time.Now().Add(-time.Minute), 13.7, 100.5, "")), 201)

	aid := uuid.Must(uuid.NewV7()).String()
	img := pngBytes(t, 1)
	a := expect(t, upload(t, driver.access, cid, aid, tp.Photo, img), 201).json(t)
	if str(t, a, "data.content_type") != "image/png" {
		t.Fatalf("upload: %v", a)
	}
	expect(t, upload(t, driver.access, cid, aid, tp.Photo, img), 200) // retry: same bytes
	if r := upload(t, driver.access, cid, aid, tp.Photo, pngBytes(t, 2)); r.Status != 409 || errCode(t, r) != "ATTACHMENT_IMMUTABLE" {
		t.Fatalf("replace: %s", r.Body)
	}
	c := expect(t, do(t, "GET", "/checkins/"+cid, driver.access, nil), 200).json(t)
	if get(t, c, "data.media_complete") != true {
		t.Fatal("media_complete after the required photo")
	}

	dl := expect(t, do(t, "GET", "/attachments/"+aid, driver.access, nil), 200)
	if !bytes.Equal(dl.Body, img) || dl.Header.Get("ETag") == "" {
		t.Fatal("download differs")
	}
	expect(t, do(t, "GET", "/attachments/"+aid, driver.access, nil, "If-None-Match", dl.Header.Get("ETag")), 304)
	_, other := newUser(t, admin, "driver", "UTC")
	expect(t, do(t, "GET", "/attachments/"+aid, other.access, nil), 404)
	expect(t, do(t, "GET", "/attachments/"+aid, admin, nil), 200)

	// The database itself refuses to change or delete a photo row.
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE attachments SET sha256 = 'x' WHERE id = $1`, aid); err == nil {
		t.Fatal("UPDATE on attachments should be refused")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM attachments WHERE id = $1`, aid); err == nil {
		t.Fatal("DELETE on attachments should be refused")
	}
}

func TestNotificationsAndSessions(t *testing.T) {
	admin := adminToken(t)
	uid, phone := newUser(t, admin, "engineering", "UTC")
	token := "fcm-" + uuid.NewString()
	expect(t, do(t, "POST", "/devices", phone.access, map[string]string{"platform": "android", "fcm_token": token}), 201)

	res := expect(t, do(t, "POST", "/admin/notifications", admin, map[string]any{
		"user_ids": []string{uid}, "title": "Hello", "data": map[string]string{"template_id": "t1"}}), 201).json(t)
	if get(t, res, "data.pushes_queued") != 1.0 {
		t.Fatalf("send: %v", res)
	}
	deadline := time.Now().Add(15 * time.Second)
	for len(pushes.to(token)) == 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	got := pushes.to(token)
	if len(got) != 1 || got[0].Title != "Hello" || got[0].Data["template_id"] != "t1" || got[0].Data["notification_id"] == "" {
		t.Fatalf("push via the job queue: %+v", got)
	}
	inbox := expect(t, do(t, "GET", "/notifications", phone.access, nil), 200).json(t)
	if get(t, inbox, "meta.unread_count") != 1.0 {
		t.Fatalf("inbox: %v", inbox)
	}

	// A second sign-in ends the first; its device stops getting pushes.
	_ = login(t, str(t, expect(t, do(t, "GET", "/me", phone.access, nil), 200).json(t), "data.email"), "tablet")
	sessions := expect(t, do(t, "GET", "/me/sessions", phone.access, nil), 200).json(t)
	list := get(t, sessions, "data").([]any)
	var tablet string
	for _, s := range list {
		if get(t, s, "device_id") == "tablet" {
			tablet = str(t, s, "id")
		}
	}
	if len(list) != 2 || tablet == "" {
		t.Fatalf("sessions: %v", sessions)
	}
	expect(t, do(t, "DELETE", "/me/sessions", "", nil), 401)
	if r := expect(t, do(t, "DELETE", "/me/sessions", phone.access, nil), 200).json(t); get(t, r, "data.revoked") != 1.0 {
		t.Fatalf("revoke others: %v", r)
	}
	expect(t, do(t, "POST", "/auth/logout", "", map[string]string{"refresh_token": phone.refresh}), 204)
	if r := do(t, "GET", "/me", phone.access, nil); errCode(t, r) != "SESSION_REVOKED" {
		t.Fatalf("after logout: %s", r.Body)
	}
	var n int
	_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM devices WHERE fcm_token = $1`, token).Scan(&n)
	if n != 0 {
		t.Fatal("logout should remove the session's device")
	}
}

func TestGeofenceSchedulesAndReports(t *testing.T) {
	admin := adminToken(t)
	role := "accounting"
	uid, user := newUser(t, admin, role, "Asia/Bangkok")
	site := expect(t, do(t, "POST", "/admin/sites", admin, map[string]any{"name": "IT Depot", "lat": 13.7563, "lng": 100.5018, "radius_m": 200}), 201).json(t)
	defer do(t, "PATCH", "/admin/sites/"+str(t, site, "data.id"), admin, map[string]bool{"is_active": false})
	tp := newTemplate(t, admin, role, true)

	inside := expect(t, do(t, "PUT", "/checkins/"+uuid.NewString(), user.access, checkinBody(tp, 0, time.Now().Add(-time.Minute), 13.7565, 100.5020, "")), 201).json(t)
	outside := expect(t, do(t, "PUT", "/checkins/"+uuid.NewString(), user.access, checkinBody(tp, 0, time.Now().Add(-time.Minute), 13.7653, 100.5018, "=cmd")), 201).json(t)
	if str(t, inside, "data.geofence_status") != "inside" || str(t, inside, "data.site.name") != "IT Depot" ||
		str(t, outside, "data.geofence_status") != "outside" {
		t.Fatalf("geofence: %v / %v", inside["data"], outside["data"])
	}

	// A schedule that ended before it existed doesn't count; backdate it.
	bkk, _ := time.LoadLocation("Asia/Bangkok")
	now := time.Now().In(bkk)
	if now.Hour() < 2 {
		t.Skip("too close to midnight in Bangkok for a same-day schedule")
	}
	due := now.Add(-time.Hour).Format("15:04")
	s := expect(t, do(t, "POST", "/admin/schedules", admin, map[string]any{
		"template_id": tp.ID, "opens_at": "00:00", "due_at": due, "grace_minutes": 0, "remind_before_minutes": 0}), 201).json(t)
	sid := str(t, s, "data.id")
	defer do(t, "PATCH", "/admin/schedules/"+sid, admin, map[string]bool{"is_active": false})
	if _, err := pool.Exec(context.Background(), `UPDATE schedules SET created_at = now() - interval '2 days' WHERE id = $1`, sid); err != nil {
		t.Fatal(err)
	}
	// Likewise the user, or today wouldn't count for them either.
	if _, err := pool.Exec(context.Background(), `UPDATE users SET created_at = now() - interval '2 days' WHERE id = $1`, uid); err != nil {
		t.Fatal(err)
	}
	// The two check-ins above were after the due time: late is not possible
	// with grace 0, so today is missed.
	day := expect(t, do(t, "GET", "/me/schedule", user.access, nil), 200).json(t)
	if str(t, day, "data.0.status") != "missed" {
		t.Fatalf("my day: %s", day)
	}
	today := now.Format("2006-01-02")
	rep := expect(t, do(t, "GET", "/admin/reports/completion?from="+today+"&to="+today+"&template_id="+tp.ID, admin, nil), 200).json(t)
	if get(t, rep, "data.totals.missed") != 1.0 {
		t.Fatalf("completion: %s", rep)
	}

	// CSV: byte order mark, formula cell escaped.
	r := expect(t, do(t, "GET", "/admin/checkins?format=csv&template_id="+tp.ID+"&from="+time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")+"&to="+time.Now().UTC().Format("2006-01-02"), admin, nil), 200)
	if !bytes.HasPrefix(r.Body, []byte("\uFEFF")) {
		t.Fatal("CSV should start with a byte order mark")
	}
	rows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(r.Body, []byte("\uFEFF")))).ReadAll()
	if err != nil || len(rows) != 3 {
		t.Fatalf("csv: %v %d rows", err, len(rows))
	}
	var notes []string
	for _, row := range rows[1:] {
		notes = append(notes, row[19])
	}
	if !strings.Contains(strings.Join(notes, "|"), "'=cmd") {
		t.Fatalf("formula not escaped: %v", notes)
	}
}

func TestAuditLog(t *testing.T) {
	admin := adminToken(t)
	newUser(t, admin, "officer", "UTC")
	r := expect(t, do(t, "GET", "/admin/audit-logs?action=user.create&limit=1", admin, nil), 200).json(t)
	if str(t, r, "data.0.action") != "user.create" || str(t, r, "data.0.actor.email") != adminEmail || get(t, r, "meta.next_cursor") == nil {
		t.Fatalf("audit: %s", r)
	}
}

// TestMigrationsRoundTrip checks every Down section: migrate a fresh database
// up, all the way down, and up again.
func TestMigrationsRoundTrip(t *testing.T) {
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE DATABASE roundtrip`); err != nil {
		t.Fatal(err)
	}
	url := strings.Replace(dbURL, "/checkin?", "/roundtrip?", 1)
	if err := db.Migrate(ctx, url, "up"); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, url, "reset"); err != nil {
		t.Fatal("down to zero:", err)
	}
	rt, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	var n int
	_ = rt.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'public' AND table_name NOT LIKE 'river%' AND table_name <> 'goose_db_version'`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d tables left after migrating down", n)
	}
	if err := db.Migrate(ctx, url, "up"); err != nil {
		t.Fatal("up again:", err)
	}
}
