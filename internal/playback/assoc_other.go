//go:build !windows

package playback

import (
	"context"
	"time"
)

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// defaultWindowsAssociation is a no-op off Windows.
func defaultWindowsAssociation() (*string, *string) {
	return nil, nil
}
