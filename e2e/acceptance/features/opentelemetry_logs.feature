Feature: OpenTelemetry log collection

  @soperator_version_>=5.0.0
  Scenario Outline: An OpenTelemetry collector collects and exports logs
    Given the "<collector>" OpenTelemetry collector is enabled
    Then the collector accepts new log records and successfully exports to every configured log destination

    Examples:
      | collector |
      | logs      |
      | jail-logs |
      | events    |
