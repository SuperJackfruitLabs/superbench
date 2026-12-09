// Package payloadstore describes the host's shared read-only package store for
// Fresh workspaces: its fixed layout, the fetch request the daemon frames for
// the payload helper, and the fixed policy a lockfile must meet before the
// store's own account fetches it. It grants no authority: the helper verifies
// the accounts, the layout and every request itself.
package payloadstore

import (
	"path/filepath"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
)

// Account is the store's system account. It owns the store, fetches into it
// and never runs repository code; no bench can act as it.
const Account = "superbench-cache"

// Dir is the store beneath the data root: its own XFS project.
const Dir = "payload-store"

// ProjectID is the store's fixed quota project, beside store/ (100) and
// mirrors/ (101).
const ProjectID = 102

// State is the account's private directory in the store: fetch records,
// locks and scratch directories. The payload account cannot list it.
const State = ".fetch"

// Manager is a package manager the store fills.
type Manager string

const (
	Pnpm Manager = "pnpm"
	Npm  Manager = "npm"
	Go   Manager = "go"
)

// Managers are the store's managers, in a fixed order.
var Managers = [...]Manager{Pnpm, Npm, Go}

func (m Manager) Valid() bool { return m == Pnpm || m == Npm || m == Go }

// Dir is the manager's directory in the store.
func (m Manager) Dir() string {
	switch m {
	case Pnpm:
		return "pnpm"
	case Npm:
		return "npm"
	case Go:
		return "go-mod"
	}
	return ""
}

// Root is the store beneath a data root, or "" for an invalid root.
func Root(data string) string {
	if !payloadpolicy.Directory(data) {
		return ""
	}
	return filepath.Join(data, Dir)
}

// Path is a manager's directory in the store beneath a data root.
func Path(data string, m Manager) string {
	root := Root(data)
	if root == "" || !m.Valid() {
		return ""
	}
	return filepath.Join(root, m.Dir())
}

// GoProxy is the payload's GOPROXY when the store is present: the store's
// module download cache first, read-only and checked against go.sum, then the
// usual public proxy and direct fetches, which land in the bench's own module
// cache. A module the store does not hold is fetched as without the store.
func GoProxy(data string) string {
	root := Path(data, Go)
	if root == "" {
		return ""
	}
	return "file://" + filepath.Join(root, "cache", "download") + ",https://proxy.golang.org,direct"
}
