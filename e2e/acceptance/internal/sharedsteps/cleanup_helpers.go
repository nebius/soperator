package sharedsteps

import (
	"context"
	"fmt"
	"time"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

// runCleanupPhase runs one best-effort cleanup step under its own deadline,
// even after the scenario context is cancelled, and logs its failure instead of returning it.
func runCleanupPhase(ctx context.Context, logger framework.Logger, name string, timeout time.Duration, phase func(ctx context.Context) error) {
	phaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err := phase(phaseCtx); err != nil {
		logger.Logf("Cleanup: %s: %v", name, err)
	}
}

func runRequiredCleanupPhase(ctx context.Context, logger framework.Logger, name string, timeout time.Duration, phase func(context.Context) error) {
	runCleanupPhase(ctx, logger, name, timeout, func(phaseCtx context.Context) error {
		err := phase(phaseCtx)
		if err != nil {
			framework.RecordWorkerCleanupError(ctx, fmt.Errorf("%s: %w", name, err))
		}
		return err
	})
}

func reportCleanupErrorf(ctx context.Context, logger framework.Logger, format string, args ...any) {
	err := fmt.Errorf(format, args...)
	framework.RecordWorkerCleanupError(ctx, err)
	logger.Logf("Cleanup: %v", err)
}

// Native scopes leave ordinary job draining to finalization after scenario cleanup.
func cancelUnreservedJob(ctx context.Context, runtime framework.Runtime, slurm *framework.SlurmClient, jobID string, timeout time.Duration) {
	if framework.HasWorkerReservation(ctx) || jobID == "" {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := slurm.CancelJob(cleanupCtx, jobID, timeout); err != nil {
		reportCleanupErrorf(ctx, runtime, "cancel job %s: %w", jobID, err)
	}
}
