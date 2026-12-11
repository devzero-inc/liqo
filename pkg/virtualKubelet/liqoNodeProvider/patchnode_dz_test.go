// Copyright 2019-2026 The Liqo Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package liqonodeprovider

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// DevZero fork: patchNode must build its patch from the live Node, not the provider's cached copy, because Karpenter
// and the cloud node lifecycle change the Node behind the virtual kubelet's back.
func TestPatchNodeUsesTheLiveNode(t *testing.T) {
	cached := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "edge-1", Labels: map[string]string{"a": "1"}},
		Spec: corev1.NodeSpec{Taints: []corev1.Taint{
			{Key: "karpenter.sh/unregistered", Effect: corev1.TaintEffectNoExecute},
			{Key: "virtual-node.liqo.io/not-allowed", Value: "true", Effect: corev1.TaintEffectNoExecute},
		}},
	}
	// Karpenter already removed the unregistered taint and added its own label.
	live := cached.DeepCopy()
	live.Spec.Taints = live.Spec.Taints[1:]
	live.Labels["karpenter.sh/registered"] = "true"

	client := fake.NewClientset(live)
	p := &LiqoNodeProvider{localClient: client, node: cached}

	err := p.patchNode(context.Background(), func(n *corev1.Node) error {
		n.Labels["b"] = "2"
		return nil
	})
	if err != nil {
		t.Fatalf("patchNode: %v", err)
	}
	got, _ := client.CoreV1().Nodes().Get(context.Background(), "edge-1", metav1.GetOptions{})
	if got.Labels["karpenter.sh/registered"] != "true" || got.Labels["b"] != "2" {
		t.Errorf("labels = %v, want Karpenter's label kept and b added", got.Labels)
	}
	if len(got.Spec.Taints) != 1 || got.Spec.Taints[0].Key != "virtual-node.liqo.io/not-allowed" {
		t.Errorf("taints = %v, want only the Liqo taint (the removed one must not come back)", got.Spec.Taints)
	}
	if p.node.Name != "edge-1" || p.node.Labels["b"] != "2" {
		t.Errorf("cached node = %v, want the patched Node", p.node)
	}
}

// A failed Patch must leave the provider's copy alone: assigning the empty result erased it and made every later
// update fail with "resource name may not be empty".
func TestPatchNodeKeepsTheCachedNodeWhenThePatchFails(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "edge-1", Labels: map[string]string{"a": "1"}}}
	client := fake.NewClientset(node.DeepCopy())
	client.PrependReactor("patch", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.Node{}, errors.New("conflict")
	})
	p := &LiqoNodeProvider{localClient: client, node: node}

	if err := p.patchNode(context.Background(), func(n *corev1.Node) error {
		n.Labels["b"] = "2"
		return nil
	}); err == nil {
		t.Fatal("patchNode succeeded, want the patch error")
	}
	if p.node == nil || p.node.Name != "edge-1" {
		t.Fatalf("cached node = %v, want it unchanged after a failed patch", p.node)
	}
}
