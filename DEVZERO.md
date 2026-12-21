# DevZero fork of Liqo

Branch `dz/v1.3` is Liqo v1.3.0 plus the patches DevZero's edge compute needs. Fork releases are tagged
`v1.3.0-dz.N`; the `DevZero fork images` workflow publishes `ghcr.io/devzero-inc/liqo/{virtual-kubelet,webhook}`.

| Patch | Component | Upstream? |
| --- | --- | --- |
| Keep `MatchFields` when merging node selectors (`pkg/utils/nodeUtils.go`), so DaemonSet pods keep their node pin | webhook | Yes, bug fix |
| `--allow-host-namespaces`: pass `hostNetwork`, `hostPID`, `hostIPC` through to remote pods | virtual-kubelet | Opt-in flag |
| Annotate each local pod with its remote copy's UID (`offloading.liqo.io/remote-pod-uid`) | virtual-kubelet | Possibly |
| Annotate each local pod with its remote copy's machine address (`offloading.liqo.io/remote-host-ip`, the remote pod's `status.hostIP`; removed while unknown, never the virtual kubelet's address), so tunr's agents pull checkpoints over the direct path | virtual-kubelet | Possibly |
| `patchNode` patches against the live Node and never stores a failed Patch's empty result (stale-cache patches wiped Nodes that Karpenter had changed) | virtual-kubelet | Yes, bug fix |
| Node capacity and allocatable are replaced from the VirtualNode quota, not merged into, so a resource the quota drops (an edge machine whose `nvidia.com/gpu` is gone) leaves the Node | virtual-kubelet | Yes, bug fix |
| The labels and taints copied from the VirtualNode are recorded on the Node (`offloading.liqo.io/applied-labels`, `offloading.liqo.io/applied-taints`) and reconciled before the node controller starts (a startup failure other than a missing Node stops the virtual kubelet), so one the VirtualNode dropped while the virtual kubelet was restarting is removed; labels and taints nobody recorded (kubelet-standard, Liqo's own, added by hand, or on a Node from before this patch) are never removed | virtual-kubelet | Yes, bug fix |

Only virtual nodes pinned to a single edge machine run with `--allow-host-namespaces`.

## Installing Liqo for edge compute

Install Liqo with **full masquerade off** on the main cluster and on every edge cluster:

```bash
liqoctl install eks ... --set networking.fabric.config.fullMasquerade=false
```

`liqoctl install eks` sets `networking.fabric.config.fullMasquerade: true` (the chart default is `false`). With it on,
the fabric source-NATs all traffic between the clusters' pods to the first IP of the sending cluster's external CIDR,
so a server sees that address instead of its client's pod IP. A TCP connection that tunr's live migration restores
in the other cluster then no longer matches its peer's socket and is reset. With it off, the DevZero Phase 3 gate
(2026-12-17) kept one connection alive through a migration in each direction between two EKS clusters.

For an existing install, `helm upgrade` the `liqo` release with the same value, or `liqoctl install` again with the
flag. tunr's edge controller never changes Liqo. It reads `--fabric-full-masquerade-enabled` on the
`liqo-controller-manager` Deployment in both clusters, and keeps the EdgeCluster's `PodSourceIPsPreserved` and `Ready`
conditions false while either cluster has it on.

The fork leaves the `liqoctl install eks` default alone. It publishes no `liqoctl` build, so changing the default
here would not reach anyone installing Liqo.
