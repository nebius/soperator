package consts

const (
	spool = "spool"
	jail  = "jail"

	Munge       = "munge"
	mungePrefix = Munge + "-"
	mungeKey    = mungePrefix + "key"

	RESTJWTKey = "rest-jwt-key"

	nvidia = "nvidia"
	boot   = "boot"

	hostLogJournal   = "hostlog-journal"
	soperatorOutputs = "soperator-outputs"

	SssdConfig = "sssd.conf"

	sshConfigs                  = "ssh-configs"
	sshConfigsLogin             = "ssh-configs"
	sshConfigsWorker            = "ssh-configs-worker"
	sshRootKeys                 = "ssh-root-keys"
	authorizedKeys              = "authorized_keys"
	securityLimits              = "security-limits"
	securityLimitsConfFile      = "limits.conf"
	userIsolation               = "user-isolation"
	userIsolationConfFile       = userIsolation + ".conf"
	pamSlurmAdopt               = "pam-slurm-adopt"
	pamSlurmAdoptConfFile       = "soperator-pam-slurm-adopt"
	pamSlurmAdoptUsersConfFile  = "soperator-pam-slurm-adopt-users"
	pamSlurmAdoptGroupsConfFile = "soperator-pam-slurm-adopt-groups"

	sysctl         = "sysctl"
	sysctlConfFile = sysctl + ".conf"

	slurmdbdSSLCACertificate = "slurmdbd-ssl-ca-cert"
	slurmdbdSSLClientKey     = "slurmdbd-ssl-client-key"
)

const (
	SlurmdbdConfFile = "slurmdbd.conf"

	VolumeNameSlurmConfigs             = slurmConfigs
	VolumeNameSpool                    = spool
	VolumeNameJail                     = jail
	VolumeNameJailSnapshot             = jail + "-snapshot"
	VolumeNameMungeSocket              = mungePrefix + "socket"
	VolumeNameMungeKey                 = mungeKey
	VolumenameRESTJWTKey               = RESTJWTKey
	VolumeNameNvidia                   = nvidia
	VolumeNameNvidiaPersistenced       = "nvidia-persistenced"
	VolumeNameNvidiaIMEXCLI            = "nvidia-imex-cli"
	VolumeNameNvidiaIMEXCLIJail        = "nvidia-imex-cli-jail"
	VolumeNameNvidiaIMEXConfig         = "nvidia-imex-config"
	VolumeNameNvidiaIMEXConfigJail     = "nvidia-imex-config-jail"
	VolumeNameBoot                     = boot
	VolumeNameSSHDConfigsLogin         = sshConfigsLogin
	VolumeNameLoginState               = "login-state"
	VolumeNameSSHDConfigsWorker        = sshConfigsWorker
	VolumeNameSSHRootKeys              = sshRootKeys
	VolumeNameSSHDKeys                 = "sshd-keys"
	VolumeNameSSSDConf                 = "sssd-conf"
	VolumeNameSSSDLdapCA               = "sssd-ldap-ca"
	VolumeNameSSSDSocket               = "sssd-socket"
	VolumeMountPathSSHDKeys            = "/etc/ssh/sshd_keys"
	VolumeNameSecurityLimits           = securityLimits
	VolumeNameUserIsolation            = userIsolation
	VolumeNameSharedMemory             = "dev-shm"
	VolumeNameSysctl                   = sysctl
	VolumeNamePAMSlurmAdopt            = pamSlurmAdopt
	VolumeNameSupervisordConfigMap     = "supervisord-config"
	VolumeNameRuntime                  = "runtime"
	VolumeNameInMemorySubmount         = "in-memory"
	VolumeNameTmpDisk                  = "tmp-disk"
	VolumeNameHostLogJournal           = hostLogJournal
	VolumeNameSoperatorOutputs         = soperatorOutputs
	VolumeNameSlurmdbdSSLCACertificate = "slurmdbd-ssl-ca-cert"
	VolumeNameSlurmdbdSSLClientKey     = "slurmdbd-ssl-client-key"

	VolumeMountPathSlurmConfigs             = "/mnt/" + slurmConfigs
	VolumeMountPathSpool                    = "/var/" + spool
	VolumeMountPathSpoolSlurmdbd            = "/var/spool/slurmdbd"
	VolumeMountPathJail                     = "/mnt/" + jail
	VolumeMountPathJailSnapshot             = "/jail"
	VolumeMountPathJailUpper                = "/mnt/" + jail + ".upper"
	VolumeMountPathMungeSocket              = "/run/" + Munge
	VolumeMountPathMungeKey                 = "/mnt/" + mungeKey
	VolumeMountPathSSSDConf                 = "/etc/sssd"
	VolumeMountPathSSSDLdapCA               = "/mnt/ldapCA"
	VolumeMountPathSSSDSocket               = "/var/lib/sss/pipes"
	VolumeMountPathRESTJWTKey               = "/mnt/" + RESTJWTKey
	VolumeMountPathNvidia                   = "/run/" + nvidia
	VolumeMountPathNvidiaPersistenced       = "/run/nvidia-persistenced"
	VolumeMountPathBoot                     = "/" + boot
	VolumeMountPathSSHConfigs               = "/mnt/" + sshConfigs
	VolumeMountPathLoginState               = "/run/soperator-login-state"
	VolumeMountPathSSHRootKeys              = "/root/.ssh/" + authorizedKeys
	VolumeMountSubPathSSHRootKeys           = authorizedKeys
	VolumeMountPathSecurityLimits           = "/etc/security/" + securityLimitsConfFile
	VolumeMountSubPathSecurityLimits        = securityLimitsConfFile
	VolumeMountPathUserIsolation            = "/etc/soperator/" + userIsolationConfFile
	VolumeMountSubPathUserIsolation         = userIsolationConfFile
	VolumeMountPathSharedMemory             = "/dev/shm"
	VolumeMountPathSysctl                   = "/etc/" + sysctlConfFile
	VolumeMountSubPathSysctl                = sysctlConfFile
	VolumeMountPathPAMSlurmAdopt            = "/etc/soperator/" + pamSlurmAdopt
	VolumeMountPathPAMSlurmAdoptUsers       = VolumeMountPathPAMSlurmAdopt + "/..data/" + pamSlurmAdoptUsersConfFile
	VolumeMountPathPAMSlurmAdoptGroups      = VolumeMountPathPAMSlurmAdopt + "/..data/" + pamSlurmAdoptGroupsConfFile
	VolumeMountPathSupervisordConfig        = "/etc/supervisor/conf.d/"
	VolumeMountPathRuntime                  = "/run"
	VolumeMountPathInMemorySubmount         = VolumeMountPathJailUpper + "/mnt/memory"
	VolumeMountPathTmpDisk                  = "/tmp"
	VolumeHostPathJournal                   = "/var/log/journal"
	VolumeMountPathHostLogJournal           = VolumeMountPathJailUpper + "/var/hostlog/journal"
	VolumeHostPathSoperatorOutputs          = "/var/log/" + soperatorOutputs
	VolumeMountPathSoperatorOutputs         = VolumeMountPathJailUpper + "/opt/" + soperatorOutputs + "/local"
	VolumeMountPathSlurmdbdSSLCACertificate = "/mnt/" + slurmdbdSSLCACertificate
	VolumeMountPathSlurmdbdSSLClientKey     = "/mnt/" + slurmdbdSSLClientKey
)

// Ephemeral topology volumes
const (
	VolumeNameTopologyNodeLabels      = "topology-node-labels"
	VolumeMountPathTopologyNodeLabels = "/tmp/slurm/topology-node-labels"
)
