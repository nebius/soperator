Feature: Infrastructure node loss
  Soperator brings the cluster back on its own after Kubernetes loses a CPU-only node
  of an infrastructure node group.

  # @manual: Deletes infrastructure Kubernetes nodes and takes about 11 minutes. Keep it manual: the outcome depends on how fast mk8s replaces the nodes.
  # Sequential: Deletes the nodes of the Soperator manager and Kruise and checks the health of the whole cluster.
  @manual @heavy @soperator_version_>=5.0.0 @sequential
  Scenario: Slurm keeps working after two system nodes are deleted
    Given the infrastructure node groups are healthy
    And a worker is reserved for infrastructure node loss jobs
    And Slurm controller and login availability is probed
    And short srun jobs are started one after another
    When two system nodes are deleted from Kubernetes at once
    Then the system node group recovers
    And short srun jobs failed for at most 1 minute while the system nodes were replaced
    And the Slurm controller and login were unavailable for at most 1 minute

  # @manual: Deletes infrastructure Kubernetes nodes and takes about 13 minutes. Keep it manual: the outcome depends on how fast mk8s replaces the nodes.
  # Sequential: Takes Slurm accounting down for every job in the cluster.
  @manual @heavy @soperator_version_>=5.0.0 @sequential
  Scenario: Jobs keep running while the accounting node is replaced
    Given Slurm accounting is reachable and the cluster is registered
    And the infrastructure node groups are healthy
    And a worker is reserved for infrastructure node loss jobs
    And Slurm accounting availability is probed
    And short srun jobs are started one after another
    When the accounting node is deleted from Kubernetes
    Then Slurm accounting becomes reachable again
    And every short srun job succeeded
    And Slurm accounting records every short srun job
    And the accounting node group recovers

  # @manual: Deletes infrastructure Kubernetes nodes and takes about 12 minutes. Keep it manual: the outcome depends on how fast mk8s replaces the nodes.
  # Sequential: Takes the Slurm controller down for every job and Slurm command in the cluster.
  @manual @heavy @soperator_version_>=5.0.0 @sequential
  Scenario: The Slurm controller returns within 10 minutes after its node is deleted
    Given the infrastructure node groups are healthy
    And a worker is reserved for infrastructure node loss jobs
    And a long Slurm job is running on the reserved worker
    And Slurm controller availability is probed
    When the controller node is deleted from Kubernetes
    Then the Slurm controller answers again within 10 minutes of going down
    And the controller node group recovers
    And the long Slurm job is still running
    And several Slurm jobs complete

  # @manual: Deletes infrastructure Kubernetes nodes and takes about 10 minutes. Keep it manual: the outcome depends on how fast mk8s replaces the nodes.
  # Sequential: Takes /home down on the login nodes and on every worker.
  @manual @heavy @soperator_version_>=5.0.0 @sequential
  Scenario: Users can log in again after the NFS server node is deleted
    Given home directories are served by the in-cluster NFS server
    And the infrastructure node groups are healthy
    And all workers are reserved for infrastructure node loss jobs
    And a test user can log in
    And login of the test user is probed
    When the NFS server node is deleted from Kubernetes
    Then the test user can log in again
    And the NFS node group recovers
    And the test user's home directory is writable from every reserved worker

  # @manual: Deletes infrastructure Kubernetes nodes and takes about 10 minutes. Keep it manual: the outcome depends on how fast mk8s replaces the nodes.
  # Sequential: Deletes the node of a login pod that every scenario using the jail shares.
  @manual @heavy @soperator_version_>=5.0.0 @sequential
  Scenario: Users can log in again after a login node is deleted
    Given the infrastructure node groups are healthy
    And a test user can log in
    And login of the test user is probed
    When the node of a login pod is deleted from Kubernetes
    Then the test user can log in again
    And the login node group recovers
