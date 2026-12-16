package shell

import "time"

// InstanceGuard enforces a single CircleFlix process per user session.
// Acquire(wait) blocks up to wait for a starting/stopping holder to
// release the guard; wait <= 0 means try once. Release is idempotent.
type InstanceGuard interface {
	Acquire(wait time.Duration) (bool, error)
	Release()
}
