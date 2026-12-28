package sharedsteps

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nebius/soperator/e2e/acceptance/framework"
	"github.com/nebius/soperator/e2e/acceptance/internal/versionfilter"
)

const containerLifecycleCommand = "echo ready; sleep 3600"

type workloadImages struct {
	docker       string
	enroot       string
	memoryEnroot string
	gpuEnroot    string
}

func newWorkloadImages(neubuntuTag, trainingDiagTag string) workloadImages {
	ubuntu := "ml-containers/neubuntu:" + neubuntuTag
	return workloadImages{
		docker:       "cr.nebius.cloud/" + ubuntu,
		enroot:       "docker://cr.nebius.cloud#" + ubuntu,
		memoryEnroot: "docker://cr.nebius.cloud#" + ubuntu,
		gpuEnroot:    "docker://cr.nebius.cloud#ml-containers/training_diag:" + trainingDiagTag,
	}
}

var (
	nobleCUDA134WorkloadImages = newWorkloadImages("noble-20261217100820", "13.4.3-ubuntu24.04-20261217145711")
	nobleWorkloadImages        = nobleCUDA134WorkloadImages
	resoluteWorkloadImages     = newWorkloadImages("resolute-20261204091019", "13.5.0-ubuntu26.04-20261202110354")
)

type PlatformVersions struct {
	Ubuntu string
	CUDA   string
}

func ResolvePlatformVersions(soperatorVersion, requestedUbuntu string) (PlatformVersions, error) {
	version, err := versionfilter.ParseBaseVersion(soperatorVersion)
	if err != nil {
		return PlatformVersions{}, fmt.Errorf("resolve E2E platform versions: %w", err)
	}
	requestedUbuntu = strings.TrimSpace(requestedUbuntu)
	if requestedUbuntu != "" && requestedUbuntu != "24.04" && requestedUbuntu != "26.04" {
		return PlatformVersions{}, fmt.Errorf("resolve E2E platform versions: unsupported Ubuntu version %q", requestedUbuntu)
	}
	if requestedUbuntu == "26.04" {
		if version.Major() < 6 {
			return PlatformVersions{}, fmt.Errorf("resolve E2E platform versions: Ubuntu 26.04 requires Soperator 6.0.0 or newer")
		}
		return PlatformVersions{Ubuntu: "26.04", CUDA: "13.5.0"}, nil
	}
	return PlatformVersions{Ubuntu: "24.04", CUDA: "13.4.3"}, nil
}

type workloadImagesKey struct{}

// WithWorkloadImages selects the workload images shared by all scenarios in a run.
func WithWorkloadImages(ctx context.Context, platform PlatformVersions) (context.Context, error) {
	var images workloadImages
	switch platform {
	case PlatformVersions{Ubuntu: "24.04", CUDA: "13.4.3"}:
		images = nobleCUDA134WorkloadImages
	case PlatformVersions{Ubuntu: "26.04", CUDA: "13.5.0"}:
		images = resoluteWorkloadImages
	default:
		return ctx, fmt.Errorf("select E2E workload images: unsupported Ubuntu %q and CUDA %q", platform.Ubuntu, platform.CUDA)
	}
	return context.WithValue(ctx, workloadImagesKey{}, images), nil
}

func imagesForRun(ctx context.Context) workloadImages {
	if images, ok := ctx.Value(workloadImagesKey{}).(workloadImages); ok {
		return images
	}
	return nobleCUDA134WorkloadImages
}

const enrootImageSetupMemory = int64(4 * 1024 * 1024 * 1024)

// Return the job even on error so the scenario can cancel an unfinished import.
func prepareEnrootImage(ctx context.Context, runtime framework.Runtime, slurm *framework.SlurmClient,
	worker framework.WorkerInfo, image, jobName, runAsUser string) (framework.SbatchJob, error) {
	const timeout = 10 * time.Minute
	if worker.SlurmNode.RealMemoryMiB < uint64(enrootImageSetupMemory/(1024*1024)) {
		return framework.SbatchJob{}, fmt.Errorf("require 4GiB for Enroot image preparation on worker %s", worker.Name)
	}
	job, err := slurm.SubmitBatch(ctx, framework.SbatchOptions{
		JobName: jobName, Nodes: 1, Nodelist: []string{worker.Name}, TasksPerNode: 1,
		Args: []string{"--cpus-per-task=2", "--mem=4G", "--no-requeue"}, TimeLimit: timeout, RunAsUser: runAsUser,
		Wrap: "ENROOT_MAX_PROCESSORS=2 srun --nodes=1 --ntasks=1 --container-image=" + framework.ShellQuote(image) + " python3 --version",
	})
	if err != nil {
		return job, framework.AnnotateWithJobLog(ctx, runtime, slurm, job, err)
	}
	return job, framework.WaitForJobSucceeded(ctx, runtime, slurm, job, timeout)
}

func assertJobStdoutReportsVisibleGPUs(ctx context.Context, exec framework.Exec, job framework.SbatchJob) error {
	stdout, err := readJobFile(ctx, exec, job.StdoutPath)
	if err != nil {
		return err
	}
	return assertGPUListing(stdout, fmt.Sprintf("job stdout %s", job.StdoutPath))
}

func assertGPUListing(output, source string) error {
	if strings.Contains(output, "GPU ") {
		return nil
	}
	return fmt.Errorf("expected nvidia-smi GPU listing in %s, got output:\n%s", source, strings.TrimSpace(output))
}

func runDockerContainerAction(ctx context.Context, runtime framework.Runtime, worker framework.WorkerInfo, action, name string) error {
	output, err := runtime.Worker(worker).Run(ctx, "sudo docker "+action+" "+framework.ShellQuote(name))
	if err != nil && !strings.Contains(output+err.Error(), "No such container") {
		return err
	}
	return nil
}
