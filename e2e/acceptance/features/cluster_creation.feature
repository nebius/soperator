Feature: Cluster creation
  # Sequential: Checks whole-cluster readiness, which concurrent worker drains and restarts invalidate.
  @soperator_version_>=4.0.0 @sequential
  Scenario: The provisioned cluster is ready for acceptance tests
    Then all non-job pods in soperator are Running and Ready
    And all HelmReleases are Ready
    And all SlurmCluster CRs are available
    And all NodeSet CRs are ready
    And main and hidden partitions are present and sane
    And all Slurm nodes are healthy
    And HealthCheckProgram outputs are healthy
    And no ActiveChecks are Failed or Error
    And nebius user is present
    And soperatorchecks user is present and configured
    And login welcome output shows cluster information
    And main partition smoke job succeeds
    And hidden partition smoke job succeeds
    And each discovered nodeset accepts a targeted smoke job
    And user-configured node-local jail submounts have mode 777

  # Sequential: Other scenarios can modify the shared jail.
  @heavy @soperator_version_>=5.0.0 @sequential
  Scenario: A newly provisioned cluster has no jail drift
    Given the manage-jail-state dry-run ActiveCheck is configured
    When the manage-jail-state dry-run ActiveCheck is triggered
    Then the manage-jail-state dry-run Kubernetes Job succeeds
    And Ansible reports no jail changes
    And Ansible reports no failed or unreachable hosts
    And the manage-jail-state dry-run ActiveCheck status is Complete

  @soperator_version_>=5.1.0
  Scenario: The Slurm jail uses the Ubuntu release requested by the profile
    Given the E2E profile specifies an Ubuntu release
    Then the Slurm jail reports the requested Ubuntu release
