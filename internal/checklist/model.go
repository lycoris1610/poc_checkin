// Package checklist manages per-role checklist templates and their items.
//
// Templates are versioned: every change to a template or to any of its items
// increments Template.Version, so a check-in can record the version it was
// filled against. Items are archived, never deleted, and an item's type can't
// change after it is created.
package checklist

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Item types.
const (
	TypeCheckbox = "checkbox"
	TypeText     = "text"
	TypeNumber   = "number"
	TypeSelect   = "select"
	TypePhoto    = "photo"
)

// Limits.
const (
	maxNameLen        = 200
	maxDescriptionLen = 2000
	maxLabelLen       = 300
	maxItemsPerCreate = 200
	maxTextLength     = 10000
	maxChoices        = 100
	maxChoiceLen      = 200
	maxPhotoCount     = 20
)

func validItemType(t string) bool {
	switch t {
	case TypeCheckbox, TypeText, TypeNumber, TypeSelect, TypePhoto:
		return true
	}
	return false
}

// RoleRef is the role a template belongs to.
type RoleRef struct {
	ID   uuid.UUID `json:"id"`
	Code string    `json:"code"`
	Name string    `json:"name"`
}

type Template struct {
	ID          uuid.UUID `json:"id"`
	Role        RoleRef   `json:"role"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Version     int       `json:"version"`
	IsActive    bool      `json:"is_active"`
	// Geofence: check-ins are expected at a site, and are flagged
	// geofence_status=outside when not (never rejected).
	Geofence  bool      `json:"geofence"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Items     []Item    `json:"items"`
}

type Item struct {
	ID         uuid.UUID  `json:"id"`
	Label      string     `json:"label"`
	ItemType   string     `json:"item_type" enums:"checkbox,text,number,select,photo"`
	Options    Options    `json:"options"`
	IsRequired bool       `json:"is_required"`
	SortOrder  int        `json:"sort_order"`
	ArchivedAt *time.Time `json:"archived_at"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// Options holds the settings for one item type. Only the fields for the item's
// own type may be set:
//
//	text:   max_length
//	number: min, max
//	select: choices (required), multiple
//	photo:  min_count, max_count
//	checkbox: none
type Options struct {
	MaxLength *int     `json:"max_length,omitempty"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	Choices   []string `json:"choices,omitempty"`
	Multiple  bool     `json:"multiple,omitempty"`
	MinCount  *int     `json:"min_count,omitempty"`
	MaxCount  *int     `json:"max_count,omitempty"`
}

// parseOptions decodes raw item options strictly (unknown keys are an error,
// to catch typos). Empty or null input means no options.
func parseOptions(raw json.RawMessage) (Options, error) {
	var o Options
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return o, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return o, fmt.Errorf("must be an object with only the keys allowed for the item type")
	}
	return o, nil
}

// validateOptions checks o against itemType and normalises select choices
// (trimmed). It returns a message for the "options" field, or "" when valid.
func validateOptions(itemType string, o *Options) string {
	var foreign []string
	check := func(set bool, key string, types ...string) {
		if !set {
			return
		}
		for _, t := range types {
			if t == itemType {
				return
			}
		}
		foreign = append(foreign, key)
	}
	check(o.MaxLength != nil, "max_length", TypeText)
	check(o.Min != nil, "min", TypeNumber)
	check(o.Max != nil, "max", TypeNumber)
	check(o.Choices != nil, "choices", TypeSelect)
	check(o.Multiple, "multiple", TypeSelect)
	check(o.MinCount != nil, "min_count", TypePhoto)
	check(o.MaxCount != nil, "max_count", TypePhoto)
	if len(foreign) > 0 {
		return fmt.Sprintf("%s not allowed for %s items", strings.Join(foreign, ", "), itemType)
	}

	switch itemType {
	case TypeText:
		if o.MaxLength != nil && (*o.MaxLength < 1 || *o.MaxLength > maxTextLength) {
			return fmt.Sprintf("max_length must be between 1 and %d", maxTextLength)
		}
	case TypeNumber:
		if o.Min != nil && o.Max != nil && *o.Min > *o.Max {
			return "min must not be greater than max"
		}
	case TypeSelect:
		if len(o.Choices) == 0 || len(o.Choices) > maxChoices {
			return fmt.Sprintf("choices must list 1 to %d options", maxChoices)
		}
		seen := make(map[string]bool, len(o.Choices))
		for i, c := range o.Choices {
			c = strings.TrimSpace(c)
			if c == "" || len(c) > maxChoiceLen {
				return fmt.Sprintf("each choice must be 1 to %d characters", maxChoiceLen)
			}
			if seen[c] {
				return fmt.Sprintf("choice %q is listed twice", c)
			}
			seen[c] = true
			o.Choices[i] = c
		}
	case TypePhoto:
		if o.MinCount != nil && (*o.MinCount < 0 || *o.MinCount > maxPhotoCount) {
			return fmt.Sprintf("min_count must be between 0 and %d", maxPhotoCount)
		}
		if o.MaxCount != nil && (*o.MaxCount < 1 || *o.MaxCount > maxPhotoCount) {
			return fmt.Sprintf("max_count must be between 1 and %d", maxPhotoCount)
		}
		if o.MinCount != nil && o.MaxCount != nil && *o.MinCount > *o.MaxCount {
			return "min_count must not be greater than max_count"
		}
	}
	return ""
}
