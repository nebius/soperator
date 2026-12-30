package sharedsteps

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

var debianPackageName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+(:[a-z0-9][a-z0-9-]*)?$`)

const packageInventoryCommand = "dpkg-query -W -f='${binary:Package}\\t${db:Status-Status}\\n'"

// jailPackages manages the Debian packages of the jail through the command scope of one node.
// Every node shares the jail package database, so a change made on one node shows on the others.
type jailPackages struct {
	scope  framework.CommandScope
	logger framework.Logger
	node   string
}

func parsePackageInventory(output string) (map[string]bool, error) {
	packages := make(map[string]bool)
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		name, status, ok := strings.Cut(line, "\t")
		if !ok || !debianPackageName.MatchString(name) {
			return nil, fmt.Errorf("parse package inventory row %q", line)
		}
		switch status {
		case "installed", "unpacked", "half-installed", "half-configured", "triggers-awaited", "triggers-pending":
			packages[name] = true
		case "not-installed", "config-files":
		default:
			return nil, fmt.Errorf("parse package %s status %q", name, status)
		}
	}
	return packages, nil
}

func (p jailPackages) inventory(ctx context.Context) (map[string]bool, error) {
	output, err := p.scope.Run(ctx, packageInventoryCommand)
	if err != nil {
		return nil, fmt.Errorf("read package inventory on %s: %w; output: %s", p.node, err, output)
	}
	return parsePackageInventory(output)
}

func (p jailPackages) install(ctx context.Context, names ...string) error {
	if _, err := p.scope.Run(ctx, "DEBIAN_FRONTEND=noninteractive apt-get update"); err != nil {
		p.logFailureDiagnostics(ctx, names...)
		return fmt.Errorf("update APT indexes on %s: %w", p.node, err)
	}
	command := "DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends " + framework.ShellJoin(names...)
	if _, err := p.scope.Run(ctx, command); err != nil {
		p.logFailureDiagnostics(ctx, names...)
		return fmt.Errorf("install package %s on %s: %w", strings.Join(names, " "), p.node, err)
	}
	return nil
}

// removeAddedSince removes the packages that are installed now but are absent from the baseline
// inventory, which leaves out a global autoremove.
func (p jailPackages) removeAddedSince(ctx context.Context, baseline map[string]bool) error {
	packages, err := p.inventory(ctx)
	if err != nil {
		return err
	}
	var added []string
	for installed := range packages {
		if !baseline[installed] {
			added = append(added, installed)
		}
	}
	if len(added) == 0 {
		return nil
	}
	sort.Strings(added)
	command := "DEBIAN_FRONTEND=noninteractive apt-get remove -y --no-auto-remove " + framework.ShellJoin(added...)
	if _, err := p.scope.Run(ctx, command); err != nil {
		p.logFailureDiagnostics(ctx, added...)
		return fmt.Errorf("remove packages %v on %s: %w", added, p.node, err)
	}
	return nil
}

func (p jailPackages) logFailureDiagnostics(ctx context.Context, packages ...string) {
	var commands = []string{
		"dpkg --audit || true",
		"tail -n 60 /var/log/dpkg.log || true",
		"tail -n 60 /var/log/apt/term.log || true",
	}
	if len(packages) > 0 {
		commands = append(commands, "apt-cache policy "+framework.ShellJoin(packages...)+" || true")
	}

	for _, command := range commands {
		output, err := p.scope.RunWithRetry(ctx, command, 2, 10*time.Second)
		if err != nil {
			p.logger.Logf("Package installation debug command failed on %s (%s): %v", p.node, command, err)
			continue
		}
		p.logger.Logf("Package installation debug output on %s (%s):\n%s", p.node, command, strings.TrimSpace(output))
	}
}
