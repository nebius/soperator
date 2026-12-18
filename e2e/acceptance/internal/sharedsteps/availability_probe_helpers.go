package sharedsteps

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// availabilityProbe runs a check in the background on a fixed interval and keeps every result,
// so a step can measure how long a service was unavailable while the cluster recovered.
type availabilityProbe struct {
	name     string
	interval time.Duration
	timeout  time.Duration
	check    func(context.Context) error

	cancel context.CancelFunc
	done   chan struct{}

	mu      sync.Mutex
	samples []availabilitySample
}

type availabilitySample struct {
	Start    time.Time
	Duration time.Duration
	// Err is empty for a successful attempt.
	Err string
}

func (s availabilitySample) OK() bool {
	return s.Err == ""
}

// availabilityOutage is a run of failed attempts. It starts with the first failed attempt and ends
// with the next successful one, so it underestimates the real outage by at most one interval.
type availabilityOutage struct {
	Start    time.Time
	End      time.Time // zero while the outage lasts
	Failures int
	FirstErr string
}

func (o availabilityOutage) Ongoing() bool {
	return o.End.IsZero()
}

func (o availabilityOutage) Duration(now time.Time) time.Duration {
	if o.Ongoing() {
		return now.Sub(o.Start)
	}
	return o.End.Sub(o.Start)
}

// startAvailabilityProbe starts the check right away. Each attempt gets its own timeout; the probe
// keeps the context values but not its cancellation, and runs until stop.
func startAvailabilityProbe(ctx context.Context, name string, interval, timeout time.Duration, check func(context.Context) error) *availabilityProbe {
	probeCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	probe := &availabilityProbe{
		name:     name,
		interval: interval,
		timeout:  timeout,
		check:    check,
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	go probe.run(probeCtx)
	return probe
}

func (p *availabilityProbe) run(ctx context.Context) {
	defer close(p.done)
	for {
		start := time.Now()
		attemptCtx, cancel := context.WithTimeout(ctx, p.timeout)
		err := p.check(attemptCtx)
		cancel()
		if ctx.Err() != nil {
			// stop interrupted the attempt, so its result says nothing about the service.
			return
		}
		sample := availabilitySample{Start: start, Duration: time.Since(start)}
		if err != nil {
			sample.Err = singleLine(err.Error())
		}
		p.mu.Lock()
		p.samples = append(p.samples, sample)
		p.mu.Unlock()

		select {
		case <-ctx.Done():
			return
		case <-time.After(max(p.interval-time.Since(start), 0)):
		}
	}
}

// stop is idempotent and safe on a nil probe.
func (p *availabilityProbe) stop() {
	if p == nil {
		return
	}
	p.cancel()
	<-p.done
}

func (p *availabilityProbe) Samples() []availabilitySample {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]availabilitySample(nil), p.samples...)
}

func availabilityOutages(samples []availabilitySample) []availabilityOutage {
	var outages []availabilityOutage
	var current *availabilityOutage
	for _, sample := range samples {
		if sample.OK() {
			if current != nil {
				current.End = sample.Start
				outages = append(outages, *current)
				current = nil
			}
			continue
		}
		if current == nil {
			current = &availabilityOutage{Start: sample.Start, FirstErr: sample.Err}
		}
		current.Failures++
	}
	if current != nil {
		outages = append(outages, *current)
	}
	return outages
}

func longestAvailabilityOutage(outages []availabilityOutage, now time.Time) (availabilityOutage, bool) {
	var longest availabilityOutage
	var found bool
	for _, outage := range outages {
		if !found || outage.Duration(now) > longest.Duration(now) {
			longest, found = outage, true
		}
	}
	return longest, found
}

// firstSuccessSince returns the first successful attempt that started at or after since, so an
// attempt that was already running against the old Pod does not count.
func firstSuccessSince(samples []availabilitySample, since time.Time) (availabilitySample, bool) {
	for _, sample := range samples {
		if sample.OK() && !sample.Start.Before(since) {
			return sample, true
		}
	}
	return availabilitySample{}, false
}

func describeAvailabilityOutage(outage availabilityOutage, now time.Time) string {
	end := "still failing"
	if !outage.Ongoing() {
		end = "until " + outage.End.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s for %s from %s %s, %d failed attempts, first error: %s",
		"unavailable", outage.Duration(now).Round(time.Second), outage.Start.UTC().Format(time.RFC3339), end, outage.Failures, outage.FirstErr)
}

func availabilitySamplesCSV(samples []availabilitySample) string {
	records := [][]string{{"start", "duration_ms", "ok", "error"}}
	for _, sample := range samples {
		records = append(records, []string{
			sample.Start.UTC().Format(time.RFC3339Nano), strconv.FormatInt(sample.Duration.Milliseconds(), 10),
			strconv.FormatBool(sample.OK()), sample.Err,
		})
	}
	return formatCSV(records)
}

func singleLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
