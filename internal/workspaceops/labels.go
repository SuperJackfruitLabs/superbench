package workspaceops

import (
	"database/sql"
	"errors"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/workspace"
)

// recordLabels records labels on the replayed record b, which has none. The
// first write that carries labels wins: a record that gained labels meanwhile
// keeps them. It returns the record as stored.
func (m Manager) recordLabels(b *model.Bench, labels map[string]string, uid uint32) (*model.Bench, error) {
	repair, err := m.Store.WorkspaceRepair()
	if err != nil {
		return nil, err
	}
	key, id := b.Key, b.Workspace.CreationID
	var out *model.Bench
	err = repair.Prep.Gate(key, func() error {
		return repair.Prep.Update(func(rows benchstate.Database, _ *sql.Tx) error {
			row := rows[key]
			if row == nil || row.Workspace == nil || row.Workspace.CreationID != id {
				return ErrConflict
			}
			if row.Workspace.Labels == nil {
				row.Workspace.Labels, row.Workspace.LabelsBy = labels, uid
			}
			out = workspace.Clone(row)
			return nil
		})
	})
	if err != nil {
		return nil, errors.Join(err)
	}
	return out, nil
}
