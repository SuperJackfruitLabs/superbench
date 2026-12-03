//go:build !linux

package remotehost

import "errors"

// Sessions use Linux mount namespaces; elsewhere remote access never starts.
func probeMountSetattr() error { return errors.New("remote sessions need Linux") }
