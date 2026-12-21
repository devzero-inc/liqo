// Copyright 2019-2026 The Liqo Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package liqonodeprovider

import (
	"context"
	"encoding/json"
	gomaps "maps"
	"reflect"
	"strconv"

	"gomodules.xyz/jsonpatch/v2"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"

	liqov1beta1 "github.com/liqotech/liqo/apis/core/v1beta1"
	offloadingv1beta1 "github.com/liqotech/liqo/apis/offloading/v1beta1"
	"github.com/liqotech/liqo/pkg/consts"
	fcutils "github.com/liqotech/liqo/pkg/utils/foreigncluster"
	"github.com/liqotech/liqo/pkg/utils/maps"
	"github.com/liqotech/liqo/pkg/utils/slice"
)

func desiredVirtualNodeMetadata(
	virtualNode *offloadingv1beta1.VirtualNode,
) (labels, annotations map[string]string, taints []v1.Taint) {
	labels = gomaps.Clone(virtualNode.Spec.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	if len(virtualNode.Spec.StorageClasses) == 0 {
		labels[consts.StorageAvailableLabel] = "false"
	} else {
		labels[consts.StorageAvailableLabel] = "true"
	}

	annotations = gomaps.Clone(virtualNode.Spec.Annotations)
	if annotations == nil {
		annotations = map[string]string{}
	}

	taints = append([]v1.Taint{}, virtualNode.Spec.Taints...)
	taints = append(taints, v1.Taint{
		Key:    consts.VirtualNodeTolerationKey,
		Value:  strconv.FormatBool(true),
		Effect: v1.TaintEffectNoExecute,
	})

	return labels, annotations, taints
}

func (p *LiqoNodeProvider) applyVirtualNodeMetadata(virtualNode *offloadingv1beta1.VirtualNode) {
	labels, annotations, taints := desiredVirtualNodeMetadata(virtualNode)

	updatedLabels := maps.Sub(p.node.GetLabels(), p.lastAppliedLabels)
	p.node.Labels = maps.Merge(updatedLabels, labels)

	updatedAnnotations := maps.Sub(p.node.GetAnnotations(), p.lastAppliedAnnotations)
	p.node.Annotations = maps.Merge(updatedAnnotations, annotations)

	updatedTaints := slice.Sub(p.node.Spec.Taints, p.lastAppliedTaints)
	p.node.Spec.Taints = slice.Merge(updatedTaints, taints)

	// DevZero fork: a Node the node controller creates from this copy starts with the record of what was applied.
	writeLedger(p.node, AppliedLabelsAnnotKey, p.labelLedger(labels))
	writeLedger(p.node, AppliedTaintsAnnotKey, p.taintLedger(taints))

	p.lastAppliedLabels = labels
	p.lastAppliedAnnotations = annotations
	p.lastAppliedTaints = taints
}

// applyVirtualNodeStatus sets the Node's capacity and allocatable to the
// VirtualNode's resourceQuota.hard. The quota is their only source, so they
// are replaced rather than merged: a resource that leaves the quota (an edge
// machine that stops reporting nvidia.com/gpu) leaves the Node too, instead of
// being advertised to the scheduler forever.
func (p *LiqoNodeProvider) applyVirtualNodeStatus(virtualNode *offloadingv1beta1.VirtualNode) {
	p.node.Status.Capacity = v1.ResourceList{}
	p.node.Status.Allocatable = v1.ResourceList{}
	for key, value := range virtualNode.Spec.ResourceQuota.Hard {
		p.node.Status.Capacity[key] = value.DeepCopy()
		p.node.Status.Allocatable[key] = value.DeepCopy()
	}

	p.node.Status.Images = append([]v1.ContainerImage{}, virtualNode.Spec.Images...)
}

func (p *LiqoNodeProvider) applyForeignCluster(foreigncluster *liqov1beta1.ForeignCluster) {
	// Only trust Networking.Enabled once the FC controller has reconciled the status.
	// Before that, the field is a zero value and indistinguishable from "networking disabled".
	if foreigncluster.Status.ObservedGeneration > 0 {
		p.networkModuleEnabled = ptr.To(fcutils.IsNetworkingModuleEnabled(foreigncluster))
	}
	p.networkReady = fcutils.IsNetworkingEstablished(foreigncluster)
}

func (p *LiqoNodeProvider) recomputeNodeState() {
	// we assume the networking module to be enabled until confirmed otherwise (p.networkModuleEnabled == false),
	// to avoid transient states where the node is ready but the network condition is not set
	// because the ForeignCluster has not been observed yet.
	networkModuleEnabled := ptr.Deref(p.networkModuleEnabled, true)

	// we have to set the network condition if we have to check the network status and the network module is enabled
	shouldSetNetworkCond := p.checkNetworkStatus && networkModuleEnabled

	// check the network status only if we have to set the network condition, otherwise consider it ready
	networkReady := p.networkReady || !shouldSetNetworkCond

	resourcesReady := areResourcesReady(p.node.Status.Allocatable)
	UpdateNodeCondition(p.node, v1.NodeReady, nodeReadyStatus(resourcesReady && networkReady))
	UpdateNodeCondition(p.node, v1.NodeMemoryPressure, nodeMemoryPressureStatus(!resourcesReady))
	UpdateNodeCondition(p.node, v1.NodeDiskPressure, nodeDiskPressureStatus(!resourcesReady))
	UpdateNodeCondition(p.node, v1.NodePIDPressure, nodePIDPressureStatus(!resourcesReady))

	if shouldSetNetworkCond {
		UpdateNodeCondition(p.node, v1.NodeNetworkUnavailable, nodeNetworkUnavailableStatus(!networkReady))
	} else {
		deleteCondition(p.node, v1.NodeNetworkUnavailable)
	}

	p.node.Status.Addresses = []v1.NodeAddress{{Type: v1.NodeInternalIP, Address: p.nodeIP}}
}

// patchLabels sets labels on the Node and removes the labels the virtual kubelet applied earlier that labels no
// longer has. DevZero fork: what was applied is read from the Node's AppliedLabelsAnnotKey annotation as well as
// from memory, so a label dropped while the virtual kubelet was down is removed too. There is no in-memory
// short-circuit: every call checks the live Node, so the record is written even when nothing else changes.
func (p *LiqoNodeProvider) patchLabels(ctx context.Context, labels map[string]string) error {
	if labels == nil {
		labels = map[string]string{}
	}

	if err := p.patchNode(ctx, func(node *v1.Node) error {
		p.applyLabels(node, labels)
		return nil
	}); err != nil {
		klog.Error(err)
		return err
	}

	p.lastAppliedLabels = labels
	return nil
}

func (p *LiqoNodeProvider) patchAnnotations(ctx context.Context, annotations map[string]string) error {
	if reflect.DeepEqual(annotations, p.lastAppliedAnnotations) {
		return nil
	}
	if annotations == nil {
		annotations = map[string]string{}
	}

	if err := p.patchNode(ctx, func(node *v1.Node) error {
		nodeAnnotations := node.GetAnnotations()
		nodeAnnotations = maps.Sub(nodeAnnotations, p.lastAppliedAnnotations)
		nodeAnnotations = maps.Merge(nodeAnnotations, annotations)
		node.Annotations = nodeAnnotations
		return nil
	}); err != nil {
		klog.Error(err)
		return err
	}

	p.lastAppliedAnnotations = annotations
	return nil
}

// patchTaints sets taints on the Node and removes the taints the virtual kubelet applied earlier that taints no
// longer has. DevZero fork: what was applied is read from the Node's AppliedTaintsAnnotKey annotation as well as
// from memory, so a taint dropped while the virtual kubelet was down is removed too.
func (p *LiqoNodeProvider) patchTaints(ctx context.Context, taints []v1.Taint) error {
	if taints == nil {
		taints = []v1.Taint{}
	}

	if err := p.patchNode(ctx, func(node *v1.Node) error {
		p.applyTaints(node, taints)
		return nil
	}); err != nil {
		klog.Error(err)
		return err
	}

	p.lastAppliedTaints = taints
	return nil
}

// patchNode patches the controlled node applying the provided function.
func (p *LiqoNodeProvider) patchNode(ctx context.Context, changeFunc func(node *v1.Node) error) error {
	// DevZero fork: base the patch on the live Node. Other controllers (Karpenter, the cloud node lifecycle) change its
	// labels and taints, and an index-based JSON patch computed against a stale copy fails or edits the wrong element.
	live, err := p.localClient.CoreV1().Nodes().Get(ctx, p.node.Name, metav1.GetOptions{})
	if err != nil {
		klog.Error(err)
		return err
	}
	original, err := json.Marshal(live)
	if err != nil {
		klog.Error(err)
		return err
	}

	newNode := live.DeepCopy()
	err = changeFunc(newNode)
	if err != nil {
		klog.Error(err)
		return err
	}

	target, err := json.Marshal(newNode)
	if err != nil {
		klog.Error(err)
		return err
	}

	ops, err := jsonpatch.CreatePatch(original, target)
	if err != nil {
		klog.Error(err)
		return err
	}

	if len(ops) == 0 {
		// this avoids an empty patch of the node
		p.node = newNode
		return nil
	}

	bytes, err := json.Marshal(ops)
	if err != nil {
		klog.Error(err)
		return err
	}

	// Never assign the result before checking the error: a failed Patch returns an empty Node, which would erase the
	// provider's copy and make every later update fail with "resource name may not be empty".
	patched, err := p.localClient.CoreV1().Nodes().Patch(ctx,
		p.node.Name, types.JSONPatchType, bytes, metav1.PatchOptions{})
	if err != nil {
		klog.Error(err)
		return err
	}
	p.node = patched

	return nil
}
