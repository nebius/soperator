package sharedsteps

import (
	"context"
	"encoding/csv"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

const (
	// infraNodeLossSrunTail keeps the short srun jobs running after the disrupted service returns.
	// After an accounting outage, slurmctld sends the records it queued meanwhile.
	infraNodeLossSrunTail = time.Minute
	// A batch of short srun jobs runs in one exec, so the exec overhead does not dominate:
	// one srun takes about 1.2 seconds from the login node.
	infraNodeLossSrunBatch    = 10
	infraNodeLossSrunSeconds  = 120
	infraNodeLossBatchSeconds = 300
	infraNodeLossSacctTimeout = 5 * time.Minute
	infraNodeLossSacctChunk   = 100

	infraNodeLossSrunKey = "infra_node_loss_srun"
	infraNodeLossJobKey  = "infra_node_loss_job"
)

var infraNodeLossJobIDPattern = regexp.MustCompile(infraNodeLossJobKey + `=(\d+)`)

// srunProducer submits short srun jobs one after another from the login node, like a user running
// `for i in {1..1000}; do srun hostname; done`, until it is stopped. It stops between batches:
// cancelling an exec would leave its remote loop running.
type srunProducer struct {
	stopping chan struct{}
	stopOnce sync.Once
	done     chan struct{}

	mu       sync.Mutex
	attempts []srunAttempt
	err      error
}

type srunAttempt struct {
	Start    time.Time
	End      time.Time
	ExitCode int
	JobID    string
	Output   string
}

// startSrunProducer binds every job to the scenario's worker reservation and holds its submission
// admission until the producer stops.
func startSrunProducer(ctx context.Context, runtime framework.Runtime, jobName string) *srunProducer {
	p := &srunProducer{stopping: make(chan struct{}), done: make(chan struct{})}
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer close(p.done)
		err := framework.WithWorkerReservationJobFlags(ctx, "", func(flags []string) error {
			command := srunBatchCommand(flags, jobName, infraNodeLossSrunBatch)
			for !p.stopRequested() {
				output, runErr := runtime.Jail().Run(ctx, command)
				attempts, parseErr := parseSrunAttempts(output)
				p.mu.Lock()
				p.attempts = append(p.attempts, attempts...)
				p.mu.Unlock()
				if runErr != nil {
					return fmt.Errorf("run a batch of short srun jobs: %w", runErr)
				}
				if parseErr != nil {
					return parseErr
				}
			}
			return nil
		})
		p.mu.Lock()
		p.err = err
		p.mu.Unlock()
	}()
	return p
}

func (p *srunProducer) stopRequested() bool {
	select {
	case <-p.stopping:
		return true
	default:
		return false
	}
}

// stop waits for the running batch to finish. It is idempotent and safe on a nil producer.
func (p *srunProducer) stop() {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() { close(p.stopping) })
	<-p.done
}

// result returns the attempts so far and the error that ended the producer early, if any.
func (p *srunProducer) result() ([]srunAttempt, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.attempts), p.err
}

// srunBatchCommand runs count short srun jobs and prints one line per job, for example:
//
//	infra_node_loss_srun start_ms=1765800000000 end_ms=1765800001200 rc=0 output=infra_node_loss_job=42
func srunBatchCommand(flags []string, jobName string, count int) string {
	srun := framework.ShellJoin(slices.Concat(
		[]string{"env", "-u", "SLURM_JOB_ID", "-u", "SLURM_JOBID", "-u", "SLURM_HET_SIZE",
			"timeout", "-s", "KILL", strconv.Itoa(infraNodeLossSrunSeconds), "srun"},
		flags,
		[]string{"--job-name=" + jobName, "--nodes=1", "--ntasks=1", infraNodeLossJobMemory,
			"--", "bash", "-c", "echo " + infraNodeLossJobKey + "=$SLURM_JOB_ID"},
	)...)
	loop := "for i in $(seq " + strconv.Itoa(count) + "); do " +
		"start=$(date +%s%3N); out=$(" + srun + " 2>&1); rc=$?; end=$(date +%s%3N); " +
		"printf '" + infraNodeLossSrunKey + ` start_ms=%s end_ms=%s rc=%s output=%s\n' "$start" "$end" "$rc" "$(printf '%s' "$out" | tr '\n' ' ')"; ` +
		"done"
	return framework.ShellJoin("timeout", "-s", "KILL", strconv.Itoa(infraNodeLossBatchSeconds), "bash", "-c", loop)
}

func parseSrunAttempts(output string) ([]srunAttempt, error) {
	var attempts []srunAttempt
	for line := range strings.SplitSeq(output, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), infraNodeLossSrunKey+" ")
		if !ok {
			continue
		}
		fields, jobOutput, ok := strings.Cut(rest+" ", " output=")
		if !ok {
			return nil, fmt.Errorf("parse short srun job report %q: output is missing", line)
		}
		values := map[string]string{}
		for field := range strings.FieldsSeq(fields) {
			key, value, _ := strings.Cut(field, "=")
			values[key] = value
		}
		start, startErr := strconv.ParseInt(values["start_ms"], 10, 64)
		end, endErr := strconv.ParseInt(values["end_ms"], 10, 64)
		exitCode, exitErr := strconv.Atoi(values["rc"])
		if startErr != nil || endErr != nil || exitErr != nil {
			return nil, fmt.Errorf("parse short srun job report %q", line)
		}
		attempt := srunAttempt{
			Start: time.UnixMilli(start), End: time.UnixMilli(end), ExitCode: exitCode,
			Output: strings.TrimSpace(jobOutput),
		}
		if match := infraNodeLossJobIDPattern.FindStringSubmatch(jobOutput); match != nil {
			attempt.JobID = match[1]
		}
		attempts = append(attempts, attempt)
	}
	return attempts, nil
}

func failedSrunAttempts(attempts []srunAttempt) []srunAttempt {
	var failed []srunAttempt
	for _, attempt := range attempts {
		if attempt.ExitCode != 0 || attempt.JobID == "" {
			failed = append(failed, attempt)
		}
	}
	return failed
}

func describeSrunAttempt(attempt srunAttempt) string {
	return fmt.Sprintf("started at %s, exit code %d, job %q, output %q",
		attempt.Start.UTC().Format(time.RFC3339), attempt.ExitCode, attempt.JobID, attempt.Output)
}

func srunAttemptsCSV(attempts []srunAttempt) string {
	records := [][]string{{"start", "duration_ms", "exit_code", "job_id", "output"}}
	for _, attempt := range attempts {
		records = append(records, []string{
			attempt.Start.UTC().Format(time.RFC3339Nano), strconv.FormatInt(attempt.End.Sub(attempt.Start).Milliseconds(), 10),
			strconv.Itoa(attempt.ExitCode), attempt.JobID, attempt.Output,
		})
	}
	return formatCSV(records)
}

func formatCSV(records [][]string) string {
	var b strings.Builder
	writer := csv.NewWriter(&b)
	// Writing to a strings.Builder cannot fail.
	_ = writer.WriteAll(records)
	return b.String()
}

// validateSrunAttempts requires every job to succeed and the jobs to cover the whole accounting
// outage: the first one starts before it and the last one after it. It returns how many jobs
// started while accounting was unavailable.
func validateSrunAttempts(attempts []srunAttempt, producerErr error, outage availabilityOutage) (int, error) {
	if producerErr != nil {
		return 0, fmt.Errorf("run short srun jobs: %w", producerErr)
	}
	if len(attempts) == 0 {
		return 0, fmt.Errorf("run short srun jobs: none ran")
	}
	if failed := failedSrunAttempts(attempts); len(failed) > 0 {
		return 0, fmt.Errorf("run short srun jobs: %d of %d failed, the first one %s", len(failed), len(attempts), describeSrunAttempt(failed[0]))
	}
	if outage.Ongoing() {
		return 0, fmt.Errorf("compare short srun jobs with the accounting outage: Slurm accounting is still unavailable")
	}
	first, last := attempts[0], attempts[len(attempts)-1]
	if !first.Start.Before(outage.Start) {
		return 0, fmt.Errorf("compare short srun jobs with the accounting outage: the first one started at %s, not before accounting became unavailable at %s",
			first.Start.UTC().Format(time.RFC3339), outage.Start.UTC().Format(time.RFC3339))
	}
	if !last.Start.After(outage.End) {
		return 0, fmt.Errorf("compare short srun jobs with the accounting outage: the last one started at %s, not after accounting returned at %s",
			last.Start.UTC().Format(time.RFC3339), outage.End.UTC().Format(time.RFC3339))
	}
	var during int
	for _, attempt := range attempts {
		if !attempt.Start.Before(outage.Start) && attempt.Start.Before(outage.End) {
			during++
		}
	}
	if during == 0 {
		return 0, fmt.Errorf("compare short srun jobs with the accounting outage: none started while accounting was unavailable from %s to %s",
			outage.Start.UTC().Format(time.RFC3339), outage.End.UTC().Format(time.RFC3339))
	}
	return during, nil
}

func (s *InfraNodeLoss) everyShortSrunJobSucceeded(ctx context.Context) error {
	probe := s.probes[infraNodeLossAccountingProbe]
	if s.producer == nil || probe == nil {
		return fmt.Errorf("check short srun jobs: they were not started or accounting is not probed")
	}
	outage, ok := longestAvailabilityOutage(availabilityOutages(probe.Samples()), time.Now())
	if !ok {
		return fmt.Errorf("check short srun jobs: Slurm accounting never became unavailable, so no job ran without it")
	}
	if outage.Ongoing() {
		return fmt.Errorf("check short srun jobs: Slurm accounting is still %s", describeAvailabilityOutage(outage, time.Now()))
	}
	if err := s.stopShortSrunJobsAt(ctx, outage.End.Add(infraNodeLossSrunTail), "short srun jobs after accounting returned"); err != nil {
		return err
	}
	attempts, producerErr := s.producer.result()
	during, err := validateSrunAttempts(attempts, producerErr, outage)
	if err != nil {
		return err
	}
	s.runtime.Logf("Infrastructure node loss: all %d short srun jobs succeeded, %d of them started while accounting was unavailable for %s",
		len(attempts), during, outage.Duration(time.Now()).Round(time.Second))
	return nil
}

// stopShortSrunJobsAt keeps the short srun jobs running until stopAt and then stops them.
func (s *InfraNodeLoss) stopShortSrunJobsAt(ctx context.Context, stopAt time.Time, description string) error {
	if err := s.runtime.WaitFor(ctx, description, max(time.Until(stopAt), 0)+time.Minute,
		infraNodeLossProbeInterval, func(context.Context) (bool, error) { return !time.Now().Before(stopAt), nil }); err != nil {
		return err
	}
	s.producer.stop()
	return nil
}

func (s *InfraNodeLoss) shortSrunJobsFailedAtMost(ctx context.Context, minutes int) error {
	d := s.deletion
	if s.producer == nil || d == nil || d.recoveredAt.IsZero() {
		return fmt.Errorf("check short srun jobs: they were not started, or the deleted nodes were not replaced yet")
	}
	if err := s.stopShortSrunJobsAt(ctx, d.recoveredAt.Add(infraNodeLossSrunTail), "short srun jobs after the node group recovered"); err != nil {
		return err
	}
	attempts, producerErr := s.producer.result()
	limit := time.Duration(minutes) * time.Minute
	during, err := validateSrunFailureWindows(attempts, producerErr, d.at, d.recoveredAt, limit)
	if err != nil {
		return err
	}
	s.runtime.Logf("Infrastructure node loss: %d short srun jobs ran, %d of them while the %s nodes were replaced; %d failed, none for longer than %s",
		len(attempts), during, d.component, len(failedSrunAttempts(attempts)), limit)
	return nil
}

// validateSrunFailureWindows requires the jobs to cover the whole node replacement: the first one starts
// before the deletion and the last one after the node group recovered. Failed jobs are allowed only in
// runs no longer than limit, and the last job must succeed. It returns how many jobs started during the
// replacement.
func validateSrunFailureWindows(attempts []srunAttempt, producerErr error, deletedAt, recoveredAt time.Time, limit time.Duration) (int, error) {
	if producerErr != nil {
		return 0, fmt.Errorf("run short srun jobs: %w", producerErr)
	}
	if len(attempts) == 0 {
		return 0, fmt.Errorf("run short srun jobs: none ran")
	}
	first, last := attempts[0], attempts[len(attempts)-1]
	if !first.Start.Before(deletedAt) {
		return 0, fmt.Errorf("compare short srun jobs with the node replacement: the first one started at %s, not before the nodes were deleted at %s",
			first.Start.UTC().Format(time.RFC3339), deletedAt.UTC().Format(time.RFC3339))
	}
	if !last.Start.After(recoveredAt) {
		return 0, fmt.Errorf("compare short srun jobs with the node replacement: the last one started at %s, not after the node group recovered at %s",
			last.Start.UTC().Format(time.RFC3339), recoveredAt.UTC().Format(time.RFC3339))
	}
	if last.ExitCode != 0 || last.JobID == "" {
		return 0, fmt.Errorf("run short srun jobs: the last one, after the node group recovered, failed: %s", describeSrunAttempt(last))
	}
	var during int
	for _, attempt := range attempts {
		if !attempt.Start.Before(deletedAt) && attempt.Start.Before(recoveredAt) {
			during++
		}
	}
	if during == 0 {
		return 0, fmt.Errorf("compare short srun jobs with the node replacement: none started while the nodes were replaced from %s to %s",
			deletedAt.UTC().Format(time.RFC3339), recoveredAt.UTC().Format(time.RFC3339))
	}
	samples := srunAttemptSamples(attempts)
	if outage, ok := longestAvailabilityOutage(availabilityOutages(samples), last.End); ok && outage.Duration(last.End) > limit {
		return 0, fmt.Errorf("run short srun jobs: they failed for %s from %s until %s, %d failed jobs, longer than %s; the first failed job %s",
			outage.Duration(last.End).Round(time.Second), outage.Start.UTC().Format(time.RFC3339), outage.End.UTC().Format(time.RFC3339),
			outage.Failures, limit, outage.FirstErr)
	}
	return during, nil
}

// srunAttemptSamples turns the jobs into availability samples, so runs of failed jobs are measured like outages.
func srunAttemptSamples(attempts []srunAttempt) []availabilitySample {
	var samples []availabilitySample
	for _, attempt := range attempts {
		sample := availabilitySample{Start: attempt.Start, Duration: attempt.End.Sub(attempt.Start)}
		if attempt.ExitCode != 0 || attempt.JobID == "" {
			sample.Err = describeSrunAttempt(attempt)
		}
		samples = append(samples, sample)
	}
	return samples
}

type sacctRecord struct {
	State    string
	ExitCode string
}

func (s *InfraNodeLoss) accountingRecordsEveryShortSrunJob(ctx context.Context) error {
	if s.producer == nil {
		return fmt.Errorf("check accounting records: no short srun jobs were started")
	}
	attempts, _ := s.producer.result()
	var ids []string
	for _, attempt := range attempts {
		ids = append(ids, attempt.JobID)
	}
	var failed []string
	err := s.runtime.WaitFor(ctx, fmt.Sprintf("accounting records of %d short srun jobs", len(ids)), infraNodeLossSacctTimeout, framework.DefaultPollInterval,
		func(waitCtx context.Context) (bool, error) {
			records, err := s.sacctRecords(waitCtx, ids)
			if err != nil {
				return false, err
			}
			var pending []string
			pending, failed = sacctRecordProblems(ids, records)
			if len(pending) > 0 {
				return false, fmt.Errorf("read accounting records: %d of %d jobs have no final record yet, for example %s", len(pending), len(ids), pending[0])
			}
			return true, nil
		})
	if err != nil {
		return err
	}
	if len(failed) > 0 {
		return fmt.Errorf("check accounting records: %d of %d short srun jobs are recorded as unsuccessful: %s", len(failed), len(ids), strings.Join(failed, "; "))
	}
	s.runtime.Logf("Infrastructure node loss: Slurm accounting recorded all %d short srun jobs as completed", len(ids))
	return nil
}

func (s *InfraNodeLoss) sacctRecords(ctx context.Context, ids []string) (map[string]sacctRecord, error) {
	records := map[string]sacctRecord{}
	for chunk := range slices.Chunk(ids, infraNodeLossSacctChunk) {
		output, err := s.runtime.Jail().Run(ctx, framework.ShellJoin(
			"sacct", "-n", "-X", "-P", "-o", "JobIDRaw,State,ExitCode", "-j", strings.Join(chunk, ",")))
		if err != nil {
			return nil, fmt.Errorf("read accounting records: %w", err)
		}
		maps.Copy(records, parseSacctRecords(output))
	}
	return records, nil
}

func parseSacctRecords(output string) map[string]sacctRecord {
	records := map[string]sacctRecord{}
	for line := range strings.SplitSeq(output, "\n") {
		fields := strings.Split(strings.TrimSpace(line), "|")
		if len(fields) != 3 || fields[0] == "" {
			continue
		}
		records[fields[0]] = sacctRecord{State: fields[1], ExitCode: fields[2]}
	}
	return records
}

// sacctRecordProblems splits the jobs into ones without a final record yet and ones that did not complete successfully.
func sacctRecordProblems(ids []string, records map[string]sacctRecord) (pending, failed []string) {
	for _, id := range ids {
		record, ok := records[id]
		state, _, _ := strings.Cut(record.State, " ")
		if !ok || framework.IsJobAliveState(state) {
			pending = append(pending, id)
			continue
		}
		if record.State != "COMPLETED" || record.ExitCode != "0:0" {
			failed = append(failed, fmt.Sprintf("job %s state=%s exit_code=%s", id, record.State, record.ExitCode))
		}
	}
	return pending, failed
}
