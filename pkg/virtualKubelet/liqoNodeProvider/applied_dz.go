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

// DevZero fork: the virtual kubelet records on the Node itself which labels and taints it copied there from the
// VirtualNode. The in-memory record (lastAppliedLabels, lastAppliedTaints) dies with the pod, so a label or taint
// removed from the VirtualNode while the virtual kubelet was restarting used to stay on the Node forever, and keep
// steering pods to or away from it.

import (
	"context"
	"encoding/json"
	gomaps "maps"
	"slices"
	"sort"

	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
)

const (
	// AppliedLabelsAnnotKey lists, as a JSON array, the keys of the Node labels the virtual kubelet copied from the
	// VirtualNode. Only these are ever removed when the VirtualNode drops them.
	AppliedLabelsAnnotKey = "offloading.liqo.io/applied-labels"
	// AppliedTaintsAnnotKey lists, as a JSON array of "key:effect", the Node taints the virtual kubelet copied from
	// the VirtualNode. Only these are ever removed when the VirtualNode drops them.
	AppliedTaintsAnnotKey = "offloading.liqo.io/applied-taints"
)

// recordBaseMetadata remembers the labels and taints of the Node template, before any VirtualNode is applied.
func (p *LiqoNodeProvider) recordBaseMetadata() {
	p.baseLabelKeys = map[string]struct{}{}
	for k := range p.node.Labels {
		p.baseLabelKeys[k] = struct{}{}
	}
	p.baseTaintIDs = map[string]struct{}{}
	for i := range p.node.Spec.Taints {
		p.baseTaintIDs[taintID(&p.node.Spec.Taints[i])] = struct{}{}
	}
}

// taintID identifies a taint the way the API server does: a Node may carry one taint per key and effect.
func taintID(t *v1.Taint) string {
	return t.Key + ":" + string(t.Effect)
}

// readLedger returns the entries recorded under key on the Node. A missing or unreadable annotation proves nothing,
// so it yields no entries and nothing is removed on its account.
func readLedger(annotations map[string]string, key string) map[string]struct{} {
	owned := map[string]struct{}{}
	raw, ok := annotations[key]
	if !ok {
		return owned
	}
	var entries []string
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		klog.Warningf("ignoring unreadable annotation %s=%q: %v", key, raw, err)
		return owned
	}
	for _, e := range entries {
		owned[e] = struct{}{}
	}
	return owned
}

// writeLedger records entries under key, sorted so that an unchanged set produces no patch.
func writeLedger(node *v1.Node, key string, entries []string) {
	sort.Strings(entries)
	raw, err := json.Marshal(entries)
	if err != nil {
		// A []string always marshals.
		panic(err)
	}
	annotations := gomaps.Clone(node.Annotations)
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[key] = string(raw)
	node.Annotations = annotations
}

// labelLedger returns the label keys to record: the desired ones, minus those the virtual kubelet sets on every Node
// it creates (kubelet-standard and Liqo's own), which are never removed.
func (p *LiqoNodeProvider) labelLedger(labels map[string]string) []string {
	entries := make([]string, 0, len(labels))
	for k := range labels {
		if _, base := p.baseLabelKeys[k]; !base {
			entries = append(entries, k)
		}
	}
	return entries
}

// taintLedger returns the taint IDs to record: the desired ones, minus Liqo's own virtual-node taint.
func (p *LiqoNodeProvider) taintLedger(taints []v1.Taint) []string {
	entries := make([]string, 0, len(taints))
	for i := range taints {
		id := taintID(&taints[i])
		if _, base := p.baseTaintIDs[id]; !base && !slices.Contains(entries, id) {
			entries = append(entries, id)
		}
	}
	return entries
}

// applyLabels sets labels on node and removes the ones the virtual kubelet applied before (recorded on the Node, or
// in memory in this process) that labels no longer has. Labels nobody recorded are left alone.
func (p *LiqoNodeProvider) applyLabels(node *v1.Node, labels map[string]string) {
	owned := readLedger(node.Annotations, AppliedLabelsAnnotKey)
	for k := range p.lastAppliedLabels {
		owned[k] = struct{}{}
	}

	nodeLabels := gomaps.Clone(node.Labels)
	if nodeLabels == nil {
		nodeLabels = map[string]string{}
	}
	for k := range owned {
		_, wanted := labels[k]
		_, base := p.baseLabelKeys[k]
		if !wanted && !base {
			delete(nodeLabels, k)
		}
	}
	gomaps.Copy(nodeLabels, labels)
	node.Labels = nodeLabels

	writeLedger(node, AppliedLabelsAnnotKey, p.labelLedger(labels))
}

// applyTaints sets taints on node and removes the ones the virtual kubelet applied before that taints no longer has.
// Taints keep their order, and a live taint equal to a desired one is kept as is, so an unchanged set patches nothing.
func (p *LiqoNodeProvider) applyTaints(node *v1.Node, taints []v1.Taint) {
	owned := readLedger(node.Annotations, AppliedTaintsAnnotKey)
	for i := range p.lastAppliedTaints {
		owned[taintID(&p.lastAppliedTaints[i])] = struct{}{}
	}

	wanted := map[string]v1.Taint{}
	for i := range taints {
		if _, dup := wanted[taintID(&taints[i])]; !dup {
			wanted[taintID(&taints[i])] = taints[i]
		}
	}

	placed := map[string]struct{}{}
	result := make([]v1.Taint, 0, len(node.Spec.Taints)+len(taints))
	for i := range node.Spec.Taints {
		live := node.Spec.Taints[i]
		id := taintID(&live)
		if want, ok := wanted[id]; ok {
			if _, done := placed[id]; done {
				continue
			}
			placed[id] = struct{}{}
			if live.Value == want.Value {
				result = append(result, live)
			} else {
				result = append(result, want)
			}
			continue
		}
		_, isOwned := owned[id]
		_, base := p.baseTaintIDs[id]
		if isOwned && !base {
			continue
		}
		result = append(result, live)
	}
	for i := range taints {
		id := taintID(&taints[i])
		if _, done := placed[id]; !done {
			placed[id] = struct{}{}
			result = append(result, taints[i])
		}
	}
	node.Spec.Taints = result

	writeLedger(node, AppliedTaintsAnnotKey, p.taintLedger(taints))
}

// reconcileAppliedMetadata applies the VirtualNode labels and taints the provider was hydrated with to the live
// Node, before the node controller first writes it, and removes the ones a previous run applied that the VirtualNode
// no longer has. Running it before the node controller also hands that controller the live labels, so its
// three-way status patch does not strip labels someone else added to the Node.
func (p *LiqoNodeProvider) reconcileAppliedMetadata(ctx context.Context) {
	if !p.hydratedFromVirtualNode {
		return
	}
	p.updateMutex.Lock()
	defer p.updateMutex.Unlock()

	// patchNode replaces p.node with the live Node; the hydrated status is newer than the live one.
	status := p.node.Status.DeepCopy()
	labels := gomaps.Clone(p.lastAppliedLabels)
	taints := slices.Clone(p.lastAppliedTaints)
	err := retry.OnError(retry.DefaultBackoff, func(err error) bool { return !apierrors.IsNotFound(err) }, func() error {
		if err := p.patchLabels(ctx, labels); err != nil {
			return err
		}
		return p.patchTaints(ctx, taints)
	})
	p.node.Status = *status

	switch {
	case apierrors.IsNotFound(err):
		klog.Info("node not registered yet: it is created with the VirtualNode labels and taints")
	case err != nil:
		klog.Errorf("failed to reconcile the node labels and taints at startup: %v", err)
	}
}
