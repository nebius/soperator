package framework

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLoginMutationWaitsForReadersAndTheirCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := WithLoginCoordination(t.Context())
		first := WithScenarioLoginAccess(root)
		second := WithScenarioLoginAccess(root)
		writer, cancel := context.WithCancel(WithScenarioLoginAccess(root))
		defer cancel()
		require.NoError(t, AcquireLoginRead(first))
		require.NoError(t, AcquireLoginRead(second))
		acquired := make(chan error, 1)
		go func() { acquired <- AcquireLoginMutation(writer) }()
		synctest.Wait()
		FinishLoginAccess(first)
		time.Sleep(40 * time.Millisecond)
		require.Empty(t, acquired)
		FinishLoginAccess(second)
		require.NoError(t, <-acquired)
		// A mutation's own product probes may read without upgrading/reacquiring.
		require.NoError(t, AcquireLoginRead(writer))
		cancel()
		reader := WithScenarioLoginAccess(root)
		go func() { acquired <- AcquireLoginRead(reader) }()
		synctest.Wait()
		require.Empty(t, acquired)
		FinishLoginAccess(context.WithoutCancel(writer))
		FinishLoginAccess(writer)
		require.NoError(t, <-acquired)
		FinishLoginAccess(reader)
	})
}

func TestLoginAccessCancellationDoesNotLeakALock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := WithLoginCoordination(t.Context())
		writer := WithScenarioLoginAccess(root)
		require.NoError(t, AcquireLoginMutation(writer))
		reader, cancel := context.WithCancel(WithScenarioLoginAccess(root))
		result := make(chan error, 1)
		go func() { result <- AcquireLoginRead(reader) }()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-result, context.Canceled)
		FinishLoginAccess(writer)
		reader = WithScenarioLoginAccess(root)
		require.NoError(t, AcquireLoginRead(reader))
		require.ErrorContains(t, AcquireLoginMutation(reader), "before the login baseline")
		FinishLoginAccess(reader)
	})
}

func TestLoginCommandReleasesReadAccessBeforeTheNextStep(t *testing.T) {
	ctx := WithScenarioLoginAccess(WithLoginCoordination(t.Context()))
	scope := GuardLoginCommands(NewCommandScope(func(context.Context, string) (string, error) { return "", nil }))
	_, err := scope.Run(ctx, "prepare artifacts")
	require.NoError(t, err)
	require.NoError(t, AcquireLoginMutation(ctx))
	defer FinishLoginAccess(ctx)
	_, err = scope.Run(ctx, "mutation-owned command")
	require.NoError(t, err)
}

func TestLoginMutationWaitsForForegroundFallbackCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := WithLoginCoordination(t.Context())
		started, stop := make(chan struct{}), make(chan struct{})
		result := make(chan error, 1)
		scope := GuardLoginCommands(NewCommandScope(func(context.Context, string) (string, error) {
			close(started)
			<-stop
			return "", nil
		}))
		go func() { _, err := scope.Run(WithScenarioLoginAccess(root), "srun"); result <- err }()
		<-started
		writer := WithScenarioLoginAccess(root)
		acquired := make(chan error, 1)
		go func() { acquired <- AcquireLoginMutation(writer) }()
		synctest.Wait()
		require.Empty(t, acquired)
		close(stop)
		require.NoError(t, <-result)
		require.NoError(t, <-acquired)
		FinishLoginAccess(writer)
	})
}
