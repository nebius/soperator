#!/bin/bash

set -euxo pipefail # Exit immediately if any command returns a non-zero error code

PARTITION="hidden"

# Tells the entrypoint that nothing was submitted because no node is eligible right now,
# so the run is marked Skipped instead of failing.
EXIT_NO_ELIGIBLE_NODES=75

echo "Cancelling currently active jobs with the same name..."
scancel --partition="$PARTITION" --name="$ACTIVE_CHECK_NAME"

echo "Finding nodes to exclude..."
# When the check requires GPU (ACTIVE_CHECK_REQUIRES_GPU=true in the check's
# container env), also drop nodes without GPU gres in the same pass. On mixed GPU+CPU clusters,
# submitting a GPU job pinned to a CPU node fails with "Invalid generic resource
# (gres) specification"; filtering up front avoids the wasted sbatch round-trips,
# the per-node error noise, and the risk of that noise masking a real GPU-node
# failure. The ".gres.total" path is defined by the SINFO_DATA parser in Slurm's
# data_parser plugin.
JQ_SELECT_NODES='
input
| .sinfo[]
| select(
    (
      .node.state
      | map(test("^(DOWN|ERROR|DRAIN|RESERVED|INVALID_REG|NOT_RESPONDING|POWER_DOWN|POWERING_DOWN|POWERED_DOWN|REBOOT_ISSUED|REBOOT_REQUESTED)$"))
      | any
    )
    | not
  )
| select(
    ($requires_gpu != "true")
    or ((.gres.total // "") | test("(^|,)gpu:"))
  )
| .nodes.nodes[]
'

if [[ "${ACTIVE_CHECK_REQUIRES_GPU:-}" == "true" ]]; then
    echo "Check requires GPU, restricting to GPU-capable nodes..."
fi

# Not a process substitution: a failed sinfo or jq must fail the run here,
# otherwise its empty output would be taken for "no eligible nodes". For the same
# reason jq reads with "-n" and "input", which makes empty sinfo output an error.
NODES_FILE=$(mktemp)
sinfo -N --partition="$PARTITION" --responding --json \
    | jq -rn --arg requires_gpu "${ACTIVE_CHECK_REQUIRES_GPU:-}" "$JQ_SELECT_NODES" > "$NODES_FILE"
readarray -t NODES < "$NODES_FILE"
NUM_NODES=${#NODES[@]}
# "scontrol show hostlistsorted" compacts the list (e.g. "worker-[0-7]") without contacting slurmctld
echo "Candidate nodes ($NUM_NODES): $(scontrol show hostlistsorted "$(IFS=,; echo "${NODES[*]}")")"

# Decide how many nodes to use: min(NUM_NODES, ACTIVE_CHECK_MAX_NUMBER_OF_JOBS), with 0/unset meaning no limit
LIMIT="${ACTIVE_CHECK_MAX_NUMBER_OF_JOBS:-0}"
if ! [[ "$LIMIT" =~ ^[0-9]+$ ]]; then
  LIMIT=0
fi

if (( LIMIT <= 0 )); then
  ARRAY_SIZE="$NUM_NODES"
else
  if (( NUM_NODES < LIMIT )); then
    ARRAY_SIZE="$NUM_NODES"
  else
    ARRAY_SIZE="$LIMIT"
  fi
fi

if (( ARRAY_SIZE <= 0 )); then
  # sinfo reports an unknown partition as an empty node list with a zero exit code.
  if ! scontrol show partition "$PARTITION" > /dev/null; then
    echo "Partition $PARTITION not found. Failing."
    exit 1
  fi
  echo "No nodes to run on (ARRAY_SIZE=$ARRAY_SIZE)."
  exit "$EXIT_NO_ELIGIBLE_NODES"
fi

# Randomly select ARRAY_SIZE nodes
readarray -t SELECTED_NODES < <(printf "%s\n" "${NODES[@]}" | shuf -n "$ARRAY_SIZE")

JOB_IDS=()
for node in "${SELECTED_NODES[@]}"; do
    echo "Submitting Slurm job for node $node..."

    # Here we use env variables instead of --output and --error because they do not support %N (node name) parameter.
    OUT_PATTERN='/opt/soperator-outputs/local/slurm_jobs/%N.%x.%j.out'
    JOB_ID=$(
        SBATCH_OUTPUT="$OUT_PATTERN" \
        SBATCH_ERROR="$OUT_PATTERN" \
        /usr/bin/sbatch --parsable \
            --job-name="$ACTIVE_CHECK_NAME" \
            --partition="$PARTITION" \
            --no-requeue \
            --nodelist="$node" \
            --nodes=1 \
            --chdir=/opt/soperator-home/soperatorchecks \
            --uid=soperatorchecks \
            /opt/bin/sbatch.sh
    ) || { echo "sbatch submission failed for node $node, skipping..."; continue; }

    if [[ -z "$JOB_ID" ]]; then
        echo "Empty output from sbatch for node $node"
        continue
    fi

    if [[ ! "$JOB_ID" =~ ^[0-9]+$ ]]; then
      echo "Unexpected sbatch output for node $node: $JOB_ID"
      continue
    fi

    JOB_IDS+=("$JOB_ID")

    sleep 0.3 # avoid DDoS-ing the controller
done

if [[ ${#JOB_IDS[@]} -eq 0 ]]; then
    echo "No jobs were scheduled successfully. Failing."
    exit 1
fi

echo "$(IFS=,; echo "${JOB_IDS[*]}")"
