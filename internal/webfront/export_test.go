package webfront

// SetBeforeSlotLock sets the seam fallback calls between finding a slot and
// locking it, until restore.
func SetBeforeSlotLock(f func(host string)) (restore func()) {
	old := beforeSlotLock
	beforeSlotLock = f
	return func() { beforeSlotLock = old }
}
