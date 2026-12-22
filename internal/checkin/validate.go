package checkin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/checklist"
)

// content is a check-in's user data after validation: what an edit changes,
// and what two requests are compared on to detect a retry.
type content struct {
	TemplateVersion int       `json:"template_version"`
	Note            string    `json:"note"`
	Location        Location  `json:"location"`
	ClientCreatedAt time.Time `json:"client_created_at"`
	ClientUpdatedAt time.Time `json:"client_updated_at"`
	Answers         []Answer  `json:"answers"` // sorted by item id, values canonical
	MediaComplete   bool      `json:"-"`
}

// contentOf extracts the comparable content of a stored check-in.
func contentOf(c *Checkin) content {
	return content{
		TemplateVersion: c.TemplateVersion,
		Note:            c.Note,
		Location:        c.Location,
		ClientCreatedAt: c.ClientCreatedAt,
		ClientUpdatedAt: c.ClientUpdatedAt,
		Answers:         c.Answers,
	}
}

// sameContent reports whether a and b hold the same user data. Item snapshots
// are not compared: they follow from the item ids.
func sameContent(a, b content) bool {
	la, lb := a.Location, b.Location
	sameLoc := la.Lat == lb.Lat && la.Lng == lb.Lng && la.AccuracyM == lb.AccuracyM &&
		la.IsMocked == lb.IsMocked && la.CapturedAt.Equal(lb.CapturedAt)
	if a.TemplateVersion != b.TemplateVersion || a.Note != b.Note || !sameLoc ||
		!a.ClientCreatedAt.Equal(b.ClientCreatedAt) || !a.ClientUpdatedAt.Equal(b.ClientUpdatedAt) ||
		len(a.Answers) != len(b.Answers) {
		return false
	}
	for i := range a.Answers {
		if a.Answers[i].ItemID != b.Answers[i].ItemID || !bytes.Equal(a.Answers[i].Value, b.Answers[i].Value) {
			return false
		}
	}
	return true
}

// dbTime matches what Postgres stores: UTC, microseconds.
func dbTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// validate checks in against tmpl (which must include archived items) and
// returns the normalised content. Errors are, in order of precedence:
// LOCATION_REQUIRED, CHECKIN_TIME_IN_FUTURE, VALIDATION_FAILED.
func validate(in PutInput, tmpl *checklist.Template, now time.Time, maxFuture time.Duration) (*content, error) {
	loc := in.Location
	if loc == nil {
		return nil, ErrLocationRequired
	}
	var missing []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"lat", loc.Lat != nil}, {"lng", loc.Lng != nil}, {"accuracy_m", loc.AccuracyM != nil},
		{"captured_at", loc.CapturedAt != nil}, {"is_mocked", loc.IsMocked != nil},
	} {
		if !f.set {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return nil, ErrLocationRequired.WithDetails(map[string]any{"missing": missing})
	}

	errs := map[string]string{}
	if in.ClientCreatedAt == nil {
		errs["client_created_at"] = "is required (RFC 3339 with offset)"
	}
	if in.ClientUpdatedAt == nil {
		errs["client_updated_at"] = "is required (RFC 3339 with offset)"
	}
	if len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}

	limit := now.Add(maxFuture)
	future := map[string]string{}
	for name, t := range map[string]time.Time{
		"client_created_at":    *in.ClientCreatedAt,
		"client_updated_at":    *in.ClientUpdatedAt,
		"location.captured_at": *loc.CapturedAt,
	} {
		if t.After(limit) {
			future[name] = fmt.Sprintf("is %s ahead of the server clock", t.Sub(now).Round(time.Second))
		}
	}
	if len(future) > 0 {
		return nil, ErrTimeInFuture.WithDetails(future)
	}

	c := &content{
		TemplateVersion: in.TemplateVersion,
		Note:            in.Note,
		ClientCreatedAt: dbTime(*in.ClientCreatedAt),
		ClientUpdatedAt: dbTime(*in.ClientUpdatedAt),
		Location: Location{
			Lat: *loc.Lat, Lng: *loc.Lng, AccuracyM: *loc.AccuracyM,
			CapturedAt: dbTime(*loc.CapturedAt), IsMocked: *loc.IsMocked,
		},
	}
	if c.ClientUpdatedAt.Before(c.ClientCreatedAt) {
		errs["client_updated_at"] = "must not be before client_created_at"
	}
	if !finite(c.Location.Lat) || c.Location.Lat < -90 || c.Location.Lat > 90 {
		errs["location.lat"] = "must be between -90 and 90"
	}
	if !finite(c.Location.Lng) || c.Location.Lng < -180 || c.Location.Lng > 180 {
		errs["location.lng"] = "must be between -180 and 180"
	}
	if !finite(c.Location.AccuracyM) || c.Location.AccuracyM <= 0 || c.Location.AccuracyM > maxAccuracyM {
		errs["location.accuracy_m"] = fmt.Sprintf("must be more than 0 and at most %d", maxAccuracyM)
	}
	if len(c.Note) > maxNoteLen {
		errs["note"] = fmt.Sprintf("max %d characters", maxNoteLen)
	}
	if in.TemplateVersion < 1 || in.TemplateVersion > tmpl.Version {
		errs["template_version"] = fmt.Sprintf("must be between 1 and the template's current version (%d)", tmpl.Version)
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	current := in.TemplateVersion == tmpl.Version

	if len(in.Answers) > maxAnswers {
		errs["answers"] = fmt.Sprintf("at most %d answers", maxAnswers)
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	items := make(map[uuid.UUID]checklist.Item, len(tmpl.Items))
	for _, it := range tmpl.Items {
		items[it.ID] = it
	}
	answered := map[uuid.UUID]bool{}
	for i, a := range in.Answers {
		key := fmt.Sprintf("answers[%d]", i)
		it, ok := items[a.ItemID]
		switch {
		case !ok:
			errs[key+".item_id"] = "is not an item of this template"
			continue
		case answered[a.ItemID]:
			errs[key+".item_id"] = "is answered twice"
			continue
		case current && it.ArchivedAt != nil:
			errs[key+".item_id"] = "is archived in this template version"
			continue
		case it.ItemType == checklist.TypePhoto:
			errs[key+".item_id"] = "is a photo item: upload photos instead of sending a value"
			continue
		}
		answered[a.ItemID] = true
		v, canon, err := decodeValue(a.Value)
		if err != nil {
			errs[key+".value"] = "must be valid JSON"
			continue
		}
		if v == nil { // explicit null: unanswered
			delete(answered, a.ItemID)
			continue
		}
		if msg := validateValue(it, v); msg != "" {
			errs[key+".value"] = msg
			continue
		}
		c.Answers = append(c.Answers, Answer{ItemID: it.ID, Item: snapshot(it), Value: canon})
	}

	// Required items are enforced only against the template version the client
	// has: a check-in filled offline against an older version is still accepted.
	c.MediaComplete = true
	for _, it := range tmpl.Items {
		if it.ArchivedAt != nil {
			continue
		}
		if it.ItemType == checklist.TypePhoto {
			if it.IsRequired || (it.Options.MinCount != nil && *it.Options.MinCount > 0) {
				c.MediaComplete = false // until photos arrive (Phase 4)
			}
			continue
		}
		if current && it.IsRequired && !answered[it.ID] {
			errs["answers"] = appendMsg(errs["answers"], fmt.Sprintf("required item %s (%q) is not answered", it.ID, it.Label))
		}
	}
	if len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	slices.SortFunc(c.Answers, func(a, b Answer) int { return strings.Compare(a.ItemID.String(), b.ItemID.String()) })
	if c.Answers == nil {
		c.Answers = []Answer{}
	}
	return c, nil
}

func snapshot(it checklist.Item) ItemSnapshot {
	return ItemSnapshot{Label: it.Label, ItemType: it.ItemType, Options: it.Options, IsRequired: it.IsRequired}
}

// decodeValue parses a JSON answer value and returns it re-encoded in a
// canonical form (numbers as float64, object keys sorted) for comparison.
func decodeValue(raw json.RawMessage) (any, json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, json.RawMessage("null"), nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, nil, err
	}
	canon, err := json.Marshal(v)
	return v, canon, err
}

// validateValue checks one answer against its item. It returns "" when valid.
func validateValue(it checklist.Item, v any) string {
	o := it.Options
	switch it.ItemType {
	case checklist.TypeCheckbox:
		if _, ok := v.(bool); !ok {
			return "must be true or false"
		}
	case checklist.TypeText:
		s, ok := v.(string)
		if !ok {
			return "must be a string"
		}
		max := defaultTextMax
		if o.MaxLength != nil {
			max = *o.MaxLength
		}
		if utf8.RuneCountInString(s) > max {
			return fmt.Sprintf("must be at most %d characters", max)
		}
	case checklist.TypeNumber:
		n, ok := v.(float64)
		if !ok {
			return "must be a number"
		}
		if o.Min != nil && n < *o.Min {
			return fmt.Sprintf("must be at least %v", *o.Min)
		}
		if o.Max != nil && n > *o.Max {
			return fmt.Sprintf("must be at most %v", *o.Max)
		}
	case checklist.TypeSelect:
		if !o.Multiple {
			s, ok := v.(string)
			if !ok || !slices.Contains(o.Choices, s) {
				return "must be one of the item's choices"
			}
			return ""
		}
		list, ok := v.([]any)
		if !ok {
			return "must be a list of the item's choices"
		}
		seen := map[string]bool{}
		for _, e := range list {
			s, ok := e.(string)
			if !ok || !slices.Contains(o.Choices, s) {
				return "must be a list of the item's choices"
			}
			if seen[s] {
				return fmt.Sprintf("lists %q twice", s)
			}
			seen[s] = true
		}
	default:
		return "this item type takes no value"
	}
	return ""
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func appendMsg(cur, msg string) string {
	if cur == "" {
		return msg
	}
	return cur + "; " + msg
}
