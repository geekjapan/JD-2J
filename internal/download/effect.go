package download

import (
	"context"
	"database/sql"
	"errors"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

// ExecuteEffect gives one Core adapter permission for exactly one attempt, without redirects or retries.
func (e *Engine) ExecuteEffect(ctx context.Context, principal, id string, send func(context.Context, string, Effect) error) error {
	if send == nil || !api.Identifier(principal) || !reference.MatchString(id) {
		return api.Invalid
	}
	if ctx.Err() != nil {
		return api.Public(ctx.Err())
	}
	var data []byte
	var state string
	err := e.db.QueryRowContext(ctx, "SELECT intent,state FROM operations WHERE id=? AND principal=?", id, principal).Scan(&data, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return api.UnknownOperation
	}
	if err != nil {
		return ErrDisk
	}
	x, err := api.Decode[Intent](data)
	if err != nil || x.Effect == nil {
		return api.Invalid
	}
	if err = e.check(principal, x); err != nil {
		return err
	}
	switch state {
	case "completed":
		return nil
	case "needs_reconciliation":
		return api.Reconcile
	case "accepted":
	default:
		return api.Denied
	}
	// Persist the recovery state before sending. A crash cannot grant a second attempt.
	claim, err := e.db.ExecContext(ctx, `UPDATE operations SET state='needs_reconciliation',attempt=1
 WHERE principal=? AND id=? AND state='accepted' AND attempt=0 AND intent=?`, principal, id, data)
	if err != nil {
		return ErrDisk
	}
	if n, err := claim.RowsAffected(); err != nil || n != 1 {
		if err == nil && n == 0 && e.db.QueryRowContext(ctx, "SELECT state FROM operations WHERE principal=? AND id=? AND intent=?", principal, id, data).Scan(&state) == nil && state == "completed" {
			return nil
		}
		return api.Reconcile
	}
	ctx, cancel := context.WithDeadline(ctx, time.UnixMilli(x.Effect.ExpiresMS))
	defer cancel()
	if e.check(principal, x) != nil || ctx.Err() != nil || send(ctx, id, *x.Effect) != nil {
		return api.Reconcile
	}
	result, err := e.db.Exec(`UPDATE operations SET state='completed'
 WHERE principal=? AND id=? AND state='needs_reconciliation' AND attempt=1 AND intent=?`, principal, id, data)
	if err != nil {
		return api.Reconcile
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return api.Reconcile
	}
	return nil
}
