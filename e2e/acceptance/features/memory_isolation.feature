Feature: Memory isolation

  # Sequential: Attributes host-wide OOM records and checks host service identities.
  @heavy @soperator_version_>=5.0.0 @sequential
  Scenario Outline: An all-memory <execution> job leaves system services healthy
    Given an all-memory <execution> job is running on a reserved worker
    When its workload holds memory below the configured limit
    Then the allocation succeeds within that limit
    When its workload exhausts the configured memory
    Then only the pressure workload is OOM-killed
    And worker and host services remain healthy
    And a new job succeeds on the same worker

    Examples:
      | execution |
      | native    |
      | Enroot    |
      | Docker    |

  # Sequential: Pressures the shared login endpoint or attributes host-wide OOM records.
  @heavy @soperator_version_>=5.0.0 @sequential
  Scenario Outline: Root SSH memory exhaustion on a <node> node leaves system services healthy
    Given root starts a memory workload over SSH on a <node> node
    When its workload holds memory below the configured limit
    Then the allocation succeeds within that limit
    When its workload exhausts the configured memory
    Then only the pressure workload is OOM-killed
    And the node and its system services remain healthy
    And root can open a new SSH session to the same node
    And a new job succeeds on a reserved worker

    Examples:
      | node   |
      | login  |
      | worker |
