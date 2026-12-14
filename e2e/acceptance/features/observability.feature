Feature: Observability stack
  @soperator_version_>=5.0.0
  Scenario: kube-state-metrics scrape config is consumed by the vm-stack chart
    Then the kube-state-metrics VMServiceScrape carries the soperator scrape endpoints

  # Sequential: Worker replacement and power changes alter the cluster-wide set of scrape targets.
  @soperator_version_>=5.0.0 @sequential
  Scenario: VMStack collects metrics from its configured targets
    Then VMStack successfully scrapes the expected metrics endpoints

  @soperator_version_>=5.0.0
  Scenario: VMStack delivers metrics to each remote write destination
    Then VMStack successfully sends metrics to each configured remote write destination
