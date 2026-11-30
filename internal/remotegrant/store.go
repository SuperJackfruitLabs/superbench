package remotegrant

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
)

// MaxGrantRows bounds remote_grants. Insert prunes the oldest removed or
// expired rows past it; an active grant is never pruned.
const MaxGrantRows = 10000

// Reader is a *sql.DB or *sql.Tx.
type Reader interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

const columns = `id,principal,scope,mode,created_by,created_at,expires_at,removed_at`

// stamp writes t as RFC 3339 UTC to whole seconds; zero is "".
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parse(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, s)
}

func second(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC().Truncate(time.Second)
}

func nonce() (string, error) {
	v := make([]byte, 16)
	if _, err := rand.Read(v); err != nil {
		return "", err
	}
	return hex.EncodeToString(v), nil
}

// Insert adds g at now. On an active row with the same principal, scope, mode
// and creator it returns that row with ExpiresAt moved to the later of the two,
// where zero (never) is latest. Otherwise it writes a new row with a fresh ID.
func Insert(tx *sql.Tx, g Grant, now time.Time) (Grant, error) {
	now = second(now)
	g.ExpiresAt = second(g.ExpiresAt)
	if _, err := ParseScope(g.Scope); err != nil || !benchlabels.ValidPrincipal(g.Principal) ||
		g.Mode != ModeRead && g.Mode != ModeWrite || !validCreator(g.CreatedBy) ||
		!g.ExpiresAt.IsZero() && !now.Before(g.ExpiresAt) {
		return Grant{}, ErrGrant
	}
	same, err := query(tx, `SELECT `+columns+` FROM remote_grants WHERE removed_at='' AND principal=? AND scope=? AND mode=? AND created_by=? ORDER BY rowid`,
		g.Principal, g.Scope, g.Mode, g.CreatedBy)
	if err != nil {
		return Grant{}, err
	}
	for _, old := range same {
		if !old.Active(now) {
			continue
		}
		if !old.ExpiresAt.IsZero() && (g.ExpiresAt.IsZero() || g.ExpiresAt.After(old.ExpiresAt)) {
			old.ExpiresAt = g.ExpiresAt
			if _, err := tx.Exec(`UPDATE remote_grants SET expires_at=? WHERE id=?`, stamp(old.ExpiresAt), old.ID); err != nil {
				return Grant{}, err
			}
		}
		return old, nil
	}
	if g.ID, err = nonce(); err != nil {
		return Grant{}, err
	}
	g.CreatedAt, g.RemovedAt = now, time.Time{}
	if _, err = tx.Exec(`INSERT INTO remote_grants(`+columns+`) VALUES (?,?,?,?,?,?,?,'')`,
		g.ID, g.Principal, g.Scope, g.Mode, g.CreatedBy, stamp(g.CreatedAt), stamp(g.ExpiresAt)); err != nil {
		return Grant{}, err
	}
	// RFC 3339 UTC whole seconds sort as text, so expires_at<=now compares times.
	_, err = tx.Exec(`DELETE FROM remote_grants WHERE rowid IN (SELECT rowid FROM remote_grants WHERE removed_at!='' OR (expires_at!='' AND expires_at<=?) ORDER BY rowid LIMIT max(0,(SELECT count(*) FROM remote_grants)-?))`,
		stamp(now), MaxGrantRows)
	return g, err
}

// Remove marks grant id removed at now. An unknown or already removed grant is
// ErrNotFound.
func Remove(tx *sql.Tx, id string, now time.Time) (Grant, error) {
	got, err := query(tx, `SELECT `+columns+` FROM remote_grants WHERE id=? AND removed_at=''`, id)
	if err != nil {
		return Grant{}, err
	}
	if len(got) != 1 {
		return Grant{}, ErrNotFound
	}
	g := got[0]
	g.RemovedAt = second(now)
	_, err = tx.Exec(`UPDATE remote_grants SET removed_at=? WHERE id=?`, stamp(g.RemovedAt), id)
	return g, err
}

// LoadActive returns the grants neither removed nor expired at now, oldest first.
func LoadActive(r Reader, now time.Time) ([]Grant, error) {
	all, err := query(r, `SELECT `+columns+` FROM remote_grants WHERE removed_at='' ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	out := []Grant{}
	for _, g := range all {
		if g.Active(now) {
			out = append(out, g)
		}
	}
	return out, nil
}

// Recent returns up to limit grants, active and removed, newest first.
func Recent(r Reader, limit int) ([]Grant, error) {
	return query(r, `SELECT `+columns+` FROM remote_grants ORDER BY rowid DESC LIMIT ?`, max(1, min(limit, MaxGrantRows)))
}

func query(r Reader, q string, args ...any) ([]Grant, error) {
	rows, err := r.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		var created, expires, removed string
		if err := rows.Scan(&g.ID, &g.Principal, &g.Scope, &g.Mode, &g.CreatedBy, &created, &expires, &removed); err != nil {
			return nil, err
		}
		var e1, e2, e3 error
		g.CreatedAt, e1 = parse(created)
		g.ExpiresAt, e2 = parse(expires)
		g.RemovedAt, e3 = parse(removed)
		if err := errors.Join(e1, e2, e3); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
