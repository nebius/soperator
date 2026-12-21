package sconfigcontroller

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	slurmv1alpha1 "nebius.ai/slurm-operator/api/v1alpha1"
	"nebius.ai/slurm-operator/internal/utils/jailedpayload"
)

func planAt(d time.Duration) metav1.Time { return metav1.NewTime(testStart.Add(d)) }

// planMember is a written member whose ConfigMap carries keys and whose status was left by an
// earlier pass.
func planMember(keys jailedpayload.ReconfigureKeys, status slurmv1alpha1.JailedConfigStatus) *member {
	m := newMember(&slurmv1alpha1.JailedConfig{Status: status})
	m.keys = keys
	m.written = true
	return m
}

func reconfiguredWith(immediate, deferred string, at time.Duration) *slurmv1alpha1.ReconfiguredState {
	finishedAt := planAt(at)
	return &slurmv1alpha1.ReconfiguredState{ImmediateKey: immediate, DeferredKey: deferred, Time: &finishedAt}
}

func Test_planReconfigure_Basic(t *testing.T) {
	settled := slurmv1alpha1.JailedConfigStatus{Reconfigured: reconfiguredWith("i1", "d1", -time.Hour)}

	tests := []struct {
		name        string
		members     []*member
		now         time.Duration
		wantNow     bool
		wantFireAt  time.Duration
		wantPending *slurmv1alpha1.PendingReconfigure
	}{
		{
			name:    "no keys: nothing to do",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{}, slurmv1alpha1.JailedConfigStatus{})},
		},
		{
			name:    "keys match the last reconfigure: nothing to do",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d1"}, settled)},
		},
		{
			name:    "never reconfigured: at once",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i1"}, slurmv1alpha1.JailedConfigStatus{})},
			wantNow: true,
		},
		{
			name:    "immediate key changed: at once",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i2", Deferred: "d1"}, settled)},
			wantNow: true,
		},
		{
			name:        "deferred key changed: waits for the debounce",
			members:     []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d2"}, settled)},
			wantFireAt:  time.Minute,
			wantPending: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
		},
		{
			name: "deferred key changed again: the debounce restarts, the wait keeps its start",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d3"}, slurmv1alpha1.JailedConfigStatus{
				Reconfigured:       settled.Reconfigured,
				PendingReconfigure: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
			})},
			now:         30 * time.Second,
			wantFireAt:  90 * time.Second,
			wantPending: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d3", Since: planAt(0), LastChange: planAt(30 * time.Second)},
		},
		{
			name: "an unchanged pending key keeps its wait",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d2"}, slurmv1alpha1.JailedConfigStatus{
				Reconfigured:       settled.Reconfigured,
				PendingReconfigure: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
			})},
			now:         30 * time.Second,
			wantFireAt:  time.Minute,
			wantPending: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
		},
		{
			name: "the cap bounds a key that keeps changing",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d9"}, slurmv1alpha1.JailedConfigStatus{
				Reconfigured:       settled.Reconfigured,
				PendingReconfigure: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d8", Since: planAt(0), LastChange: planAt(4 * time.Minute)},
			})},
			now:         4*time.Minute + 30*time.Second,
			wantFireAt:  5 * time.Minute,
			wantPending: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d9", Since: planAt(0), LastChange: planAt(4*time.Minute + 30*time.Second)},
		},
		{
			name: "the cooldown counts from the latest reconfigure",
			members: []*member{
				planMember(jailedpayload.ReconfigureKeys{Immediate: "s1"}, slurmv1alpha1.JailedConfigStatus{Reconfigured: reconfiguredWith("s1", "", -time.Minute)}),
				planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d2"}, settled),
			},
			wantFireAt:  14 * time.Minute,
			wantPending: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
		},
		{
			name: "the quiet window is over: reconfigure",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d2"}, slurmv1alpha1.JailedConfigStatus{
				Reconfigured:       settled.Reconfigured,
				PendingReconfigure: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
			})},
			now:         time.Minute,
			wantNow:     true,
			wantPending: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
		},
		{
			name: "the deferred key returned to the reconfigured one: the wait is dropped",
			members: []*member{planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d1"}, slurmv1alpha1.JailedConfigStatus{
				Reconfigured:       settled.Reconfigured,
				PendingReconfigure: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
			})},
			now: 30 * time.Second,
		},
		{
			name: "an immediate key wins over a waiting deferred one",
			members: []*member{
				planMember(jailedpayload.ReconfigureKeys{Immediate: "s2"}, slurmv1alpha1.JailedConfigStatus{Reconfigured: reconfiguredWith("s1", "", -time.Hour)}),
				planMember(jailedpayload.ReconfigureKeys{Immediate: "i1", Deferred: "d2"}, settled),
			},
			wantNow:     true,
			wantPending: &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var lastRun time.Time
			for _, m := range tt.members {
				if at := reconfiguredAt(m.status); at.After(lastRun) {
					lastRun = at
				}
			}
			plan := planReconfigure(tt.members, testQuietWindow, planAt(tt.now), lastRun)

			assert.Equal(t, tt.wantNow, plan.now)
			if tt.wantFireAt == 0 {
				assert.True(t, plan.fireAt.IsZero(), "nothing waits")
			} else {
				assert.True(t, plan.fireAt.Equal(testStart.Add(tt.wantFireAt)), "fires at %s", plan.fireAt)
			}
			assert.Equal(t, tt.wantPending, tt.members[len(tt.members)-1].status.PendingReconfigure)
		})
	}
}

// A member whose ConfigMap is missing wrote nothing, so its keys say nothing and its status stays.
func Test_planReconfigure_SkipsUnwrittenMembers(t *testing.T) {
	pending := &slurmv1alpha1.PendingReconfigure{DeferredKey: "d2", Since: planAt(0), LastChange: planAt(0)}
	m := planMember(jailedpayload.ReconfigureKeys{}, slurmv1alpha1.JailedConfigStatus{PendingReconfigure: pending})
	m.written = false

	plan := planReconfigure([]*member{m}, testQuietWindow, planAt(time.Hour), time.Time{})

	assert.False(t, plan.now)
	assert.True(t, plan.fireAt.IsZero())
	assert.Equal(t, pending, m.status.PendingReconfigure)
}
