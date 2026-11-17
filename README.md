# Horizontal cluster-proportional-autoscaler container

[![Build Status](https://travis-ci.org/kubernetes-incubator/cluster-proportional-autoscaler.png)](https://travis-ci.org/kubernetes-incubator/cluster-proportional-autoscaler)
[![Go Report Card](https://goreportcard.com/badge/github.com/kubernetes-incubator/cluster-proportional-autoscaler)](https://goreportcard.com/report/github.com/kubernetes-incubator/cluster-proportional-autoscaler)

## Overview

This container image watches over the number of schedulable nodes and cores of the cluster and resizes
the number of replicas for the required resource. This functionality may be desirable for applications
that need to be autoscaled with the size of the cluster, such as DNS and other services that scale
with the number of nodes/pods in the cluster.

Usage of cluster-proportional-autoscaler:

```
      --alsologtostderr[=false]: log to standard error as well as files
      --configmap="": ConfigMap containing our scaling parameters.
      --default-params=map[]: Default parameters(JSON format) for auto-scaling. Will create/re-create a ConfigMap with this default params if ConfigMap is not present.
      --log-backtrace-at=:0: when logging hits line file:N, emit a stack trace
      --log-dir="": If non-empty, write log files in this directory
      --logtostderr[=false]: log to standard error instead of files
      --namespace="": Namespace for all operations, fallback to the namespace of this autoscaler(through MY_POD_NAMESPACE env) if not specified.
      --poll-period-seconds=10: The time, in seconds, to check cluster status and perform autoscale.
      --scale-optimized-mode[=false]: Stream node LIST (resourceVersion=0) and WATCH protobuf responses keeping only {unschedulable, ready, milliCPU} per node instead of a Node informer cache, reducing memory usage on large clusters.
      --stderrthreshold=2: logs at or above this threshold go to stderr
      --target="": Targets to scale. In format: 'deployment/*,replicationcontroller/*,replicaset/*' (not case sensitive, comma delimiter supported).
      --v=0: log level for V logs
      --version[=false]: Print the version and exit.
      --vmodule=: comma-separated list of pattern=N settings for file-filtered logging
      --nodelabels=: NodeLabels for filtering search of nodes and its cpus by LabelSelectors. Input format is a comma separated list of keyN=valueN LabelSelectors. Usage example: --nodelabels=label1=value1,label2=value2.
      --max-sync-failures=[0]: Number of consecutive polling failures before exiting. Default value of 0 will allow for unlimited retries.
      --healthz-bind-address=: IP address for the /healthz and /last-poll HTTP endpoints (empty binds all interfaces).
      --healthz-port=8080: Port for the /healthz and /last-poll HTTP endpoints (set to 0 to disable).
      --leader-elect[=false]: Enable Lease-based leader election (coordination.k8s.io/v1) so standby replicas remain idle without starting informers or polling.
      --leader-elect-resource-name="": Name of the Lease object used for leader election (defaults to --configmap).
      --leader-elect-resource-namespace="": Namespace of the Lease object used for leader election (defaults to --namespace).
      --leader-elect-lease-duration=15s: Duration that non-leader candidates will wait before forcing acquisition of the leader lease.
      --leader-elect-renew-deadline=10s: Duration that the acting leader will retry refreshing leadership before giving up.
      --leader-elect-retry-period=2s: Duration the LeaderElector clients should wait between tries of actions.
      --scale-down-stabilization-window-seconds=0: Sliding window duration in seconds to stabilize scale-down recommendations (0 disables stabilization). Scales to 0 immediately when there are 0 nodes and the recommended replica count is 0.
```

## Running out-of-cluster
The cluster proportional autoscaler is designed to run as a Pod, where it picks up credentiasl from the in-cluster
serivice account. For local development, testing or running on a host that has a kubeconfig, pass `--kubeconfig` to 
instruct cluster propportional autoscaler to use kubeconfig.

```sh
./cluster-proportional-autoscaler \
  --kubeconfig=$HOME/.kube/config \
  --configmap=my-autoscaler \
  --target=deployment/my-deployment \
  --namespace=kube-system \
  --logtostderr
```

## Installation with helm

Add the cluster-proportional-autoscaler Helm repository:
```sh
helm repo add cluster-proportional-autoscaler https://kubernetes-sigs.github.io/cluster-proportional-autoscaler
helm repo update
```

Then install a release using the chart.  The [charts default values file](charts/cluster-proportional-autoscaler/values.yaml) provides some commented out examples for setting some of the values.  There are several required values, but helm should fail with messages that indicate which value is missing.
```sh
helm upgrade --install cluster-proportional-autoscaler \
    cluster-proportional-autoscaler/cluster-proportional-autoscaler --values <<name_of_your_values_file>>.yaml
```

## Examples

Please try out the examples in [the examples folder](examples/).

## Implementation Details

The code in this module is a Kubernetes Golang API client that, using the default service account credentials
available to Golang clients running inside pods, it connects to the API server and polls for the number of nodes
and cores in the cluster.

The scaling parameters and data points are provided via a ConfigMap to the autoscaler and it refreshes its
parameters table every poll interval to be up to date with the latest desired scaling parameters.

### Calculation of number of replicas

The desired number of replicas is computed by using the number of cores and nodes as input of the chosen controller.

This may be later extended to more complex interpolation or exponential scaling schemes
but it currently supports `linear` and `ladder` modes.

## Control patterns and ConfigMap formats

The ConfigMap provides the configuration parameters, allowing on-the-fly changes(including control mode) without
rebuilding or restarting the scaler containers/pods.

Currently the two supported ConfigMap control mode keys are `ladder` and `linear`.

Optional metadata keys can also be set on the ConfigMap:
- `updateMode`: Set to `"Off"` to pause scaling reconciliation without deleting the ConfigMap (other keys in the ConfigMap are ignored while paused), or `"Auto"` (default) to reconcile replicas normally.
- `useDefaults`: Set to `"false"` (default when omitted) to use `linear`/`ladder` from the ConfigMap, or `"true"` to evaluate `--default-params` instead. Precedence: when `useDefaults` is `"true"`, `--default-params` takes precedence over any `linear` or `ladder` key in the ConfigMap (a warning is logged once per ConfigMap version if the ConfigMap's `linear`/`ladder` differs from `--default-params`). Set `useDefaults` to `"false"` or remove it to apply custom `linear`/`ladder` parameters.

### Linear Mode

Parameters in ConfigMap must be JSON and use `linear` as key. The sub-keys as below indicates:

```
data:
  linear: |-
    {
      "coresPerReplica": 2,
      "nodesPerReplica": 1,
      "min": 1,
      "max": 100,
      "preventSinglePointFailure": true,
      "includeUnschedulableNodes": true
    }
```

The equation of linear control mode as below:
```
replicas = max( ceil( cores * 1/coresPerReplica ) , ceil( nodes * 1/nodesPerReplica ) )
replicas = min(replicas, max)
replicas = max(replicas, min)
```

When `preventSinglePointFailure` is set to `true`, controller ensures at least 2 replicas
if there are more than one node.

For instance, given a cluster has 4 nodes and 13 cores. With above parameters, each replica could take care of 1 node.
So we need `4 / 1 = 4` replicas to take care of all 4 nodes. And each replica could take care of 2 cores. We need `ceil(13 / 2) = 7`
replicas to take care of all 13 cores. Controller will choose the greater one, which is `7` here, as the result.

When `includeUnschedulableNodes` is set to `true`, the replicas will scale based on the total number of nodes.
Otherwise, the replicas will only scale based on the number of schedulable nodes (i.e., cordoned and draining nodes are
excluded.)

Either one of the `coresPerReplica` or `nodesPerReplica` could be omitted. All of  `min`, `max`,
`preventSinglePointFailure` and `includeUnschedulableNodes` are optional. If not set, `min` would be default to `1`,
`preventSinglePointFailure` will be default to `false` and `includeUnschedulableNodes` will be default to `false`.

Side notes:
- Both `coresPerReplica` and `nodesPerReplica` are float.
- The lowest replicas will be set to 1 when `min` is less than 1.

### Ladder Mode

Parameters in ConfigMap must be JSON and use `ladder` as key. The sub-keys as below indicates:

```
data:
  ladder: |-
    {
      "coresToReplicas":
      [
        [ 1, 1 ],
        [ 64, 3 ],
        [ 512, 5 ],
        [ 1024, 7 ],
        [ 2048, 10 ],
        [ 4096, 15 ]
      ],
      "nodesToReplicas":
      [
        [ 1, 1 ],
        [ 2, 2 ]
      ],
      "includeUnschedulableNodes": false
    }
```

The ladder controller gives out the desired replicas count by using a step function.
The step ladder function uses the datapoint for core and node scaling from the ConfigMap.
The lookup which yields the higher number of replicas will be used as the target scaling number.

For instance, given a cluster comes with `100` nodes and `400` cores and it is using above ConfigMap.
The replicas derived from "cores_to_replicas_map" would be `3` (because `64` < `400` < `512`).
The replicas derived from "nodes_to_replicas_map" would be `2` (because `100` > `2`).
And we would choose the larger one `3`.

When `includeUnschedulableNodes` is set to `true`, the replicas will scale based on total number of nodes or cores.
Otherwise, the replicas will only scale based on the number of schedulable nodes (i.e., cordoned and draining nodes are
excluded.)

Either one of the `coresToReplicas` or `nodesToReplicas` could be omitted. All elements in them should
be int. `includeUnschedulableNodes` will default to `false`.

Replicas can be set to 0 (unlike in linear mode).

Scaling to 0 replicas could be used to enable optional features as a cluster grows. For example, this
ladder would create a single replica once the cluster reaches six nodes.

```
data:
  ladder: |-
    {
      "nodesToReplicas":
      [
        [ 0, 0 ],
        [ 6, 1 ]
      ]
    }
```

## Multi-target support

This container provides the configuration parameters for defining the `target` on which the cluster-proportional-autoscaler
will apply the corresponding scaling control pattern.

The supported k8s workloads for scaling are `deployment`, `replicationcontroller` and `replicaset`.

A single cluster-proportional-autoscale is capable of handling multiple targets by setting the `--target` param.

***Note:*** the k8s workloads should be under the namespace configured from the `--namespace` flag.

```
    ...
    --target="deployment/first,deployment/second"
    ...
```

## Comparisons to the Horizontal Pod Autoscaler feature

The [Horizontal Pod Autoscaler](http://kubernetes.io/docs/user-guide/horizontal-pod-autoscaling/) is a top-level Kubernetes API resource. It is a closed feedback loop autoscaler which monitors CPU utilization of the pods and scales the number of replicas automatically. It requires the CPU resources to be defined for all containers in the target pods and also requires heapster to be running to provide CPU utilization metrics.

This horizontal cluster proportional autoscaler is a DIY container (because it is not a Kubernetes API resource) that provides a simple control loop that watches the cluster size and scales the target controller. The actual CPU or memory utilization of the target controller pods is not an input to the control loop, the sole inputs are number of schedulable cores and nodes in the cluster.
There is no requirement to run heapster and/or provide CPU resource limits as in HPAs.

The ConfigMap provides the operator with the ability to tune the replica scaling explicitly.

## Using NodeLabels

Nodelabels is an optional param to count only nodes and its cpus where the nodelabels exits. This is useful when nodeselector is used on the target pods controller so its needed to take account only the nodes tagged with the nodeselector labels to calculate the total replicas to scale. When the param is ignored then the cluster proportional autoscaler counts all schedulable nodes and its cpus.

## Leader Election

For active-standby high availability, run multiple replicas with `--leader-elect=true`. Only the replica holding the `coordination.k8s.io/v1` `Lease` (defaulting to `--configmap` in `--namespace`) initializes the Kubernetes client and runs the scaling loop, while standby replicas keep `/healthz` active and wait passively to acquire the lease.

When `--leader-elect=true` is enabled, grant the ServiceAccount `get`, `create`, and `update` permissions on `leases` in the lease namespace:

```yaml
- apiGroups: ["coordination.k8s.io"]
  resources: ["leases"]
  verbs: ["get", "create", "update"]
```

## Scale-down stabilization

Setting `--scale-down-stabilization-window-seconds` to a positive integer buffers replica recommendations over a sliding time window and applies the maximum recommendation seen within `[now - window, now]`. Scale-up recommendations take effect immediately, while scale-down recommendations wait until higher recommendations age out of the window. When the total node count (including unschedulable nodes) reaches `0` and the controller's raw recommendation is `0`, the stabilizer bypasses the window, clears buffered history, and scales to `0` immediately.
