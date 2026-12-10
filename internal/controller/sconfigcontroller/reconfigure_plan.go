package sconfigcontroller

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/controller/sconfigcontroller/deferral"
	"nebius.ai/slurm-operator/internal/utils/jailedpayload"
)

// member is one JailedConfig of the group a pass reconciles, with what the pass read and wrote for
// it.
//
// jailedConfig is the object as read and is never modified: the status the pass arrives at is built
// in status and patched once at the end. A pass therefore never acts on an object that one of its
// own status patches refreshed from the API server.
type member struct {
	jailedConfig *slurmv1alpha1.JailedConfig
	status       slurmv1alpha1.JailedConfigStatus

	// keys are the reconfigure keys of the ConfigMap version the payload was rendered from.
	keys    jailedpayload.ReconfigureKeys
	payload map[string]jailedpayload.File
	// written tells that the payload is in the jail; false while the ConfigMap is missing.
	written bool
}

func newMember(jailedConfig *slurmv1alpha1.JailedConfig) *member {
	return &member{
		jailedConfig: jailedConfig,
		status:       *jailedConfig.Status.DeepCopy(),
	}
}

func (m *member) reconfigured() slurmv1alpha1.ReconfiguredState {
	if m.status.Reconfigured == nil {
		return slurmv1alpha1.ReconfiguredState{}
	}
	return *m.status.Reconfigured
}

// reconfiguredAt is when the reconfigure recorded in the status started or finished; zero for none.
func reconfiguredAt(status slurmv1alpha1.JailedConfigStatus) time.Time {
	if status.Reconfigured == nil || status.Reconfigured.Time == nil {
		return time.Time{}
	}
	return status.Reconfigured.Time.Time
}

// reconfigurePlan is what a pass does about reconfiguring Slurm.
type reconfigurePlan struct {
	// now tells to reconfigure in this pass.
	now bool
	// fireAt is when a waiting deferred reconfigure becomes due; zero when nothing waits.
	fireAt time.Time
}

// planReconfigure decides whether the written files need Slurm to re-read them, and books or drops
// the pending deferred reconfigure in the members' status.
//
// A member owes a reconfigure while a key of its ConfigMap differs from the one recorded at the
// last reconfigure. A differing immediate key reconfigures in this pass. A differing deferred key
// waits for the quiet window: the cooldown since lastRun, the latest reconfigure of the cluster
// whatever caused it, and the debounce since the key last changed, capped from when the wait began.
func planReconfigure(members []*member, quietWindow deferral.Policy, now metav1.Time, lastRun time.Time) reconfigurePlan {
	var plan reconfigurePlan
	for _, m := range members {
		if !m.written {
			continue
		}
		reconfigured := m.reconfigured()
		if m.keys.Immediate != "" && m.keys.Immediate != reconfigured.ImmediateKey {
			plan.now = true
		}
		if m.keys.Deferred == "" || m.keys.Deferred == reconfigured.DeferredKey {
			m.status.PendingReconfigure = nil
			continue
		}

		pending := m.status.PendingReconfigure
		switch {
		case pending == nil:
			pending = &slurmv1alpha1.PendingReconfigure{DeferredKey: m.keys.Deferred, Since: now, LastChange: now}
		case pending.DeferredKey != m.keys.Deferred:
			pending = &slurmv1alpha1.PendingReconfigure{DeferredKey: m.keys.Deferred, Since: pending.Since, LastChange: now}
		}
		m.status.PendingReconfigure = pending

		fireAt := quietWindow.FireTime(lastRun, deferral.Request{
			Since:      pending.Since.Time,
			LastChange: pending.LastChange.Time,
		})
		if plan.fireAt.IsZero() || fireAt.Before(plan.fireAt) {
			plan.fireAt = fireAt
		}
	}

	if plan.now || (!plan.fireAt.IsZero() && !now.Time.Before(plan.fireAt)) {
		return reconfigurePlan{now: true}
	}
	return plan
}
