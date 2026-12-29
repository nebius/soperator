package consts

const (
	MariaDbDatabase       = "slurm_acct_db"
	MariaDbClusterSuffix  = "acct-db"
	MariaDbTable          = "slurm_acct_db.*"
	MariaDbUsername       = "slurm"
	MariaDbPasswordKey    = "password"
	MariaDbSecretName     = "mariadb-password"
	MariaDbSecretRootName = "mariadb-root"
	MariaDbPort           = 3306
	// MariaDbDefaultImage is used when the SlurmCluster does not set the MariaDB image.
	MariaDbDefaultImage = "cr.nebius.cloud/soperator-proxy-docker-io/library/mariadb:12.3.4"
	// MariaDbMyCnfTemplate is a fmt template; the verb is the innodb_buffer_pool_size value in MiB.
	// Slurm does not support innodb_snapshot_isolation, which MariaDB 11.6.2 and later enable by default:
	// slurmdbd stops when a write conflicts with a concurrent transaction. The loose- prefix keeps
	// servers without this variable starting.
	MariaDbMyCnfTemplate = `[mariadb]
bind-address=*
default_storage_engine=InnoDB
innodb_default_row_format=DYNAMIC
innodb_buffer_pool_size=%dM
innodb_log_file_size=64M
innodb_lock_wait_timeout=900
loose-innodb_snapshot_isolation=OFF
max_allowed_packet=16M`
)
