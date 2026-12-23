Feature: Observability stack
  @soperator_version_>=5.0.0
  Scenario: kube-state-metrics scrape config is consumed by the vm-stack chart
    Then the kube-state-metrics VMServiceScrape carries the soperator scrape endpoints

  # Sequential: Worker replacement and power changes alter the cluster-wide set of scrape targets.
  @soperator_version_>=5.0.0 @sequential
  Scenario: VMStack collects metrics from its configured targets
    Given VMStack is enabled
    Then every selected Prometheus monitor has a corresponding VictoriaMetrics scrape configuration
    And each VMAgent replica reports exactly the expected targets with fresh successful scrapes and samples where expected

  @soperator_version_>=5.0.0
  Scenario: VMStack delivers metrics to each remote write destination
    Given VMStack is enabled
    And at least one remote write destination is configured
    Then each VMAgent replica successfully sends new metrics to every configured destination

  @soperator_version_>=5.0.0
  Scenario: Grafana displays metrics from the local VMSingle
    Given VMStack provides Grafana and a local VMSingle with Soperator dashboards
    Then Grafana is ready
    And Grafana has loaded the published Soperator dashboards
    And the Soperator Version panel returns the cluster version from VMSingle

  @soperator_version_>=6.0.0
  Scenario: InfiniBand metrics are available for GPU workers
    Given VMStack is enabled
    And InfiniBand monitoring through the logs agent is enabled
    And a healthy GPU worker has active InfiniBand ports
    Then VMSingle receives fresh traffic and error counters for each active port
    And the counters match the worker's node_exporter labels without duplicate series
