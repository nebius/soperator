Feature: Job memory isolation
  # @manual: These cases take about 39 minutes. Remove this tag once E2E parallelization is implemented.
  # Sequential: Checks host-wide OOM logs and service identities without owning every worker on the host.
  @manual @heavy @soperator_version_>=5.0.0 @sequential
  Scenario Outline: Job memory exhaustion leaves worker and host services healthy
    Given a job requests all configured worker memory using <execution>
    When the job allocates memory below its limit
    Then that allocation succeeds within its job memory limit
    When the job allocates memory beyond its limit
    Then an OOM kill is contained within that job
    And worker and host services remain healthy

    Examples:
      | execution |
      | native    |
      | Enroot    |
      | Docker    |
