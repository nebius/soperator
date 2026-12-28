# Slurm configuration

Slurm configuration in a Soperator cluster is declared in the `SlurmCluster` resource.
The operator renders it into Kubernetes ConfigMaps, and a dedicated controller writes the files into the shared root
filesystem (the jail) that every node mounts as `/`. This is the only path that lasts.
Changes made with `scontrol`, or by editing files inside the jail, are reverted by the next reconciliation.

## Where the configuration comes from

The `SlurmCluster` spec has several fields that end up in `slurm.conf` and the files next to it. The
full field documentation lives in [api/v1/slurmcluster_types.go](../api/v1/slurmcluster_types.go).

- `slurmConfig`: a typed subset of `slurm.conf` options (`MaxJobCount`, `MinJobAge`, `Prolog`,
  `Epilog`, `DefMemPerNode` and so on). Each set field is emitted as `Key=value`.
- `customSlurmConfig`: raw `slurm.conf` text. It is included after the generated configuration, so a
  value set here overrides the generated one. Soperator does not validate it.
- `partitionConfiguration`: partitions, chosen by `configType`:
  - `default` renders two partitions, `main` (the default one) and `hidden` (used by health checks);
  - `custom` copies the `rawConfig` lines that start with `PartitionName`;
  - `structured` renders `partitions`, each with `nodeSetRefs` or `isAll`, an optional `topologyRef`
    and a free-form `config` string.
- `customCgroupConfig` and `plugStackConfig`: `cgroup.conf` and SPANK plugins in `plugstack.conf`.
  Soperator supports only cgroup v2: it always renders `CgroupPlugin=cgroup/v2` and ignores `CgroupPlugin`
  in `customCgroupConfig`.

Worker nodes are described by separate `NodeSet` resources (see
[api/v1alpha1/nodeset_types.go](../api/v1alpha1/nodeset_types.go)). Their `replicas`, `nodeConfig`
(features, GRES, static node options) and `slurmd.port` become the `NodeName` and `NodeSet` lines of
`slurm.conf` and the per-node entries of `gres.conf`. A change to a `NodeSet` re-renders the
configuration the same way a change to the `SlurmCluster` does.

A `NodeSet` can also list `aggregateSlurmNodeSets`: names of aggregate Slurm NodeSets its nodes
belong to in addition to its own one. Each unique name gets one more `NodeSet=` line with the nodes
of every `NodeSet` listing it, and partitions can reference it in `nodeSetRefs` like any other
NodeSet. Named topologies accept it in their `nodeSetRefs` too (see [`topology.md`](topology.md)).
This is how a GB300 cluster with one `NodeSet` per rack is addressed as a whole:

```
NodeSet=worker-rack0 Nodes=worker-rack0-[0-17]
NodeSet=worker-rack1 Nodes=worker-rack1-[0-17]
NodeSet=worker Nodes=worker-rack0-[0-17],worker-rack1-[0-17]
```

Adding or removing a rack then changes the `worker` line only, not the partitions or topologies
referencing it. The `nodesets` Helm chart adds the name of a `range` to `aggregateSlurmNodeSets` of every `NodeSet`
it generates. A name matching an existing `NodeSet` is ignored, because the `NodeSet` itself takes
precedence, and a name whose `NodeSet`s all have 0 replicas is left out like an empty `NodeSet`.

The operator renders all of this into the ConfigMap `<cluster>-slurm-configs` (see
[internal/render/common/configmap.go](../internal/render/common/configmap.go)).
`slurm.conf` itself is only an entrypoint: it includes `slurm_base.conf.noedit` with the generated configuration and
`slurm_k8s_extra.conf.noedit` with the contents of `customSlurmConfig`.
The ConfigMap also holds `slurm_rest.conf`, `cgroup.conf`, `plugstack.conf`, `gres.conf` and `mpi.conf`.
Every file starts with a header saying that it is managed by Soperator and that edits are overwritten.

Topology is rendered separately into `/etc/slurm/topology.yaml` through the
`<cluster>-topology-config` ConfigMap, see [`topology.md`](topology.md).

Kubernetes rejects a ConfigMap whose total size exceeds 1 MiB (`Too long: may not be more than
1048576 bytes`), and all Slurm configuration files share one ConfigMap. This is why Soperator describes
nodes with ranges: one `NodeName=worker-[0-N]` line per NodeSet and one `NodeSet=` line next to it.
A typical cluster uses a few kilobytes. Keep anything you add through `customSlurmConfig` or custom
partitions compact as well: a line per node, for example per-node `Features` or partitions that
enumerate nodes one by one, grows with the cluster and can make the ConfigMap impossible to update.
Use host ranges and NodeSet references instead.

## Slurm node Extra field

`nodeConfig.extraTemplate` of a `NodeSet` sets the `Extra` field of its Slurm nodes (available since
6.0). It is not a part of `slurm.conf`: each worker passes it to `slurmd --extra` when it starts, so a
change of the template starts a rollout of the `NodeSet`. Jobs can filter nodes on this field with
[`--extra`](https://slurm.schedmd.com/extra_constraints.html):

```yaml
nodeConfig:
  extraTemplate: '{ "ib_pod": "$TOPO_SWITCH_TIER2", "ib_su": "$TOPO_SWITCH_TIER1" }'
```

`$NAME` and `${NAME}` are replaced with environment variables of the `slurmd` container.
`TOPO_SWITCH_TIER1` and `TOPO_SWITCH_TIER2` hold the network topology of the node, or `unknown`.
Everything else is kept as is: quotes need no extra escaping, an unknown variable stays in the text, and
shell syntax such as `$(command)` or `${NAME:-default}` is not supported.

This option replaces `nodeConfig.dynamic` of 5.x, which bash evaluated. To migrate a value, remove the
outer quotes and the backslashes:

```yaml
# 5.x
dynamic: '"{ \"ib_pod\": \"$TOPO_SWITCH_TIER2\" }"'
# 6.0
extraTemplate: '{ "ib_pod": "$TOPO_SWITCH_TIER2" }'
```

## How it reaches the nodes

Together with the ConfigMap, the operator creates a `JailedConfig` resource with the same name.
It maps every key of the ConfigMap to a path under `/etc/slurm`.

The operator also puts the annotation `slurm.nebius.ai/reconfigure-immediate-key` on the ConfigMap,
in the same update as the data. Its value is a hash of the content, so it changes with every change
of the files.

The `<cluster>-sconfigcontroller` Deployment watches the `JailedConfig` and its ConfigMap.
On every reconcile it writes all files of the group into the jail, replacing each one atomically.
When the key differs from the one recorded in `status.reconfigured` of the `JailedConfig`, it then
calls the slurmrestd reconfigure endpoint, records the key, and waits until `slurmd` on every
responding node has restarted. A ConfigMap without the annotation is only written to the jail.
There is no periodic resync: a reconcile runs when the ConfigMap or the `JailedConfig` changes,
when the sconfigcontroller pod restarts, or when its leader changes.

A ConfigMap referenced by `namespaceConfig.configMapRef` belongs to the user, and the operator does
not write to it. The operator copies its `namespace.yaml` into the Slurm configs ConfigMap, so
editing the referenced ConfigMap is all it takes.

Inside the controller, worker and login containers `/etc/slurm` is a symlink to the jail copy, so the
daemons and the users see the same files. `kubectl get jailedconfig` shows whether the files were
written and whether the reconfigure finished, and the `Reconfigured` and `ReconfigureFailed` events are
recorded on the object.

## How to change the configuration

Change the `SlurmCluster` resource and let the operator do the rest.

- Partitions: edit `partitionConfiguration`. With the structured type:

  ```yaml
  partitionConfiguration:
    configType: structured
    partitions:
      - name: main
        isAll: true
        config: "Default=YES PriorityTier=10 PreemptMode=OFF MaxTime=INFINITE State=UP"
      - name: low
        nodeSetRefs: ["worker"]
        config: "Default=NO PriorityTier=1 PreemptMode=REQUEUE GraceTime=120 State=UP"
  ```

- Any other `slurm.conf` option: put it into `customSlurmConfig`. For example, one `Licenses=` line
  adds your own licenses; it is included after the generated configuration and Slurm keeps only the
  last `Licenses=` line, so it must still list the ones Soperator defines (see [`active-checks.md`](active-checks.md)).
- `cgroup.conf` and SPANK plugins: `customCgroupConfig` and `plugStackConfig`.

If the `SlurmCluster` resource is itself produced by Helm, Flux or Terraform, change the values there.
Editing the resource directly works until the next sync, which restores it from the values.

## Accounting privacy

Set `privateData` in the accounting configuration to hide other users' accounting data:

```yaml
spec:
  slurmNodes:
    accounting:
      enabled: true
      slurmdbdConfig:
        privateData: jobs,usage,users
```

These settings apply to `slurmdbd.conf`:

- `jobs`: regular users can view their own jobs in `sacct`, including working directories and submit commands.
- `usage`: regular users can view their own usage in `sreport`.
- `users`: regular users can view their own user record and related associations in `sacctmgr`.

Root and users with `AdminLevel=Operator` or `Admin` keep their normal accounting access.
Account coordinators can view jobs and associations for their accounts. With `users` enabled, they still see only
their own record when listing users. See the [SlurmDBD PrivateData documentation](https://slurm.schedmd.com/slurmdbd.conf.html#OPT_PrivateData).

Every user needs a matching user record and association in the accounting database. A Slurm administrator can add one,
using an existing account and the actual Slurm cluster name:

```bash
sacctmgr add user name=alice account=my-account cluster=my-cluster
```

The Linux user name must match the name in the accounting database, and its UID must be the same across Slurm components.
Soperator does not create these records or enable `AccountingStorageEnforce`. Jobs may run without a user record,
but private accounting queries will return no data for that user. Adding a user does not repair missing associations
for jobs already recorded without them.

The accounting container mounts the jail read-only and uses its `/etc/passwd` and `/etc/group` files to resolve local users.
When SSSD is enabled for the controller, accounting uses the same SSSD settings to resolve LDAP users; see
[SSSD support](sssd.md). Without `privateData`, the default accounting visibility stays unchanged.

This setting does not hide live job data in `squeue`. `PrivateData` in `slurm.conf` is separate and is not configured here.

## What is not persistent

Slurm offers several ways to change its configuration at runtime, and Soperator adds a few layers on top.
From the least to the most durable:

1. `scontrol create`, `scontrol update` and `scontrol delete` applied to partitions, and
   `scontrol update NodeName=... ` applied to `Features`, `Gres` or `Weight`. These changes live only
   in slurmctld memory. They are lost on `scontrol reconfigure`, which the sconfigcontroller triggers
   on any configuration change, and on a slurmctld restart. Node state (`drain`, `resume`),
   reservations and jobs are different: Slurm keeps them in `StateSaveLocation` and they survive
   restarts.
2. Editing files under `/etc/slurm` inside the jail. The edit survives daemon restarts, but the next
   sconfigcontroller reconcile rewrites the whole group of files. That reconcile can be triggered by
   something unrelated to your edit, for example a replaced worker node that changes the topology.
3. Editing the `<cluster>-slurm-configs` ConfigMap. The next `SlurmCluster` reconcile renders it again
   from the spec.
4. Editing the `SlurmCluster` resource when it is managed by Helm, Flux or Terraform. The next sync
   restores it from the values.

The first case is the easiest to get wrong, because the change looks applied until the next
reconfigure. A partition created with `scontrol` disappears from `slurm.conf` at that moment, and
jobs submitted to it stay in the queue without a partition to run in until it is added to the
`SlurmCluster` spec.

`scontrol show config` and `scontrol show partition` only show what slurmctld holds in memory right
now and say nothing about where it came from. To confirm that a change is permanent, look at the
`SlurmCluster` spec or at the values that produce it.

To make this visible, `scontrol` inside the jail is a thin wrapper around the real binary
(`/usr/bin/scontrol.real`). When the arguments describe one of the changes from the first case, it
prints a warning to stderr and then runs the command unchanged: stdout and the exit code are those of
the real `scontrol`. The warning is printed for scripts and AI agents as well, since they run such
commands on behalf of users. Automation that parses stderr of these commands can set
`SOPERATOR_SCONTROL_QUIET=1` in its environment to suppress it.
