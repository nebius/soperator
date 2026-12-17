package sharedsteps

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSrunAttempts(t *testing.T) {
	output := strings.Join([]string{
		"motd line",
		"infra_node_loss_srun start_ms=1765800000000 end_ms=1765800001200 rc=0 output=infra_node_loss_job=42 ",
		"infra_node_loss_srun start_ms=1765800001300 end_ms=1765800001400 rc=1 output=srun: error: Unable to allocate resources ",
		"infra_node_loss_srun start_ms=1765800001500 end_ms=1765800001600 rc=137 output=",
	}, "\n")

	attempts, err := parseSrunAttempts(output)

	require.NoError(t, err)
	require.Len(t, attempts, 3)
	assert.Equal(t, srunAttempt{
		Start: time.UnixMilli(1765800000000), End: time.UnixMilli(1765800001200), ExitCode: 0, JobID: "42", Output: "infra_node_loss_job=42",
	}, attempts[0])
	assert.Equal(t, 1, attempts[1].ExitCode)
	assert.Empty(t, attempts[1].JobID)
	assert.Equal(t, "srun: error: Unable to allocate resources", attempts[1].Output)
	assert.Equal(t, 137, attempts[2].ExitCode)
	assert.Empty(t, attempts[2].Output)
	assert.Len(t, failedSrunAttempts(attempts), 2)

	_, err = parseSrunAttempts("infra_node_loss_srun start_ms=x end_ms=1 rc=0 output=")
	assert.ErrorContains(t, err, "parse short srun job report")
	_, err = parseSrunAttempts("infra_node_loss_srun start_ms=1 end_ms=1 rc=0")
	assert.ErrorContains(t, err, "output is missing")
}

// TestSrunBatchCommandRunsInBash runs the generated batch through bash with fake srun and date
// commands, so quoting mistakes show up before a live run.
func TestSrunBatchCommandRunsInBash(t *testing.T) {
	for _, tool := range []string{"bash", "timeout", "seq", "tr", "env"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not available: %v", tool, err)
		}
	}
	dir := t.TempDir()
	writeExecutable(t, filepath.Join(dir, "date"), "#!/bin/sh\necho 1765800000000\n")
	// The second srun fails before it allocates; the others run the payload with a job ID.
	writeExecutable(t, filepath.Join(dir, "srun"), `#!/bin/sh
if [ -n "$SLURM_JOB_ID" ]; then echo "leaked SLURM_JOB_ID=$SLURM_JOB_ID" >&2; exit 3; fi
n=$(cat "$STATE/count" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" >"$STATE/count"
echo "$@" >>"$STATE/args"
if [ "$n" = 2 ]; then echo "srun: error: boom" >&2; echo "second line" >&2; exit 1; fi
while [ "$1" != "--" ]; do shift; done; shift
SLURM_JOB_ID=$((100+n)) exec "$@"
`)
	command := exec.CommandContext(t.Context(), "bash", "-c", srunBatchCommand([]string{"--reservation=e2e-r1", "--time=2:00:00"}, "infra-node-loss-srun", 3))
	command.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "STATE="+dir, "SLURM_JOB_ID=7")
	output, err := command.CombinedOutput()
	require.NoError(t, err, string(output))

	attempts, err := parseSrunAttempts(string(output))

	require.NoError(t, err)
	require.Len(t, attempts, 3, string(output))
	assert.Equal(t, "101", attempts[0].JobID, "an enclosing SLURM_JOB_ID must not leak into the job")
	assert.Equal(t, 0, attempts[0].ExitCode)
	assert.Equal(t, 1, attempts[1].ExitCode)
	assert.Equal(t, "srun: error: boom second line", attempts[1].Output)
	assert.Equal(t, "103", attempts[2].JobID)
	assert.Equal(t, time.UnixMilli(1765800000000), attempts[2].Start)

	args, err := os.ReadFile(filepath.Join(dir, "args"))
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("--reservation=e2e-r1 --time=2:00:00 --job-name=infra-node-loss-srun --nodes=1 --ntasks=1 --mem=128M -- bash -c echo infra_node_loss_job=$SLURM_JOB_ID\n", 3), string(args))
}

func writeExecutable(t *testing.T, path, content string) {
	require.NoError(t, os.WriteFile(path, []byte(content), 0o755))
}

func TestValidateSrunAttempts(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	outage := availabilityOutage{Start: base.Add(time.Minute), End: base.Add(10 * time.Minute)}
	attempt := func(offset time.Duration, job string, exitCode int) srunAttempt {
		return srunAttempt{Start: base.Add(offset), End: base.Add(offset + time.Second), JobID: job, ExitCode: exitCode}
	}
	covering := []srunAttempt{attempt(30*time.Second, "1", 0), attempt(2*time.Minute, "2", 0), attempt(5*time.Minute, "3", 0), attempt(11*time.Minute, "4", 0)}

	during, err := validateSrunAttempts(covering, nil, outage)
	require.NoError(t, err)
	assert.Equal(t, 2, during)

	for _, test := range []struct {
		name     string
		attempts []srunAttempt
		err      error
		outage   availabilityOutage
		want     string
	}{
		{name: "producer error", attempts: covering, err: errors.New("exec failed"), outage: outage, want: "run short srun jobs: exec failed"},
		{name: "no jobs", outage: outage, want: "run short srun jobs: none ran"},
		{name: "failed job", attempts: append([]srunAttempt{attempt(0, "", 1)}, covering...), outage: outage, want: "run short srun jobs: 1 of 5 failed"},
		{name: "ongoing outage", attempts: covering, outage: availabilityOutage{Start: outage.Start}, want: "still unavailable"},
		{name: "started after the outage began", attempts: covering[1:], outage: outage, want: "not before accounting became unavailable"},
		{name: "stopped before the outage ended", attempts: covering[:3], outage: outage, want: "not after accounting returned"},
		{name: "nothing during the outage", attempts: []srunAttempt{covering[0], covering[3]}, outage: outage, want: "compare short srun jobs with the accounting outage: none started while accounting was unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := validateSrunAttempts(test.attempts, test.err, test.outage)
			require.ErrorContains(t, err, test.want)
		})
	}
}

func TestValidateSrunFailureWindows(t *testing.T) {
	base := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	deletedAt, recoveredAt := base.Add(time.Minute), base.Add(8*time.Minute)
	attempt := func(offset time.Duration, job string, exitCode int) srunAttempt {
		return srunAttempt{Start: base.Add(offset), End: base.Add(offset + time.Second), JobID: job, ExitCode: exitCode}
	}
	// A job every 10 seconds; the ones started from 2m to 2m20s fail, like during a 30-second cluster DNS gap.
	var jobs []srunAttempt
	for offset := 30 * time.Second; offset <= 9*time.Minute; offset += 10 * time.Second {
		if offset >= 2*time.Minute && offset < 2*time.Minute+30*time.Second {
			jobs = append(jobs, attempt(offset, "", 1))
			continue
		}
		jobs = append(jobs, attempt(offset, strconv.Itoa(len(jobs)+1), 0))
	}

	during, err := validateSrunFailureWindows(jobs, nil, deletedAt, recoveredAt, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, 42, during, "jobs started from 1m to 7m50s")

	covering := []srunAttempt{attempt(30*time.Second, "1", 0), attempt(3*time.Minute, "2", 0), attempt(8*time.Minute+30*time.Second, "3", 0)}
	_, err = validateSrunFailureWindows(covering, nil, deletedAt, recoveredAt, 0)
	require.NoError(t, err, "a zero limit accepts jobs that never failed")

	tooLong := []srunAttempt{
		attempt(30*time.Second, "1", 0), attempt(3*time.Minute, "", 1), attempt(3*time.Minute+30*time.Second, "", 1),
		attempt(4*time.Minute, "", 1), attempt(4*time.Minute+30*time.Second, "2", 0), attempt(8*time.Minute+30*time.Second, "3", 0),
	}
	oneFailure := []srunAttempt{covering[0], attempt(2*time.Minute, "", 1), covering[1], covering[2]}
	for _, test := range []struct {
		name     string
		attempts []srunAttempt
		err      error
		limit    time.Duration
		want     string
	}{
		{name: "producer error", attempts: covering, err: errors.New("exec failed"), limit: time.Minute, want: "run short srun jobs: exec failed"},
		{name: "no jobs", limit: time.Minute, want: "run short srun jobs: none ran"},
		{name: "started after the deletion", attempts: covering[1:], limit: time.Minute, want: "not before the nodes were deleted at 2026-12-16T11:01:00Z"},
		{name: "stopped before the recovery", attempts: covering[:2], limit: time.Minute, want: "not after the node group recovered at 2026-12-16T11:08:00Z"},
		{name: "last job failed", attempts: append(slices.Clone(covering), attempt(8*time.Minute+40*time.Second, "", 1)), limit: time.Minute,
			want: "the last one, after the node group recovered, failed: started at 2026-12-16T11:08:40Z, exit code 1"},
		{name: "nothing during the replacement", attempts: []srunAttempt{covering[0], covering[2]}, limit: time.Minute,
			want: "none started while the nodes were replaced from 2026-12-16T11:01:00Z to 2026-12-16T11:08:00Z"},
		{name: "failures longer than the limit", attempts: tooLong, limit: time.Minute,
			want: "they failed for 1m30s from 2026-12-16T11:03:00Z until 2026-12-16T11:04:30Z, 3 failed jobs, longer than 1m0s; the first failed job started at 2026-12-16T11:03:00Z, exit code 1"},
		{name: "zero limit", attempts: oneFailure, limit: 0, want: "1 failed jobs, longer than 0s"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := validateSrunFailureWindows(test.attempts, test.err, deletedAt, recoveredAt, test.limit)
			require.ErrorContains(t, err, test.want)
		})
	}
}

func TestShortSrunJobsFailedAtMostStopsTheJobsAfterTheRecovery(t *testing.T) {
	steps, _ := newInfraNodeLossTest(t)
	require.ErrorContains(t, steps.shortSrunJobsFailedAtMost(t.Context(), 1), "they were not started")

	now := time.Now()
	deletedAt, recoveredAt := now.Add(-10*time.Minute), now.Add(-2*time.Minute)
	producer := &srunProducer{stopping: make(chan struct{}), done: make(chan struct{}), attempts: []srunAttempt{
		{Start: deletedAt.Add(-time.Minute), End: deletedAt.Add(-59 * time.Second), JobID: "1"},
		{Start: deletedAt.Add(time.Minute), End: deletedAt.Add(61 * time.Second), JobID: "2"},
		{Start: recoveredAt.Add(time.Minute), End: recoveredAt.Add(61 * time.Second), JobID: "3"},
	}}
	close(producer.done)
	steps.producer = producer
	steps.deletion = &infraNodeDeletion{component: infraSystem, at: deletedAt}
	require.ErrorContains(t, steps.shortSrunJobsFailedAtMost(t.Context(), 1), "the deleted nodes were not replaced yet")
	assert.False(t, producer.stopRequested(), "the jobs keep running until the node group recovers")

	steps.deletion.recoveredAt = recoveredAt

	require.NoError(t, steps.shortSrunJobsFailedAtMost(t.Context(), 1))
	assert.True(t, producer.stopRequested())
}

func TestSacctRecordProblems(t *testing.T) {
	records := parseSacctRecords(strings.Join([]string{
		"1|COMPLETED|0:0",
		"2|RUNNING|0:0",
		"3|CANCELLED by 0|0:9",
		"4|COMPLETED|1:0",
		"",
		"garbage",
	}, "\n"))

	pending, failed := sacctRecordProblems([]string{"1", "2", "3", "4", "5"}, records)

	assert.Equal(t, []string{"2", "5"}, pending, "a running job and a job without a record are not final yet")
	assert.Equal(t, []string{"job 3 state=CANCELLED by 0 exit_code=0:9", "job 4 state=COMPLETED exit_code=1:0"}, failed)
}

func TestSrunProducerStopIsSafeWithoutAProducer(t *testing.T) {
	var producer *srunProducer
	assert.NotPanics(t, producer.stop)
}
