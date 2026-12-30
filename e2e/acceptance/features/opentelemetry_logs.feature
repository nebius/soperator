Feature: OpenTelemetry log collection

  @soperator_version_>=5.0.0
  Scenario Outline: An OpenTelemetry collector collects and exports logs
    Given the "<collector>" OpenTelemetry collector is enabled
    Then the collector accepts new log records and successfully exports to every configured log destination

    Examples:
      | collector |
      | logs      |
      | events    |

  @soperator_version_>=5.0.0
  Scenario: A worker's jail logs are collected and exported after a Slurm job
    Given the "jail-logs" OpenTelemetry collector is enabled
    Then a new Slurm job's jail log reaches VictoriaLogs and every configured exporter sends logs
