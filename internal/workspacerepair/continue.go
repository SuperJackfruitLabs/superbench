package workspacerepair

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/initrepair"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/operationcontrol"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/transferguard"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
)

func (m Manager) Continue(ctx context.Context, key, id, token string) (out *Result, operationErr error) {
	ctx, err := m.controlled(ctx)
	if err != nil {
		return nil, err
	}
	if !requestID.MatchString(key) || !requestID.MatchString(id) || token == "" {
		return nil, errors.New("initialization repair continuation requires its exact ID and capability")
	}
	var owned, finished *model.Bench
	var completed *Result
	authorized := false
	defer func() {
		if !authorized {
			return
		}
		if operationErr == nil && finished != nil {
			// Readiness dropped the marker the shared view requires.
			out = projection(finished, id, true)
			return
		}
		current, readErr := m.view(key, id, token, false)
		out = current
		operationErr = errors.Join(operationErr, readErr)
		// The final read is inside the cancellation boundary as well.
		if ctxErr := ctx.Err(); ctxErr != nil || errors.Is(operationErr, transferguard.ErrGuard) {
			_, stopErr := m.Prep.Stop(key, token, false)
			current, readErr = m.view(key, id, token, false)
			out = current
			operationErr = errors.Join(operationErr, ctxErr, stopErr, readErr)
		}
	}()
	err = m.Prep.Gate(key, func() error {
		return m.Prep.Update(func(rows benchstate.Database, tx *sql.Tx) error {
			if err := operationcontrol.GuardContext(ctx, tx, rows[key]); err != nil {
				return err
			}
			b := rows[key]
			stale := errors.New("initialization repair epoch is not current")
			if b == nil || b.Workspace == nil {
				return stale
			}
			// Readiness drops the marker; a completed epoch replays from its journal row.
			marker := b.Workspace.InitializationRepair
			if marker != nil && marker.ID != id || marker == nil && b.Workspace.Phase != "ready" {
				return stale
			}
			j, err := initrepair.Get(tx, b.Workspace.ID, id)
			if marker == nil && err == sql.ErrNoRows {
				return stale
			}
			if err != nil {
				return err
			}
			if j.Key != key || marker != nil && j.Digest != marker.Digest || subtle.ConstantTimeCompare([]byte(j.OwnerDigest), []byte(hashBytes([]byte(token)))) != 1 {
				return errors.New("initialization repair capability does not own this epoch")
			}
			if j.Status == "completed" && b.Workspace.Phase == "ready" && b.Lease == nil {
				if marker != nil && (b.Workspace.Archive != nil || b.Workspace.Transfer != nil) {
					return errors.New("initialization repair cannot settle an archived or transferring workspace")
				}
				// A record an older release finished keeps its marker: settle it now.
				b.Workspace.InitializationRepair = nil
				completed = projection(b, id, true)
				return ctx.Err()
			}
			if marker == nil {
				return stale
			}
			if j.Status != "active" || b.Lease == nil || subtle.ConstantTimeCompare([]byte(b.Lease.Token), []byte(token)) != 1 || b.Lease.Holder != "initialization" || b.Lease.StopRequested || b.Lease.Continuation == "" || b.Workspace.Phase != "initializing" && b.Workspace.Phase != "prepared" {
				return errors.New("initialization repair was stopped, completed or superseded")
			}
			owned = workspace.Clone(b)
			authorized = true
			return ctx.Err()
		})
	})
	if err != nil {
		return nil, err
	}
	if completed != nil {
		return completed, nil
	}
	m.Prep.RepairID = id
	if owned.Workspace.Pending == nil {
		if _, err = m.Prep.Prepare(ctx, key, token, "", false); err != nil {
			return nil, err
		}
	}
	l := m.Lifecycle
	l.InitializationRepairID = id
	released := l.Released
	l.Released = func(tx *sql.Tx, b *model.Bench) error {
		j, err := initrepair.Get(tx, b.Workspace.ID, id)
		if err != nil {
			return err
		}
		if j.Status != "active" || j.Digest != b.Workspace.InitializationRepair.Digest || j.OwnerDigest != hashBytes([]byte(token)) {
			return errors.New("initialization repair journal changed before readiness")
		}
		if err = released(tx, b); err != nil {
			return err
		}
		return initrepair.Complete(tx, b.Workspace.ID, id, j.Digest)
	}
	ready, err := l.FinishInitialization(ctx, key, token)
	if err == nil {
		finished = ready
	}
	return nil, err
}
