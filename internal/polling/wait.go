// Package polling provides cancellable waits between worker iterations.
package polling

import (
	"context"
	"time"
)

// Delay waits for the interval to elapse or the context to end.
func Delay(ctx context.Context, interval time.Duration) error {
	return Wait(ctx, interval, nil)
}

// Wait also resumes when the supplied wake channel is signaled.
func Wait(ctx context.Context, interval time.Duration, wake <-chan struct{}) error {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	case <-wake:
	}
	return nil
}
