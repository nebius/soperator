package framework

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SlurmConfigurationError distinguishes invalid configuration or parsed output
// from transient command errors.
type SlurmConfigurationError struct {
	err error
}

func (e SlurmConfigurationError) Error() string { return e.err.Error() }
func (e SlurmConfigurationError) Unwrap() error { return e.err }

func (s *SlurmClient) Configuration(ctx context.Context) (map[string]string, error) {
	output, err := s.runtime.Controller().RunWithDefaultRetry(ctx, "scontrol show config")
	if err != nil {
		return nil, fmt.Errorf("read effective Slurm configuration: %w", err)
	}

	configuration, err := parseSlurmConfiguration(output)
	if err != nil {
		return nil, SlurmConfigurationError{err: fmt.Errorf("parse effective Slurm configuration: %w", err)}
	}
	return configuration, nil
}

func parseSlurmConfiguration(output string) (map[string]string, error) {
	configuration := make(map[string]string)
	for lineNumber, line := range strings.Split(output, "\n") {
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}

		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" {
			return nil, fmt.Errorf("parse line %d: setting name is empty", lineNumber+1)
		}
		if _, found := configuration[key]; found {
			return nil, fmt.Errorf("parse line %d: setting %q is duplicated", lineNumber+1, key)
		}
		configuration[key] = value
	}
	if len(configuration) == 0 {
		return nil, fmt.Errorf("find settings in scontrol output")
	}
	return configuration, nil
}

// ExpandHostnames expands a Slurm hostlist and validates each literal name.
// Ordering follows Slurm; callers may cache pure expansion independently.
func (s *SlurmClient) ExpandHostnames(ctx context.Context, expression string) ([]string, error) {
	command := "scontrol show hostnames " + ShellQuote(expression)
	var output string
	var err error
	if workerReservationFromContext(ctx) == nil {
		output, err = s.runtime.Controller().RunWithDefaultRetry(ctx, command)
	} else {
		output, err = discoveryRead(ctx, func(ctx context.Context) (string, error) {
			return s.runtime.Controller().Run(ctx, command)
		})
	}
	if err != nil {
		return nil, fmt.Errorf("expand hostlist %q: %w", expression, err)
	}
	names := ParseSlurmNodeNames(output)
	if len(names) == 0 {
		return nil, SlurmConfigurationError{err: fmt.Errorf("expand hostlist %q: expanded to nothing", expression)}
	}
	for _, name := range names {
		if !IsSlurmNodeName(name) {
			return nil, SlurmConfigurationError{err: fmt.Errorf("expand hostlist: invalid node name %q", name)}
		}
	}
	return names, nil
}

// ParseSlurmSeconds reads scontrol's "<N> sec" duration format. Callers decide
// whether zero is a supported value for their particular setting.
func ParseSlurmSeconds(raw string) (time.Duration, error) {
	fields := strings.Fields(raw)
	if len(fields) != 2 || fields[1] != "sec" {
		return 0, fmt.Errorf("parse Slurm seconds: expected <seconds> sec")
	}
	seconds, err := strconv.ParseUint(fields[0], 10, 32)
	if err != nil {
		return 0, fmt.Errorf("parse Slurm seconds: expected a non-negative integer: %w", err)
	}
	return time.Duration(seconds) * time.Second, nil
}

// IsSlurmNodeName accepts a single literal node name, not a hostlist expression.
func IsSlurmNodeName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}
