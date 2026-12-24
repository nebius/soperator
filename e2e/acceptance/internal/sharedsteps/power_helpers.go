package sharedsteps

import (
	"strings"

	"github.com/nebius/soperator/e2e/acceptance/framework"
)

// Actions of `scontrol power`.
const (
	powerActionUp        = "up"
	powerActionDown      = "down"
	powerActionDownASAP  = "down asap"
	powerActionDownForce = "down force"
)

// powerDownASAPReason is the drain reason Slurm sets for `scontrol power down asap`.
const powerDownASAPReason = "POWER_DOWN_ASAP"

// slurmPowerCommand builds `scontrol power <action>` for the workers.
func slurmPowerCommand(action string, workers ...string) string {
	return "scontrol power " + action + " " + framework.ShellQuote(strings.Join(workers, ","))
}

// slurmNodeStateCommand builds `scontrol update` that sets the state of a worker, with a reason when given.
func slurmNodeStateCommand(worker, state, reason string) string {
	words := []string{"scontrol", "update", "nodename=" + worker, "state=" + state}
	if reason != "" {
		words = append(words, "reason="+reason)
	}
	return framework.ShellJoin(words...)
}

func isIdleForPowerDown(node framework.SlurmNodeInfo) bool {
	return node.IsReadyForImmediateWork() && node.HasStateFlag("IDLE") && !node.HasStateFlag("COMPLETING")
}

func isPoweringOrPoweredDown(node framework.SlurmNodeInfo) bool {
	return node.HasStateFlag("POWERING_DOWN") || node.HasStateFlag("POWERED_DOWN")
}

func isPowerDownInProgress(node framework.SlurmNodeInfo) bool {
	return node.HasStateFlag("POWER_DOWN") || node.HasStateFlag("POWERING_DOWN")
}

// isCleanlyPoweredDown reports a healthy worker whose power down finished: sinfo shows it as idle~, not
// down~. A failed resume, for example, leaves the node DOWN instead.
func isCleanlyPoweredDown(node framework.SlurmNodeInfo) bool {
	return node.IsHealthy() && node.HasStateFlag("IDLE") && node.HasStateFlag("POWERED_DOWN") && !isPowerDownInProgress(node)
}
