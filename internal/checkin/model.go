// Package checkin stores check-ins: a user's answers to a checklist template,
// with GPS and device timestamps. Check-ins are created offline with a
// client-generated id, sent with PUT (create or edit), and keep every earlier
// version in checkin_revisions. See docs/OFFLINE_SYNC.md.
package checkin

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/checklist"
)

// MaxBatch is the most check-ins one POST /checkins/sync accepts.
const MaxBatch = 50

// Results of a PUT or of one item of a batch sync.
const (
	ResultCreated   = "created"
	ResultUpdated   = "updated"
	ResultUnchanged = "unchanged"
	ResultConflict  = "conflict"
	ResultRejected  = "rejected"
)

// Revision reasons.
const (
	ReasonEdited       = "edited"
	ReasonConflictLost = "conflict_lost"
)

const (
	maxNoteLen     = 5000
	maxAnswers     = 500
	maxBatch       = MaxBatch
	maxAccuracyM   = 100000
	defaultLimit   = 50
	maxLimit       = 200
	syncOverlap    = 10 * time.Second // see Service.ListChanged
	maxClockSkewS  = 10 * 365 * 24 * 3600
	defaultTextMax = 10000
)

var (
	ErrLocationRequired = apperr.New(http.StatusUnprocessableEntity, "LOCATION_REQUIRED",
		"A GPS location is required.")
	ErrTimeInFuture = apperr.New(http.StatusUnprocessableEntity, "CHECKIN_TIME_IN_FUTURE",
		"A device time is in the future. Check the device clock.")
	ErrConflict = apperr.New(http.StatusConflict, "CHECKIN_CONFLICT",
		"A newer version of this check-in exists. Replace the local copy with details.server.")
)

type Location struct {
	Lat        float64   `json:"lat"`
	Lng        float64   `json:"lng"`
	AccuracyM  float64   `json:"accuracy_m"`
	CapturedAt time.Time `json:"captured_at"`
	IsMocked   bool      `json:"is_mocked"`
}

// ItemSnapshot is a checklist item as it was when answered.
type ItemSnapshot struct {
	Label      string            `json:"label"`
	ItemType   string            `json:"item_type"`
	Options    checklist.Options `json:"options"`
	IsRequired bool              `json:"is_required"`
}

type Answer struct {
	ItemID uuid.UUID       `json:"item_id"`
	Item   ItemSnapshot    `json:"item"`
	Value  json.RawMessage `json:"value" swaggertype:"object"`
}

type Checkin struct {
	ID               uuid.UUID `json:"id"`
	UserID           uuid.UUID `json:"user_id"`
	TemplateID       uuid.UUID `json:"template_id"`
	TemplateVersion  int       `json:"template_version"`
	Revision         int       `json:"revision"`
	Note             string    `json:"note"`
	Location         Location  `json:"location"`
	ClientCreatedAt  time.Time `json:"client_created_at"`
	ClientUpdatedAt  time.Time `json:"client_updated_at"`
	ServerReceivedAt time.Time `json:"server_received_at"`
	MediaComplete    bool      `json:"media_complete"`
	ReceivedLate     bool      `json:"received_late"`
	ClockSkewSeconds *int      `json:"clock_skew_seconds"`
	DeviceID         string    `json:"device_id"`
	AppVersion       string    `json:"app_version"`
	// Site is the nearest active site containing the location, when saved.
	Site *SiteRef `json:"site"`
	// SiteDistanceM is metres to the nearest active site; null if there are none.
	SiteDistanceM  *float64     `json:"site_distance_m"`
	GeofenceStatus string       `json:"geofence_status" enums:"not_required,inside,outside"`
	Answers        []Answer     `json:"answers"`
	Attachments    []Attachment `json:"attachments"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
}

type SiteRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type Revision struct {
	Revision        int       `json:"revision"`
	Reason          string    `json:"reason" enums:"edited,conflict_lost"`
	ClientUpdatedAt time.Time `json:"client_updated_at"`
	CreatedAt       time.Time `json:"created_at"`
	Snapshot        Checkin   `json:"snapshot"`
}

// --- input ---

// LocationInput uses pointers so a missing field can be told from a zero one.
type LocationInput struct {
	Lat        *float64   `json:"lat"`
	Lng        *float64   `json:"lng"`
	AccuracyM  *float64   `json:"accuracy_m"`
	CapturedAt *time.Time `json:"captured_at"`
	IsMocked   *bool      `json:"is_mocked"`
}

type AnswerInput struct {
	ItemID uuid.UUID       `json:"item_id"`
	Value  json.RawMessage `json:"value" swaggertype:"object"`
}

// PutInput is the body of PUT /checkins/{id}.
type PutInput struct {
	TemplateID      uuid.UUID      `json:"template_id"`
	TemplateVersion int            `json:"template_version"`
	BaseRevision    int            `json:"base_revision"` // the server revision last seen; 0 for new
	ClientCreatedAt *time.Time     `json:"client_created_at"`
	ClientUpdatedAt *time.Time     `json:"client_updated_at"`
	Location        *LocationInput `json:"location"`
	Note            string         `json:"note"`
	Answers         []AnswerInput  `json:"answers"`
}

// SyncItem is one check-in of a batch: PutInput plus its id.
type SyncItem struct {
	ID uuid.UUID `json:"id"`
	PutInput
}

// Meta is request data that isn't part of the check-in itself.
type Meta struct {
	DeviceID   string
	AppVersion string
	DeviceTime *time.Time // X-Device-Time: the device clock when the request was sent
}
