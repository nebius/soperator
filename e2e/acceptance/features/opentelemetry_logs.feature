Feature: OpenTelemetry log collection

  @soperator_version_>=5.0.0
  Scenario Outline: An OpenTelemetry collector collects and exports logs
    Given the "<collector>" OpenTelemetry collector is enabled
    Then the collector accepts new log records and successfully exports to every configured log destination

    Examples:
      | collector |
      | logs      |
      | events    |

  # Sequential: Worker VM stop/start can take every jail-log collector host offline.
  @soperator_version_>=5.0.0 @sequential
  Scenario: The jail-log collector collects and exports logs
    Given the "jail-logs" OpenTelemetry collector is enabled
    Then the collector accepts new log records and successfully exports to every configured log destination
