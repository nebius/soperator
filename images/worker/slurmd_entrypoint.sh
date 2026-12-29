#!/bin/bash

set -e # Exit immediately if any command returns a non-zero error code

feature_conf() {
    local current_host
    if ! current_host=$(hostname); then
        echo "Error: Failed to determine hostname" >&2
        return 1
    fi
    local features=()

    for var in $(env | grep "^SLURM_FEATURE_" | cut -d= -f1); do
        local feature_name=${var#SLURM_FEATURE_}
        local hostlist_expr=${!var}

        local expanded_hosts
        if ! expanded_hosts=$(scontrol show hostnames "$hostlist_expr"); then
            echo "Warning: Failed to expand hostlist expression '$hostlist_expr' for feature '$feature_name'" >&2
            continue
        fi

        if echo "$expanded_hosts" | grep -q "^$current_host$"; then
            features+=("$feature_name")
        fi
    done

    if [ ${#features[@]} -ne 0 ]; then
        local IFS=","
        echo " Feature=${features[*]} "
    fi
}

TOPO_LABELS_FILE="/tmp/slurm/topology-node-labels/$INSTANCE_ID"
if [[ -f $TOPO_LABELS_FILE ]]; then
    switch_tier1=$(jq -r '."tier-1" // empty' "$TOPO_LABELS_FILE" 2>/dev/null || echo "")
    export TOPO_SWITCH_TIER1="${switch_tier1:-unknown}"
    switch_tier2=$(jq -r '."tier-2" // empty' "$TOPO_LABELS_FILE" 2>/dev/null || echo "")
    export TOPO_SWITCH_TIER2="${switch_tier2:-unknown}"
else
    export TOPO_SWITCH_TIER1="unknown"
    export TOPO_SWITCH_TIER2="unknown"
fi

echo "Export Soperator node metadata"
/opt/bin/slurm/write_soperator_metadata.sh

echo "Evaluate variables in the Slurm node 'Extra' field"
# Only $NAME and ${NAME} are replaced, so the template can hold plain JSON and cannot run commands.
evaluated_extra=$(/usr/bin/python3 -I -c \
    'import os, string, sys; print(string.Template(sys.argv[1]).safe_substitute(os.environ))' \
    "${SLURM_NODE_EXTRA_TEMPLATE}")

# The topology is passed to registration instead of being pushed with a separate scontrol update:
# an update issued before slurmd starts makes slurmctld drop the InstanceId and Extra that
# registration carries. worker-init resolved it and left it here, so nothing is waited for.
node_topology=""
if [ "${SLURM_TOPOLOGY_ENABLED}" = "true" ]; then
    if [ ! -f "${SLURMD_TOPOLOGY_PATH}" ]; then
        echo "Error: topology is enabled but ${SLURMD_TOPOLOGY_PATH} is missing; worker-init did not resolve it" >&2
        exit 1
    fi
    node_topology=$(cat "${SLURMD_TOPOLOGY_PATH}")
    echo "Registering into topology: ${node_topology:-<none>}"
fi

echo "Start slurmd daemon"

slurmd_args=(
  -D
  --instance-id "${INSTANCE_ID}"
  -b
)

if [ "${evaluated_extra}" != "" ]; then
  slurmd_args+=(
    --extra "${evaluated_extra}"
  )
fi

if [ "${node_topology}" != "" ]; then
  slurmd_args+=(
    --conf "${node_topology}"
  )
fi

exec /usr/sbin/slurmd "${slurmd_args[@]}" 2>&1 | tee >(multilog s100000000 n5 /var/log/slurm/multilog)
