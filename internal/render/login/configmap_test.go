package login

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	slurmv1 "nebius.ai/slurm-operator/api/v1"
	"nebius.ai/slurm-operator/internal/values"
)

func TestGenerateSshdConfig_AuthorizedKeysCommandDependsOnSSSD(t *testing.T) {
	cluster := &values.SlurmCluster{
		NodeLogin: values.SlurmLogin{
			ContainerSshd: values.Container{
				NodeContainer: slurmv1.NodeContainer{Port: 22},
			},
		},
	}

	withoutSSSD := generateSshdConfig(cluster).Render()
	assert.NotContains(t, withoutSSSD, "AuthorizedKeysCommand /usr/bin/sss_ssh_authorizedkeys")

	cluster.NodeLogin.ContainerSSSD = &values.Container{
		NodeContainer: slurmv1.NodeContainer{Image: "sssd-image"},
	}

	withSSSD := generateSshdConfig(cluster).Render()
	assert.Contains(t, withSSSD, "AuthorizedKeysCommand /usr/bin/sss_ssh_authorizedkeys")
	assert.Contains(t, withSSSD, "AuthorizedKeysCommandUser root")
}

func TestGenerateSshdConfig_UsesPAMJail(t *testing.T) {
	cluster := &values.SlurmCluster{
		NodeLogin: values.SlurmLogin{
			ContainerSshd: values.Container{
				NodeContainer: slurmv1.NodeContainer{Port: 22},
			},
		},
	}

	for _, withSSSD := range []bool{false, true} {
		if withSSSD {
			cluster.NodeLogin.ContainerSSSD = &values.Container{
				NodeContainer: slurmv1.NodeContainer{Image: "sssd-image"},
			}
		}

		rendered := generateSshdConfig(cluster).Render()
		assert.Contains(t, strings.Split(rendered, "\n"), "UsePAM yes")
		assert.NotContains(t, strings.ToLower(rendered), "chrootdirectory")
	}
}

func TestGenerateUserIsolationConfig_Disabled(t *testing.T) {
	cluster := &values.SlurmCluster{}

	// Not configured at all.
	rendered := generateUserIsolationConfig(cluster).Render()
	assert.Contains(t, rendered, "SOPERATOR_DOCKER_ENABLED=false")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_ENABLED=false")
	assert.NotContains(t, rendered, "SOPERATOR_USER_ISOLATION_MEMORY_HIGH")
	assert.NotContains(t, rendered, "SOPERATOR_USER_ISOLATION_MEMORY_MAX")
	assert.NotContains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_WEIGHT")

	// Configured but explicitly disabled.
	cluster.NodeLogin.UserIsolation = &slurmv1.LoginUserIsolation{Enabled: new(false)}
	rendered = generateUserIsolationConfig(cluster).Render()
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_ENABLED=false")

	// Configured without an enabled value (for objects not processed by API defaulting).
	cluster.NodeLogin.UserIsolation = &slurmv1.LoginUserIsolation{}
	rendered = generateUserIsolationConfig(cluster).Render()
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_ENABLED=false")
}

func TestGenerateUserIsolationConfig_Enabled(t *testing.T) {
	memoryHigh := resource.MustParse("2Gi")
	memoryMax := resource.MustParse("3Gi")
	cluster := &values.SlurmCluster{
		NodeLogin: values.SlurmLogin{
			DockerEnabled: true,
			UserIsolation: &slurmv1.LoginUserIsolation{
				Enabled:    new(true),
				MemoryHigh: &memoryHigh,
				MemoryMax:  &memoryMax,
				CPUWeight:  250,
			},
		},
	}

	rendered := generateUserIsolationConfig(cluster).Render()
	assert.Contains(t, rendered, "SOPERATOR_DOCKER_ENABLED=true")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_ENABLED=true")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_MEMORY_HIGH=2147483648")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_MEMORY_MAX=3221225472")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_WEIGHT=250")
}

func TestGenerateUserIsolationConfig_CPUQuota(t *testing.T) {
	cpuQuota := resource.MustParse("2500m")
	cluster := &values.SlurmCluster{
		NodeLogin: values.SlurmLogin{
			UserIsolation: &slurmv1.LoginUserIsolation{
				Enabled:   new(true),
				CPUQuota:  &cpuQuota,
				CPUPeriod: 50000,
			},
		},
	}

	rendered := generateUserIsolationConfig(cluster).Render()
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_QUOTA_US=125000")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_PERIOD_US=50000")

	// The period falls back to 100ms when the CRD default was not applied.
	cluster.NodeLogin.UserIsolation.CPUPeriod = 0
	rendered = generateUserIsolationConfig(cluster).Render()
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_QUOTA_US=250000")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_PERIOD_US=100000")
}

func TestGenerateUserIsolationConfig_NoCPUQuotaByDefault(t *testing.T) {
	cluster := &values.SlurmCluster{
		NodeLogin: values.SlurmLogin{
			UserIsolation: &slurmv1.LoginUserIsolation{Enabled: new(true), CPUPeriod: 50000},
		},
	}

	rendered := generateUserIsolationConfig(cluster).Render()
	assert.NotContains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_QUOTA_US")
	assert.NotContains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_PERIOD_US")
}

func TestGenerateUserIsolationConfig_DerivedMemoryDefaults(t *testing.T) {
	cluster := &values.SlurmCluster{
		NodeLogin: values.SlurmLogin{
			ContainerSshd: values.Container{
				NodeContainer: slurmv1.NodeContainer{
					Resources: corev1.ResourceList{
						corev1.ResourceMemory: resource.MustParse("10Gi"),
					},
				},
			},
			UserIsolation: &slurmv1.LoginUserIsolation{Enabled: new(true)},
		},
	}

	rendered := generateUserIsolationConfig(cluster).Render()
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_ENABLED=true")
	// Unset memory limits are derived from the sshd container memory limit (10Gi):
	// memory.high = 40%, memory.max = 50%.
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_MEMORY_HIGH=4294967296")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_MEMORY_MAX=5368709120")
	// CPUWeight falls back to 100 when the CRD default was not applied.
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_WEIGHT=100")
}

func TestGenerateUserIsolationConfig_EnabledWithoutContainerMemory(t *testing.T) {
	cluster := &values.SlurmCluster{
		NodeLogin: values.SlurmLogin{
			UserIsolation: &slurmv1.LoginUserIsolation{Enabled: new(true)},
		},
	}

	rendered := generateUserIsolationConfig(cluster).Render()
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_ENABLED=true")
	// No container memory limit to derive from: memory limits are omitted so the
	// PAM hook skips them instead of writing zero.
	assert.NotContains(t, rendered, "SOPERATOR_USER_ISOLATION_MEMORY_HIGH")
	assert.NotContains(t, rendered, "SOPERATOR_USER_ISOLATION_MEMORY_MAX")
	assert.Contains(t, rendered, "SOPERATOR_USER_ISOLATION_CPU_WEIGHT=100")
}
