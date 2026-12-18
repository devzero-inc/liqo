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

Only virtual nodes pinned to a single edge machine run with `--allow-host-namespaces`.
