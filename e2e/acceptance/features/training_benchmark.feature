Feature: Training benchmark

  # The suite is NVIDIA's dgxc-benchmarking, pinned to the last release that ships the Nemotron4 15B
  # recipe. The installer downloads from GitHub, NGC, PyPI and Hugging Face, so the cluster needs
  # outbound internet access. The installation stays in the jail and is replaced on the next run.
  # Sequential: Installs packages into the shared jail and switches its awk alternative.
  @heavy @gpu @soperator_version_>=5.0.0 @sequential
  Scenario: The NVIDIA training benchmark suite is installed in Play mode
    Given GPU workers of a platform supported by the Nemotron4 15B benchmark are available
    And the benchmark system tools are installed in the jail
    When the benchmark suite is installed in Play mode for Nemotron4 15B
    Then the installed suite lists the Nemotron4 15B workload
    And the benchmark cluster configuration matches the cluster
