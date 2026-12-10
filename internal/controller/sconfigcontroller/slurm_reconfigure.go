package sconfigcontroller

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"k8s.io/utils/ptr"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	v0044 "github.com/SlinkyProject/slurm-client/api/v0044"

	"nebius.ai/slurm-operator/internal/logfield"
)

type hasStatusCode interface {
	StatusCode() int
}

func checkStatus[R hasStatusCode](response R) error {
	if response.StatusCode() != http.StatusOK {
		return fmt.Errorf("unexpected status code: %d", response.StatusCode())
	}

	return nil
}

func checkApiErrors(responseErrors *v0044.V0044OpenapiErrors) error {
	if len(*responseErrors) > 0 {
		errs := make([]error, 0)
		for _, err := range *responseErrors {
			errs = append(errs, fmt.Errorf(
				"API error %d %s, source %s",
				ptr.Deref(err.ErrorNumber, 0),
				ptr.Deref(err.Error, "unknown"),
				ptr.Deref(err.Source, "unknown"),
			))
		}
		return errors.Join(errs...)
	}

	return nil
}

func (r *JailedConfigReconciler) getNodes(ctx context.Context) (*v0044.V0044OpenapiNodesResp, error) {
	nodesBefore, err := r.slurmAPIClient.SlurmV0044GetNodesWithResponse(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("listing workers via Slurm API: %w", err)
	}
	if err = checkStatus(nodesBefore); err != nil {
		return nil, fmt.Errorf("listing workers via Slurm API: %w", err)
	}
	if err = checkApiErrors(nodesBefore.JSON200.Errors); err != nil {
		return nil, fmt.Errorf("listing workers via Slurm API: %w", err)
	}

	return nodesBefore.JSON200, nil
}

func (r *JailedConfigReconciler) getNodesStartTime(ctx context.Context) (map[string]int64, error) {
	nodes, err := r.getNodes(ctx)
	if err != nil {
		return nil, err
	}

	nodeToStart := make(map[string]int64)
	for _, node := range nodes.Nodes {
		name := *node.Name
		if _, ok := nodeToStart[name]; ok {
			return nil, fmt.Errorf("duplicated worker name in Slurm API: %s", name)
		}

		var skip bool
		for _, state := range *node.State {
			if state == v0044.V0044NodeStateNOTRESPONDING ||
				state == v0044.V0044NodeStatePOWERINGDOWN ||
				state == v0044.V0044NodeStatePOWEREDDOWN {
				// Ignore NOT_RESPONDING, POWERING_DOWN and POWERED_DOWN nodes, since their start time doesn't change after reconfigure.
				skip = true
			}
		}
		if skip {
			continue
		}

		if *node.SlurmdStartTime.Infinite {
			return nil, fmt.Errorf("unexpected infinite start time for worker in Slurm API: %s", name)
		}
		if !*node.SlurmdStartTime.Set {
			return nil, fmt.Errorf("unexpected unset start time for worker in Slurm API: %s", name)
		}
		slurmdStartTime := *node.SlurmdStartTime.Number

		nodeToStart[name] = slurmdStartTime
	}

	return nodeToStart, nil
}

func (r *JailedConfigReconciler) pollSlurmNodesRestart(ctx context.Context, nodeToStartBefore map[string]int64) error {
	logger := logf.FromContext(ctx)

	for {
		logger.V(1).Info("Checking nodes start times after reconfigure", logfield.JailedConfigNodesLeft, len(nodeToStartBefore))

		nodeToStartAfter, err := r.getNodesStartTime(ctx)
		if err != nil {
			return err
		}

		for name, slurmdStartTimeAfter := range nodeToStartAfter {
			slurmdStartTimeBefore, ok := nodeToStartBefore[name]
			if !ok {
				// Either node already changed its start time, or was not present before reconfigure
				// Assuming new node already has new config
				continue
			}

			if slurmdStartTimeAfter > slurmdStartTimeBefore {
				// Start time increased, assuming nodes has restarted and picker up new config
				delete(nodeToStartBefore, name)
			}
		}

		// Remove nodes that are no longer among active (responding) nodes.
		// This can happen if the node became NOT_RESPONDING after reconfigure
		// (e.g. slurmd is not running) or was removed from Slurm entirely.
		// In either case we cannot track their start time, so stop waiting.
		for name := range nodeToStartBefore {
			if _, stillPresent := nodeToStartAfter[name]; !stillPresent {
				logger.V(1).Info("Node is no longer among active nodes, skipping", "node", name)
				delete(nodeToStartBefore, name)
			}
		}

		if len(nodeToStartBefore) == 0 {
			break
		}

		select {
		case <-ctx.Done():
			return context.DeadlineExceeded
		case <-r.clock.After(r.reconfigurePollInterval):
			// Do nothing and loop
		}
	}

	return nil
}

// Reconfigure REST endpoint will trigger reconfigure on slurm controller
// REST API would queue this request and wait for response
// Controller (in daemon mode) would fork, and parent will wait until child is ready, and then respond to reconfigure requests
// Also child would queue reconfigure messages to all workers. But neither parent nor child would wait for workers to finish
// See https://github.com/SchedMD/slurm/blob/e39bf73e8194d237582d3f5561d2688d4aee45d3/src/slurmrestd/plugins/openapi/slurmctld/control.c#L46
// See https://github.com/SchedMD/slurm/blob/e39bf73e8194d237582d3f5561d2688d4aee45d3/src/api/reconfigure.c#L64
// See https://github.com/SchedMD/slurm/blob/e39bf73e8194d237582d3f5561d2688d4aee45d3/src/slurmctld/proc_req.c#L6621-L6623
// See https://github.com/SchedMD/slurm/blob/e39bf73e8194d237582d3f5561d2688d4aee45d3/src/slurmctld/proc_req.c#L3128
// See https://github.com/SchedMD/slurm/blob/e39bf73e8194d237582d3f5561d2688d4aee45d3/src/slurmctld/controller.c#L333-L335
// See https://github.com/SchedMD/slurm/blob/e39bf73e8194d237582d3f5561d2688d4aee45d3/src/slurmctld/controller.c#L1369
// See https://github.com/SchedMD/slurm/blob/e39bf73e8194d237582d3f5561d2688d4aee45d3/src/slurmctld/controller.c#L993-L998
// So, if a reconfigure would only wait for reconfigure REST response, and then would try to do one more reconciliation
// it is possible to change config files right when worker was restarting, and worker can observe inconsistent FS state
// There is no simple way to check something like worker generation, so this will check that slurmd start time is changed
// Pattern like this is used in slurm to wait for node reboot
// See https://github.com/SchedMD/slurm/blob/dff6513dc96ae422dda876b22e64ee9149c418ec/src/slurmctld/node_mgr.c#L4539-L4551
//
// requestReconfigure sends the request and returns the slurmd start times from just before it, which
// waitForSlurmdRestart compares with.
func (r *JailedConfigReconciler) requestReconfigure(ctx context.Context) (map[string]int64, error) {
	logger := logf.FromContext(ctx)

	logger.V(1).Info("Storing nodes start times before reconfigure")
	nodeToStartBefore, err := r.getNodesStartTime(ctx)
	if err != nil {
		return nil, err
	}

	logger.V(1).Info("Requesting Slurm API to reconfigure nodes")
	reconfigureResponse, err := r.slurmAPIClient.SlurmV0044GetReconfigureWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("request reconfigure via Slurm API: %w", err)
	}
	if err = checkStatus(reconfigureResponse); err != nil {
		return nil, fmt.Errorf("reconfigure via Slurm API: %w", err)
	}
	if err = checkApiErrors(reconfigureResponse.JSON200.Errors); err != nil {
		return nil, fmt.Errorf("reconfigure via Slurm API: %w", err)
	}
	return nodeToStartBefore, nil
}

// waitForSlurmdRestart waits until slurmd has restarted on every node that was responding before the
// reconfigure, or until the wait timeout.
func (r *JailedConfigReconciler) waitForSlurmdRestart(ctx context.Context, nodeToStartBefore map[string]int64) error {
	pollCtx, cancel := context.WithTimeout(ctx, r.reconfigureWaitTimeout)
	defer cancel()
	if err := r.pollSlurmNodesRestart(pollCtx, nodeToStartBefore); err != nil {
		return fmt.Errorf("wait for slurmd to restart: %w", err)
	}
	return nil
}
