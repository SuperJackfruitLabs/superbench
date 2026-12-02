package remoteaccess

import "time"

// WithLimitClock sets the public source table's clock before Serve, so a
// fixture can lift a block without waiting the real window. Tests only:
// never a flag or an environment variable.
func (a *Access) WithLimitClock(now func() time.Time) { a.limitNow = now }
