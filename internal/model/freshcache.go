package model

import "errors"

// ErrFreshCache refuses setup a Fresh workspace cannot carry: lockfile-driven
// setup or an explicit [caches] setting. The payload account has no route to
// the daemon's shared stores, so the message names what the repository writes
// instead, with the key names of .bench/config.toml. It is a fixed string, safe
// to return as an API message (at most 256 bytes).
var ErrFreshCache = errors.New("fresh workspace setup has no payload cache transport: remove [caches] from .bench/config.toml and write explicit [setup] hooks (once, each) that install dependencies")
