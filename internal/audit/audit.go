// Package audit records who changed what. Write audit rows in the same
// transaction as the change they describe.
package audit

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/db"
)

// Log inserts an audit row. actorID is nil for system actions (e.g. bootstrap).
func Log(ctx context.Context, q db.Querier, actorID *uuid.UUID, action, entity, entityID string, data any) error {
	if data == nil {
		data = map[string]any{}
	}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, action, entity, entity_id, data) VALUES ($1, $2, $3, $4, $5)`,
		actorID, action, entity, entityID, b)
	return err
}
