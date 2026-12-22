package acceptance

import "github.com/nebius/soperator/e2e/acceptance/framework"

// Unknown runtimes conservatively coordinate any command that may exec through
// a product login. Only the built-in, run-owned endpoint bypasses that lock.
type loginRuntime struct {
	framework.Runtime
	stableCommands bool
}

func (r loginRuntime) guard(scope framework.CommandScope) framework.CommandScope {
	if r.stableCommands {
		return scope
	}
	return framework.GuardLoginCommands(scope)
}

func (r loginRuntime) Jail() framework.CommandScope       { return r.guard(r.Runtime.Jail()) }
func (r loginRuntime) Controller() framework.CommandScope { return r.guard(r.Runtime.Controller()) }
func (r loginRuntime) Worker(worker framework.WorkerInfo) framework.CommandScope {
	return r.guard(r.Runtime.Worker(worker))
}
func (r loginRuntime) WorkerPod(pod framework.WorkerPodInfo) framework.CommandScope {
	return r.guard(r.Runtime.WorkerPod(pod))
}

func (r loginRuntime) Login() framework.CommandScope { return framework.Login(r.Runtime) }
