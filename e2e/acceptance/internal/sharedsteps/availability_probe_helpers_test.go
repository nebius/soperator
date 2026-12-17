package sharedsteps

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func availabilityTestSamples(base time.Time, results ...string) []availabilitySample {
	var samples []availabilitySample
	for i, result := range results {
		sample := availabilitySample{Start: base.Add(time.Duration(i) * 10 * time.Second), Duration: time.Second}
		if result != "ok" {
			sample.Err = result
		}
		samples = append(samples, sample)
	}
	return samples
}

func TestAvailabilityOutagesRunFromFirstFailureToNextSuccess(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	samples := availabilityTestSamples(base, "ok", "down", "still down", "ok", "ok", "down again")

	outages := availabilityOutages(samples)

	require.Len(t, outages, 2)
	assert.Equal(t, availabilityOutage{Start: base.Add(10 * time.Second), End: base.Add(30 * time.Second), Failures: 2, FirstErr: "down"}, outages[0])
	assert.Equal(t, 20*time.Second, outages[0].Duration(base.Add(time.Hour)))
	assert.True(t, outages[1].Ongoing())
	assert.Equal(t, 15*time.Second, outages[1].Duration(base.Add(65*time.Second)), "an ongoing outage lasts until now")

	longest, ok := longestAvailabilityOutage(outages, base.Add(55*time.Second))
	require.True(t, ok)
	assert.Equal(t, outages[0], longest)
	longest, ok = longestAvailabilityOutage(outages, base.Add(85*time.Second))
	require.True(t, ok)
	assert.Equal(t, outages[1], longest, "the ongoing outage grows past the finished one")

	_, ok = longestAvailabilityOutage(availabilityOutages(availabilityTestSamples(base, "ok", "ok")), base)
	assert.False(t, ok)
}

func TestFirstSuccessSinceIgnoresAttemptsStartedEarlier(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	samples := availabilityTestSamples(base, "ok", "down", "ok")

	_, ok := firstSuccessSince(samples, base.Add(21*time.Second))
	assert.False(t, ok, "both successes started before since")

	sample, ok := firstSuccessSince(samples, base.Add(time.Second))
	require.True(t, ok)
	assert.Equal(t, base.Add(20*time.Second), sample.Start, "the success at 0s may have reached the old Pod")

	sample, ok = firstSuccessSince(samples, base.Add(5*time.Second))
	require.True(t, ok)
	assert.Equal(t, base.Add(20*time.Second), sample.Start)

	sample, ok = firstSuccessSince(samples, base.Add(20*time.Second))
	require.True(t, ok, "an attempt starting exactly at since counts")
	assert.Equal(t, base.Add(20*time.Second), sample.Start)
}

func TestCheckOutageLimit(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	samples := availabilityTestSamples(base, "ok", "down")

	assert.NoError(t, checkOutageLimit("controller", samples, 0, base.Add(time.Hour)), "no limit")
	assert.NoError(t, checkOutageLimit("controller", samples, time.Minute, base.Add(70*time.Second)))
	err := checkOutageLimit("controller", samples, time.Minute, base.Add(71*time.Second))
	require.Error(t, err, "an ongoing outage fails as soon as it exceeds the limit")
	assert.ErrorContains(t, err, "check the controller outage: unavailable for 1m1s")
	assert.ErrorContains(t, err, "first error: down")
}

func TestCheckLongestOutageAcceptsNoFailureWithAZeroLimit(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	assert.NoError(t, checkLongestOutage("controller", availabilityTestSamples(base, "ok", "ok"), 0, base.Add(time.Hour)))
	require.ErrorContains(t, checkLongestOutage("controller", availabilityTestSamples(base, "ok", "down", "ok"), 0, base.Add(time.Hour)),
		"check the controller outage: unavailable for 10s")
	assert.NoError(t, checkLongestOutage("controller", availabilityTestSamples(base, "ok", "down", "ok"), 10*time.Second, base.Add(time.Hour)))
}

func TestAvailabilityProbeRecordsAttemptsUntilStopped(t *testing.T) {
	var calls atomic.Int32
	probe := startAvailabilityProbe(t.Context(), "test", time.Millisecond, time.Second, func(context.Context) error {
		if calls.Add(1)%2 == 0 {
			return errors.New("multi\nline   error")
		}
		return nil
	})
	require.Eventually(t, func() bool { return len(probe.Samples()) >= 4 }, 5*time.Second, time.Millisecond)
	probe.stop()
	probe.stop()

	samples := probe.Samples()
	assert.Len(t, probe.Samples(), len(samples), "no attempt is recorded after stop")
	assert.True(t, samples[0].OK())
	assert.Equal(t, "multi line error", samples[1].Err)
	for i := 1; i < len(samples); i++ {
		assert.False(t, samples[i].Start.Before(samples[i-1].Start))
	}
}

func TestAvailabilityProbeDiscardsTheAttemptInterruptedByStop(t *testing.T) {
	started := make(chan struct{})
	probe := startAvailabilityProbe(t.Context(), "test", time.Millisecond, time.Hour, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	probe.stop()
	assert.Empty(t, probe.Samples(), "an attempt cancelled by stop says nothing about the service")
}

func TestAvailabilityProbeOutlivesTheStartingContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	probe := startAvailabilityProbe(ctx, "test", time.Millisecond, time.Second, func(context.Context) error { return nil })
	cancel()
	require.Eventually(t, func() bool { return len(probe.Samples()) >= 2 }, 5*time.Second, time.Millisecond)
	probe.stop()
}

func TestAvailabilitySamplesCSV(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	csv := availabilitySamplesCSV(availabilityTestSamples(base, "ok", `refused "quoted"`))
	assert.Equal(t, "start,duration_ms,ok,error\n"+
		"2026-12-15T12:00:00Z,1000,true,\n"+
		`2026-12-15T12:00:10Z,1000,false,"refused ""quoted"""`+"\n", csv)
}
