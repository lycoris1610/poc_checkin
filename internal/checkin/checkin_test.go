package checkin

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/checklist"
)

func ptr[T any](v T) *T { return &v }

var (
	now      = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	tyresID  = uuid.MustParse("00000000-0000-7000-8000-000000000001")
	fuelID   = uuid.MustParse("00000000-0000-7000-8000-000000000002")
	condID   = uuid.MustParse("00000000-0000-7000-8000-000000000003")
	photoID  = uuid.MustParse("00000000-0000-7000-8000-000000000004")
	tagsID   = uuid.MustParse("00000000-0000-7000-8000-000000000005")
	oldID    = uuid.MustParse("00000000-0000-7000-8000-000000000006")
	notesID  = uuid.MustParse("00000000-0000-7000-8000-000000000007")
	archived = now.Add(-time.Hour)
)

func template() *checklist.Template {
	return &checklist.Template{
		Version: 3,
		Items: []checklist.Item{
			{ID: tyresID, Label: "Tyres OK", ItemType: checklist.TypeCheckbox, IsRequired: true},
			{ID: fuelID, Label: "Fuel", ItemType: checklist.TypeNumber, Options: checklist.Options{Min: ptr(0.0), Max: ptr(100.0)}},
			{ID: condID, Label: "Condition", ItemType: checklist.TypeSelect, Options: checklist.Options{Choices: []string{"Good", "Damaged"}}},
			{ID: photoID, Label: "Photo", ItemType: checklist.TypePhoto, IsRequired: true},
			{ID: tagsID, Label: "Tags", ItemType: checklist.TypeSelect, Options: checklist.Options{Choices: []string{"a", "b"}, Multiple: true}},
			{ID: oldID, Label: "Old", ItemType: checklist.TypeText, ArchivedAt: &archived},
			{ID: notesID, Label: "Notes", ItemType: checklist.TypeText, Options: checklist.Options{MaxLength: ptr(5)}},
		},
	}
}

func input() PutInput {
	created := time.Date(2026, 12, 22, 15, 30, 0, 123456789, time.FixedZone("ICT", 7*3600)) // 08:30 UTC
	return PutInput{
		TemplateVersion: 3,
		ClientCreatedAt: ptr(created),
		ClientUpdatedAt: ptr(created),
		Location: &LocationInput{Lat: ptr(13.7563), Lng: ptr(100.5018), AccuracyM: ptr(8.3),
			CapturedAt: ptr(created.Add(-10 * time.Second)), IsMocked: ptr(false)},
		Answers: []AnswerInput{
			{ItemID: fuelID, Value: json.RawMessage(`75.0`)},
			{ItemID: tyresID, Value: json.RawMessage(`true`)},
		},
	}
}

func code(err error) string {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func details(err error) map[string]string {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		if d, ok := ae.Details.(map[string]string); ok {
			return d
		}
	}
	return nil
}

func TestValidateOK(t *testing.T) {
	c, err := validate(input(), template(), now, 5*time.Minute)
	if err != nil {
		t.Fatalf("unexpected error: %v %v", err, details(err))
	}
	if c.ClientCreatedAt.Location() != time.UTC || c.ClientCreatedAt.Nanosecond() != 123456000 {
		t.Errorf("time not normalised to UTC microseconds: %v", c.ClientCreatedAt)
	}
	if len(c.Answers) != 2 || c.Answers[0].ItemID != tyresID {
		t.Fatalf("answers not sorted by item id: %+v", c.Answers)
	}
	if string(c.Answers[1].Value) != "75" {
		t.Errorf("value not canonical: %s", c.Answers[1].Value)
	}
	if c.Answers[0].Item.Label != "Tyres OK" {
		t.Errorf("snapshot missing: %+v", c.Answers[0].Item)
	}
	if c.MediaComplete {
		t.Error("a required photo item should leave media_complete false")
	}
}

func TestValidateLocation(t *testing.T) {
	in := input()
	in.Location = nil
	if _, err := validate(in, template(), now, 5*time.Minute); code(err) != "LOCATION_REQUIRED" {
		t.Fatalf("no location: got %v", err)
	}
	in = input()
	in.Location.AccuracyM = nil
	if _, err := validate(in, template(), now, 5*time.Minute); code(err) != "LOCATION_REQUIRED" {
		t.Fatalf("missing accuracy: got %v", err)
	}
	in = input()
	in.Location.Lat = ptr(91.0)
	in.Location.AccuracyM = ptr(0.0)
	_, err := validate(in, template(), now, 5*time.Minute)
	if d := details(err); d["location.lat"] == "" || d["location.accuracy_m"] == "" {
		t.Fatalf("out of range: got %v %v", err, d)
	}
}

func TestValidateTimes(t *testing.T) {
	in := input()
	in.ClientUpdatedAt = ptr(now.Add(6 * time.Minute))
	if _, err := validate(in, template(), now, 5*time.Minute); code(err) != "CHECKIN_TIME_IN_FUTURE" {
		t.Fatalf("future: got %v", err)
	}
	in.ClientUpdatedAt = ptr(now.Add(4 * time.Minute)) // within the allowance
	if _, err := validate(in, template(), now, 5*time.Minute); err != nil {
		t.Fatalf("within allowance: got %v %v", err, details(err))
	}
	in = input()
	in.ClientUpdatedAt = ptr(in.ClientCreatedAt.Add(-time.Second))
	if d := details(must(validate(in, template(), now, 5*time.Minute))); d["client_updated_at"] == "" {
		t.Fatalf("updated before created: got %v", d)
	}
	in = input()
	in.ClientCreatedAt = nil
	if d := details(must(validate(in, template(), now, 5*time.Minute))); d["client_created_at"] == "" {
		t.Fatalf("missing created: got %v", d)
	}
}

func must(_ *content, err error) error { return err }

func TestValidateTemplateVersion(t *testing.T) {
	in := input()
	in.TemplateVersion = 4
	if d := details(must(validate(in, template(), now, 5*time.Minute))); d["template_version"] == "" {
		t.Fatalf("newer than template: got %v", d)
	}

	// An older version skips the required check and allows archived items.
	in = input()
	in.TemplateVersion = 2
	in.Answers = []AnswerInput{{ItemID: oldID, Value: json.RawMessage(`"x"`)}}
	if _, err := validate(in, template(), now, 5*time.Minute); err != nil {
		t.Fatalf("older version: got %v %v", err, details(err))
	}
	// The current version enforces both.
	in.TemplateVersion = 3
	d := details(must(validate(in, template(), now, 5*time.Minute)))
	if !strings.Contains(d["answers[0].item_id"], "archived") || !strings.Contains(d["answers"], "Tyres OK") {
		t.Fatalf("current version: got %v", d)
	}
}

func TestValidateAnswers(t *testing.T) {
	cases := []struct {
		name  string
		item  uuid.UUID
		value string
		want  string // substring of the error for answers[1]; "" = valid
		field string
	}{
		{"checkbox needs bool", tyresID, `"yes"`, "true or false", "value"},
		{"number in range", fuelID, `100`, "", ""},
		{"number too big", fuelID, `101`, "at most 100", "value"},
		{"number as string", fuelID, `"5"`, "must be a number", "value"},
		{"select choice", condID, `"Good"`, "", ""},
		{"select unknown", condID, `"Bad"`, "one of the item's choices", "value"},
		{"multi select", tagsID, `["a","b"]`, "", ""},
		{"multi select duplicate", tagsID, `["a","a"]`, "twice", "value"},
		{"multi select not a list", tagsID, `"a"`, "list of the item's choices", "value"},
		{"text max length", notesID, `"abcdef"`, "at most 5", "value"},
		{"text unicode length", notesID, `"ทดสอบ"`, "", ""},
		{"photo takes no value", photoID, `"x"`, "photo item", "item_id"},
		{"unknown item", uuid.MustParse("00000000-0000-7000-8000-0000000000ff"), `1`, "not an item", "item_id"},
		{"duplicate item", tyresID, `true`, "answered twice", "item_id"},
		{"null is unanswered", fuelID, `null`, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := input()
			in.Answers = []AnswerInput{{ItemID: tyresID, Value: json.RawMessage(`true`)}, {ItemID: tc.item, Value: json.RawMessage(tc.value)}}
			if tc.name == "checkbox needs bool" {
				in.Answers = in.Answers[1:]
				in.Answers = append([]AnswerInput{{ItemID: fuelID, Value: json.RawMessage(`1`)}}, in.Answers...)
			}
			_, err := validate(in, template(), now, 5*time.Minute)
			got := details(err)["answers[1]."+tc.field]
			if tc.want == "" && err != nil {
				t.Fatalf("unexpected error %v %v", err, details(err))
			}
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("got %q (all: %v), want it to contain %q", got, details(err), tc.want)
			}
		})
	}
}

func TestNullAnswerNotStored(t *testing.T) {
	in := input()
	in.Answers = append(in.Answers, AnswerInput{ItemID: condID, Value: json.RawMessage(`null`)})
	c, err := validate(in, template(), now, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Answers) != 2 {
		t.Fatalf("null answer should be dropped, got %d answers", len(c.Answers))
	}
}

func TestRequiredNullIsUnanswered(t *testing.T) {
	in := input()
	in.Answers = []AnswerInput{{ItemID: tyresID, Value: json.RawMessage(`null`)}}
	if d := details(must(validate(in, template(), now, 5*time.Minute))); !strings.Contains(d["answers"], "Tyres OK") {
		t.Fatalf("got %v", d)
	}
}

func TestSameContentDetectsRetry(t *testing.T) {
	a, err := validate(input(), template(), now, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// What a stored copy looks like after a round trip: times in another
	// location, values re-encoded the way jsonb returns them.
	stored := &Checkin{
		TemplateVersion: a.TemplateVersion, Note: a.Note, Location: a.Location,
		ClientCreatedAt: a.ClientCreatedAt.In(time.Local), ClientUpdatedAt: a.ClientUpdatedAt.In(time.Local),
	}
	stored.Location.CapturedAt = stored.Location.CapturedAt.In(time.Local)
	for _, ans := range a.Answers {
		_, canon, _ := decodeValue(json.RawMessage(" " + string(ans.Value) + " "))
		stored.Answers = append(stored.Answers, Answer{ItemID: ans.ItemID, Value: canon})
	}
	if !sameContent(contentOf(stored), *a) {
		t.Fatal("a round-tripped copy should compare equal")
	}

	in := input()
	in.Note = "changed"
	b, _ := validate(in, template(), now, 5*time.Minute)
	if sameContent(*a, *b) {
		t.Fatal("a changed note should compare different")
	}
	in = input()
	in.Answers[0].Value = json.RawMessage(`76`)
	b, _ = validate(in, template(), now, 5*time.Minute)
	if sameContent(*a, *b) {
		t.Fatal("a changed answer should compare different")
	}
}

func TestDecodeValueCanonical(t *testing.T) {
	_, a, _ := decodeValue(json.RawMessage(`{"b":1.0,"a":[1, 2]}`))
	_, b, _ := decodeValue(json.RawMessage(`{"a":[1,2],"b":1}`))
	if string(a) != string(b) {
		t.Fatalf("%s != %s", a, b)
	}
}

func TestClockSkew(t *testing.T) {
	if clockSkew(now, nil) != nil {
		t.Fatal("no device time should give no skew")
	}
	if got := *clockSkew(now, ptr(now.Add(-90*time.Second))); got != 90 {
		t.Fatalf("device 90s behind: got %d", got)
	}
	if got := *clockSkew(now, ptr(now.Add(30*time.Second))); got != -30 {
		t.Fatalf("device 30s ahead: got %d", got)
	}
}

func TestCursorRoundTrip(t *testing.T) {
	c := Cursor{UpdatedAt: time.Date(2026, 12, 22, 8, 0, 0, 123456000, time.UTC), ID: tyresID}
	got, err := decodeCursor(encodeCursor(c))
	if err != nil {
		t.Fatal(err)
	}
	if !got.UpdatedAt.Equal(c.UpdatedAt) || got.ID != c.ID {
		t.Fatalf("got %+v, want %+v", got, c)
	}
	for _, bad := range []string{"!!!", "bm9waXBl", ""} {
		if _, err := decodeCursor(bad); err == nil {
			t.Errorf("cursor %q should be invalid", bad)
		}
	}
}
