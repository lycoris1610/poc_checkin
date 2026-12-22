// Package site manages sites (places where check-ins are expected, such as
// depots) and works out which site a location is at.
package site

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/user"
)

const (
	maxNameLen = 200
	minRadiusM = 10
	maxRadiusM = 50000
)

type Site struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Lat       float64   `json:"lat"`
	Lng       float64   `json:"lng"`
	RadiusM   float64   `json:"radius_m"`
	IsActive  bool      `json:"is_active"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Input creates a site (all fields but is_active required) or changes one
// (only the fields sent).
type Input struct {
	Name     *string  `json:"name"`
	Lat      *float64 `json:"lat"`
	Lng      *float64 `json:"lng"`
	RadiusM  *float64 `json:"radius_m"`
	IsActive *bool    `json:"is_active"`
}

func (in *Input) normalise(create bool) map[string]string {
	errs := map[string]string{}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		in.Name = &n
	}
	if create {
		for field, missing := range map[string]bool{
			"name": in.Name == nil, "lat": in.Lat == nil, "lng": in.Lng == nil, "radius_m": in.RadiusM == nil,
		} {
			if missing {
				errs[field] = "is required"
			}
		}
	}
	if in.Name != nil && (*in.Name == "" || len(*in.Name) > maxNameLen) {
		errs["name"] = fmt.Sprintf("is required (max %d characters)", maxNameLen)
	}
	if in.Lat != nil && (math.IsNaN(*in.Lat) || *in.Lat < -90 || *in.Lat > 90) {
		errs["lat"] = "must be between -90 and 90"
	}
	if in.Lng != nil && (math.IsNaN(*in.Lng) || *in.Lng < -180 || *in.Lng > 180) {
		errs["lng"] = "must be between -180 and 180"
	}
	if in.RadiusM != nil && (math.IsNaN(*in.RadiusM) || *in.RadiusM < minRadiusM || *in.RadiusM > maxRadiusM) {
		errs["radius_m"] = fmt.Sprintf("must be between %d and %d metres", minRadiusM, maxRadiusM)
	}
	return errs
}

// --- geofence ---

const (
	StatusNotRequired = "not_required"
	StatusInside      = "inside"
	StatusOutside     = "outside"
)

// Match is where a location is relative to the active sites.
type Match struct {
	Site      *Site    // the nearest site the location is inside, if any
	DistanceM *float64 // to the nearest site; nil when there are no sites
}

// Locate finds the nearest site whose radius contains the location. GPS
// accuracy counts in the user's favour, up to the site's own radius, so a
// poor fix at the depot gate isn't flagged.
func Locate(sites []Site, lat, lng, accuracyM float64) Match {
	var m Match
	best := math.Inf(1)
	for i := range sites {
		d := DistanceM(lat, lng, sites[i].Lat, sites[i].Lng)
		if m.DistanceM == nil || d < *m.DistanceM {
			v := d
			m.DistanceM = &v
		}
		if d <= sites[i].RadiusM+min(accuracyM, sites[i].RadiusM) && d < best {
			best, m.Site = d, &sites[i]
		}
	}
	if m.DistanceM != nil {
		r := math.Round(*m.DistanceM*10) / 10
		m.DistanceM = &r
	}
	return m
}

// Status is the geofence status of a check-in for a template.
func (m Match) Status(geofence bool) string {
	switch {
	case !geofence:
		return StatusNotRequired
	case m.Site != nil:
		return StatusInside
	default:
		return StatusOutside // also when no sites are set up: it wasn't at a known site
	}
}

// DistanceM is the great-circle distance in metres (haversine).
func DistanceM(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadiusM = 6371008.8
	rad := math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLng := (lng2 - lng1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthRadiusM * math.Asin(math.Min(1, math.Sqrt(a)))
}

// --- storage ---

type Repo struct{ q db.Querier }

func NewRepo(q db.Querier) Repo { return Repo{q: q} }

func (r Repo) WithQ(q db.Querier) Repo { return Repo{q: q} }

const columns = `id, name, lat, lng, radius_m, is_active, created_at, updated_at`

func scan(row pgx.Row) (*Site, error) {
	var s Site
	if err := row.Scan(&s.ID, &s.Name, &s.Lat, &s.Lng, &s.RadiusM, &s.IsActive, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, err
	}
	s.CreatedAt, s.UpdatedAt = s.CreatedAt.UTC(), s.UpdatedAt.UTC()
	return &s, nil
}

// List returns sites by name; activeOnly leaves out switched-off ones.
func (r Repo) List(ctx context.Context, activeOnly bool) ([]Site, error) {
	q := `SELECT ` + columns + ` FROM sites`
	if activeOnly {
		q += ` WHERE is_active`
	}
	rows, err := r.q.Query(ctx, q+` ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Site{}
	for rows.Next() {
		s, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func (r Repo) Get(ctx context.Context, id uuid.UUID) (*Site, error) {
	return scan(r.q.QueryRow(ctx, `SELECT `+columns+` FROM sites WHERE id = $1`, id))
}

// --- service ---

type Service struct {
	pool *pgxpool.Pool
	repo Repo
}

func NewService(pool *pgxpool.Pool) *Service { return &Service{pool: pool, repo: NewRepo(pool)} }

func (s *Service) List(ctx context.Context, activeOnly bool) ([]Site, error) {
	return s.repo.List(ctx, activeOnly)
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Site, error) {
	out, err := s.repo.Get(ctx, id)
	if db.IsNotFound(err) {
		return nil, apperr.ErrNotFound
	}
	return out, err
}

func (s *Service) Create(ctx context.Context, actor *user.User, in Input) (*Site, error) {
	if errs := in.normalise(true); len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	active := in.IsActive == nil || *in.IsActive
	id := uuid.Must(uuid.NewV7())
	var out *Site
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = scan(tx.QueryRow(ctx, `
			INSERT INTO sites (id, name, lat, lng, radius_m, is_active, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+columns,
			id, *in.Name, *in.Lat, *in.Lng, *in.RadiusM, active, actor.ID))
		if err != nil {
			return err
		}
		return audit.Log(ctx, tx, &actor.ID, "site.create", "site", id.String(), out)
	})
	return out, err
}

// Update changes the fields sent. Check-ins already saved keep the site and
// status worked out when they were saved.
func (s *Service) Update(ctx context.Context, actor *user.User, id uuid.UUID, in Input) (*Site, error) {
	if errs := in.normalise(false); len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	var out *Site
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = scan(tx.QueryRow(ctx, `
			UPDATE sites SET
				name = COALESCE($2, name), lat = COALESCE($3, lat), lng = COALESCE($4, lng),
				radius_m = COALESCE($5, radius_m), is_active = COALESCE($6, is_active)
			WHERE id = $1 RETURNING `+columns,
			id, in.Name, in.Lat, in.Lng, in.RadiusM, in.IsActive))
		if db.IsNotFound(err) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		return audit.Log(ctx, tx, &actor.ID, "site.update", "site", id.String(), in)
	})
	return out, err
}
