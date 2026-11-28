package syncer

import (
	"context"
	"log/slog"
	"time"
)

// pollAcquisition drains available work, then waits for the next poll tick.
func pollAcquisition(ctx context.Context, interval time.Duration, logger *slog.Logger, message, code string, collect func(context.Context) (bool, error)) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		found, err := collect(ctx)
		if found && err == nil {
			continue
		}
		if err != nil && logger != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, message, "error_code", code)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil
}
