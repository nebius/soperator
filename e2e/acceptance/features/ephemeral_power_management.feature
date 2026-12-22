Feature: Ephemeral worker power management
  # Sequential: Holds every worker of one NodeSet powered down, which concurrent worker reservations cannot share.
  @heavy @soperator_version_>=5.0.0 @sequential
  Scenario: Manual power management powers ephemeral workers down and up on request
    Given every worker of an ephemeral NodeSet without automatic power management is reserved
    And a job is running on every reserved worker
    When an administrator powers down the reserved workers as soon as they are free
    Then the reserved workers are drained for the power down while the job runs
    When the job on the reserved workers is cancelled
    Then the reserved workers are powered down without pods
    And a job sent to the powered down workers stays pending
    When an administrator marks one powered down worker as down
    And an administrator powers up the reserved workers
    Then the reserved workers return to service in new pods
    And the pending job runs on the reserved workers
    When an administrator powers down one reserved worker
    And the worker is forced down while it powers up again
    Then that worker is powered down without a pod

  # Sequential: Changes the shared Flux values and reconfigures Slurm.
  @heavy @soperator_version_>=5.0.0 @sequential
  Scenario: Automatic power management powers ephemeral workers down when idle and up for jobs
    Given every worker of an ephemeral NodeSet is selected
    When automatic power management is turned on for the selected NodeSet
    Then the selected workers power down by themselves
    When a job that needs every selected worker is submitted
    Then the selected workers power up and run the job
    When the job on the selected workers is cancelled
    Then the selected workers power down by themselves
    When a powered down selected worker is drained and a job targets it
    Then the drained worker stays powered down and the job stays pending
