package sharedsteps

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

type PackageInstallation struct {
	runtime          framework.Runtime
	selector         *framework.WorkerSelector
	packageWorker    framework.WorkerInfo
	originalPackages map[string]bool
	installedPackage string
}

func NewPackageInstallation(runtime framework.Runtime, selector *framework.WorkerSelector) *PackageInstallation {
	return &PackageInstallation{runtime: runtime, selector: selector}
}

func (s *PackageInstallation) RegisterSteps(sc *godog.ScenarioContext) {
	sc.Step(`^the NVIDIA driver is working on a worker node$`, s.theNVIDIADriverIsWorkingOnAWorkerNode)
	sc.Step(`^the NVIDIA driver is still working on the worker node$`, s.theNVIDIADriverIsStillWorkingOnTheWorkerNode)
	sc.Step(`^package "([^"]+)" is not installed on the worker node$`, s.packageIsNotInstalled)
	sc.Step(`^package "([^"]+)" is installed on the worker node$`, s.installPackage)
	sc.Step(`^package "([^"]+)" is uninstalled from the worker node$`, s.uninstallPackage)
	sc.Step(`^command "([^"]+)" succeeds on the worker node$`, s.commandSucceeds)
}

func (s *PackageInstallation) CleanupAndReset(ctx context.Context) {
	if s.installedPackage != "" {
		cleanupCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		if err := s.uninstallPackage(cleanupCtx, s.installedPackage); err != nil {
			s.runtime.Logf("Cleanup package installation on %s: %v", s.packageWorker.Name, err)
		}
	}
	s.packageWorker = framework.WorkerInfo{}
	s.originalPackages = nil
	s.installedPackage = ""
}

func (s *PackageInstallation) packages() jailPackages {
	return jailPackages{scope: s.runtime.Worker(s.packageWorker), logger: s.runtime, node: s.packageWorker.Name}
}

func (s *PackageInstallation) theNVIDIADriverIsWorkingOnAWorkerNode(ctx context.Context) error {
	workers, err := s.selector.PickGPUWorkers(ctx, 1)
	if err != nil {
		return framework.SkipIfInsufficientWorkers(s.runtime, err)
	}
	s.packageWorker = workers[0]

	if _, err := s.runtime.Worker(s.packageWorker).RunWithDefaultRetry(ctx, "nvidia-smi >/dev/null"); err != nil {
		s.packages().logFailureDiagnostics(ctx)
		return fmt.Errorf("verify nvidia-smi before install: %w", err)
	}
	return nil
}

func (s *PackageInstallation) theNVIDIADriverIsStillWorkingOnTheWorkerNode(ctx context.Context) error {
	if _, err := s.runtime.Worker(s.packageWorker).RunWithDefaultRetry(ctx, "nvidia-smi >/dev/null"); err != nil {
		s.packages().logFailureDiagnostics(ctx)
		return fmt.Errorf("verify nvidia-smi on worker %s: %w", s.packageWorker.Name, err)
	}
	return nil
}

func (s *PackageInstallation) packageIsNotInstalled(ctx context.Context, name string) error {
	if !debianPackageName.MatchString(name) {
		return fmt.Errorf("validate Debian package name %q", name)
	}
	packages, err := s.packages().inventory(ctx)
	if err != nil {
		return err
	}
	for installed := range packages {
		if installed == name || strings.HasPrefix(installed, name+":") {
			return fmt.Errorf("expected package %s absent on worker %s, found %s", name, s.packageWorker.Name, installed)
		}
	}
	return nil
}

func (s *PackageInstallation) installPackage(ctx context.Context, name string) error {
	if s.installedPackage != "" {
		return fmt.Errorf("install %s: package %s already tracked for cleanup", name, s.installedPackage)
	}
	if !debianPackageName.MatchString(name) {
		return fmt.Errorf("validate Debian package name %q", name)
	}
	packages, err := s.packages().inventory(ctx)
	if err != nil {
		return err
	}
	for installed := range packages {
		if installed == name || strings.HasPrefix(installed, name+":") {
			return s.packages().install(ctx, name)
		}
	}
	// Capture the baseline before APT runs, including when installation only partially succeeds.
	s.originalPackages = packages
	s.installedPackage = name
	return s.packages().install(ctx, name)
}

func (s *PackageInstallation) uninstallPackage(ctx context.Context, name string) error {
	if name != s.installedPackage || s.originalPackages == nil {
		return fmt.Errorf("uninstall %s: no matching package installation baseline", name)
	}
	// Remove only packages introduced by this installation.
	if err := s.packages().removeAddedSince(ctx, s.originalPackages); err != nil {
		return err
	}
	if err := s.packageIsNotInstalled(ctx, name); err != nil {
		return err
	}
	s.installedPackage = ""
	s.originalPackages = nil
	return nil
}

func (s *PackageInstallation) commandSucceeds(ctx context.Context, command string) error {
	output, err := s.runtime.Worker(s.packageWorker).Run(ctx, "timeout 30s "+framework.BashLC(command))
	if err != nil {
		s.packages().logFailureDiagnostics(ctx)
		return fmt.Errorf("run %q on worker %s: %w; output: %s", command, s.packageWorker.Name, err, output)
	}
	s.runtime.Logf("Command %q on worker %s:\n%s", command, s.packageWorker.Name, strings.TrimSpace(output))
	return nil
}
