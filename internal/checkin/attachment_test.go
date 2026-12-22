package checkin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/checklist"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestSniff(t *testing.T) {
	heic := append([]byte{0, 0, 0, 24}, []byte("ftypheic\x00\x00\x00\x00mif1heic")...)
	cases := map[string]struct {
		data []byte
		ct   string
	}{
		"png":  {pngBytes(t, 2, 2), "image/png"},
		"jpeg": {[]byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00"), "image/jpeg"},
		"webp": {[]byte("RIFF\x24\x00\x00\x00WEBPVP8 "), "image/webp"},
		"heic": {heic, "image/heic"},
		"mp4":  {append([]byte{0, 0, 0, 24}, []byte("ftypisom\x00\x00\x00\x00")...), ""},
		"gif":  {[]byte("GIF89a......"), ""},
		"text": {[]byte("hello world"), ""},
	}
	for name, tc := range cases {
		ct, _, ok := sniff(tc.data)
		if ct != tc.ct || ok != (tc.ct != "") {
			t.Errorf("%s: got %q %v, want %q", name, ct, ok, tc.ct)
		}
	}
}

func TestMediaComplete(t *testing.T) {
	a, b, c, d := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	items := []checklist.Item{
		{ID: a, ItemType: checklist.TypePhoto, IsRequired: true},                             // needs 1
		{ID: b, ItemType: checklist.TypePhoto, Options: checklist.Options{MinCount: ptr(2)}}, // needs 2
		{ID: c, ItemType: checklist.TypePhoto},                                               // optional
		{ID: d, ItemType: checklist.TypePhoto, IsRequired: true, ArchivedAt: &archived},      // archived: ignored
		{ID: uuid.New(), ItemType: checklist.TypeCheckbox, IsRequired: true},                 // not a photo
	}
	if mediaComplete(items, nil) {
		t.Fatal("no photos yet: want incomplete")
	}
	if mediaComplete(items, map[uuid.UUID]int{a: 1, b: 1}) {
		t.Fatal("b has 1 of 2: want incomplete")
	}
	if !mediaComplete(items, map[uuid.UUID]int{a: 1, b: 2}) {
		t.Fatal("all needs met: want complete")
	}
	if !mediaComplete([]checklist.Item{{ID: c, ItemType: checklist.TypePhoto}}, nil) {
		t.Fatal("only optional photos: want complete")
	}
	if photosNeeded(checklist.Item{IsRequired: true, Options: checklist.Options{MinCount: ptr(0)}}) != 1 {
		t.Fatal("required with min_count 0 should still need 1")
	}
}

func TestCheckUpload(t *testing.T) {
	s := &Service{cfg: Config{MaxFuture: 5 * time.Minute, MaxUploadBytes: 1 << 20}}
	img := pngBytes(t, 3, 2)
	good := func() UploadInput {
		return UploadInput{ID: uuid.New(), ItemID: photoID, TakenAt: ptr(now.Add(-time.Minute)),
			Lat: ptr(13.7), Lng: ptr(100.5), SHA256: hexSum(img), Data: img}
	}

	a, ext, err := s.checkUpload(good(), now)
	if err != nil {
		t.Fatalf("unexpected error %v %v", err, details(err))
	}
	if ext != "png" || a.ContentType != "image/png" || a.SizeBytes != int64(len(img)) {
		t.Fatalf("got %+v %q", a, ext)
	}
	if a.Width == nil || *a.Width != 3 || *a.Height != 2 {
		t.Fatalf("dimensions: %v x %v", a.Width, a.Height)
	}

	cases := []struct {
		name   string
		change func(*UploadInput)
		code   string
		field  string
	}{
		{"wrong sha", func(in *UploadInput) { in.SHA256 = hexSum([]byte("other")) }, "VALIDATION_FAILED", "sha256"},
		{"bad sha format", func(in *UploadInput) { in.SHA256 = "abc" }, "VALIDATION_FAILED", "sha256"},
		{"no id", func(in *UploadInput) { in.ID = uuid.Nil }, "VALIDATION_FAILED", "id"},
		{"no taken_at", func(in *UploadInput) { in.TakenAt = nil }, "VALIDATION_FAILED", "taken_at"},
		{"lat without lng", func(in *UploadInput) { in.Lng = nil }, "VALIDATION_FAILED", "lat"},
		{"lng out of range", func(in *UploadInput) { in.Lng = ptr(181.0) }, "VALIDATION_FAILED", "lng"},
		{"no file", func(in *UploadInput) { in.Data = nil }, "VALIDATION_FAILED", "file"},
		{"future", func(in *UploadInput) { in.TakenAt = ptr(now.Add(time.Hour)) }, "CHECKIN_TIME_IN_FUTURE", ""},
		{"too large", func(in *UploadInput) { in.Data = make([]byte, 1<<20+1) }, "ATTACHMENT_TOO_LARGE", ""},
		{"not an image", func(in *UploadInput) {
			in.Data = []byte("just some text")
			in.SHA256 = hexSum(in.Data)
		}, "UNSUPPORTED_MEDIA_TYPE", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := good()
			tc.change(&in)
			_, _, err := s.checkUpload(in, now)
			if code(err) != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
			if tc.field != "" && details(err)[tc.field] == "" {
				t.Fatalf("want an error for %s, got %v", tc.field, details(err))
			}
		})
	}
}
