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
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	offloadingv1beta1 "github.com/liqotech/liqo/apis/offloading/v1beta1"
	"github.com/liqotech/liqo/pkg/consts"
)

const (
	edgeNode  = "edge-1"
	gpuLabel  = "nvidia.com/gpu.product"
	gpuMemory = "nvidia.com/gpu.memory"
	handLabel = "team.example.com/owner"
	gpuTaint  = "nvidia.com/gpu"
	handTaint = "maintenance.example.com/drain"
)

// newRestartedProvider builds a provider the way NewLiqoNodeProvider does, as a freshly started virtual kubelet with
// no memory of earlier runs, hydrated from virtualNode.
func newRestartedProvider(client *fake.Clientset, virtualNode *offloadingv1beta1.VirtualNode) *LiqoNodeProvider {
	p := &LiqoNodeProvider{
		localClient:       client,
		node:              node(&InitConfig{NodeName: edgeNode, RemoteClusterID: "remote"}),
		lastAppliedLabels: map[string]string{},
	}
	p.recordBaseMetadata()
	p.hydrate(nil, virtualNode)
	return p
}

func edgeVirtualNode(labels map[string]string, taints ...corev1.Taint) *offloadingv1beta1.VirtualNode {
	return &offloadingv1beta1.VirtualNode{Spec: offloadingv1beta1.VirtualNodeSpec{Labels: labels, Taints: taints}}
}

func liqoTaint() corev1.Taint {
	return corev1.Taint{Key: consts.VirtualNodeTolerationKey, Value: "true", Effect: corev1.TaintEffectNoExecute}
}

func getNode(t *testing.T, client *fake.Clientset) *corev1.Node {
	t.Helper()
	n, err := client.CoreV1().Nodes().Get(context.Background(), edgeNode, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	return n
}

func hasTaint(n *corev1.Node, key string, effect corev1.TaintEffect) bool {
	return slices.ContainsFunc(n.Spec.Taints, func(t corev1.Taint) bool { return t.Key == key && t.Effect == effect })
}

// A GPU label and taint the VirtualNode dropped while the virtual kubelet was restarting leave the Node on startup:
// the fresh process knows they were applied from the Node's annotations. Labels and taints added by hand, the
// kubelet-standard labels, and Liqo's own taint stay.
func TestRestartRemovesWhatTheVirtualNodeDropped(t *testing.T) {
	existing := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: edgeNode,
			Labels: map[string]string{
				corev1.LabelHostname: edgeNode,
				gpuLabel:             "NVIDIA-B200",
				gpuMemory:            "183359",
				handLabel:            "ml-platform",
			},
			Annotations: map[string]string{
				AppliedLabelsAnnotKey: `["` + gpuLabel + `","` + gpuMemory + `","` + consts.StorageAvailableLabel + `"]`,
				AppliedTaintsAnnotKey: `["` + gpuTaint + `:NoSchedule"]`,
			},
		},
		Spec: corev1.NodeSpec{Taints: []corev1.Taint{
			{Key: handTaint, Effect: corev1.TaintEffectNoSchedule},
			{Key: gpuTaint, Value: "present", Effect: corev1.TaintEffectNoSchedule},
			liqoTaint(),
		}},
	}
	client := fake.NewClientset(existing)

	// The machine lost its GPUs: the VirtualNode now has neither the GPU labels nor the GPU taint.
	p := newRestartedProvider(client, edgeVirtualNode(map[string]string{"topology.kubernetes.io/zone": "edge-a"}))
	if err := p.ReconcileAppliedMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}

	got := getNode(t, client)
	for _, gone := range []string{gpuLabel, gpuMemory} {
		if _, ok := got.Labels[gone]; ok {
			t.Errorf("label %s still on the Node after the VirtualNode dropped it: %v", gone, got.Labels)
		}
	}
	for k, v := range map[string]string{
		corev1.LabelHostname:          edgeNode,
		handLabel:                     "ml-platform",
		"topology.kubernetes.io/zone": "edge-a",
		consts.StorageAvailableLabel:  "false",
	} {
		if got.Labels[k] != v {
			t.Errorf("label %s = %q, want %q (labels %v)", k, got.Labels[k], v, got.Labels)
		}
	}
	if hasTaint(got, gpuTaint, corev1.TaintEffectNoSchedule) {
		t.Errorf("GPU taint still on the Node after the VirtualNode dropped it: %v", got.Spec.Taints)
	}
	if !hasTaint(got, handTaint, corev1.TaintEffectNoSchedule) {
		t.Errorf("hand-added taint removed: %v", got.Spec.Taints)
	}
	if !hasTaint(got, consts.VirtualNodeTolerationKey, corev1.TaintEffectNoExecute) {
		t.Errorf("Liqo's virtual-node taint removed: %v", got.Spec.Taints)
	}

	wantLabels := `["` + consts.StorageAvailableLabel + `","topology.kubernetes.io/zone"]`
	if a := got.Annotations[AppliedLabelsAnnotKey]; a != wantLabels {
		t.Errorf("%s = %s, want %s", AppliedLabelsAnnotKey, a, wantLabels)
	}
	if a := got.Annotations[AppliedTaintsAnnotKey]; a != `[]` {
		t.Errorf("%s = %s, want [] (Liqo's own taint is not recorded)", AppliedTaintsAnnotKey, a)
	}

	// The hydrated status survives the startup patch: the node controller publishes it next.
	if p.node.Status.NodeInfo.Architecture == "" || p.node.Labels[handLabel] != "ml-platform" {
		t.Errorf("provider node = %+v, want the hydrated status and the live labels", p.node)
	}
}

// A Node written by a virtual kubelet without this patch has no record. Nothing on it can be proven to come from
// the VirtualNode, so nothing is removed; from then on the record exists and a later drop is removed.
func TestUpgradeWithoutRecordRemovesNothing(t *testing.T) {
	existing := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: edgeNode, Labels: map[string]string{
			gpuLabel:  "NVIDIA-B200",
			handLabel: "ml-platform",
		}},
		Spec: corev1.NodeSpec{Taints: []corev1.Taint{
			{Key: gpuTaint, Value: "present", Effect: corev1.TaintEffectNoSchedule},
			liqoTaint(),
		}},
	}
	client := fake.NewClientset(existing)

	gpu := corev1.Taint{Key: "edge.devzero.io/gpu-pool", Value: "b200", Effect: corev1.TaintEffectNoSchedule}
	p := newRestartedProvider(client, edgeVirtualNode(map[string]string{gpuMemory: "183359"}, gpu))
	if err := p.ReconcileAppliedMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}

	got := getNode(t, client)
	if got.Labels[gpuLabel] != "NVIDIA-B200" || got.Labels[handLabel] != "ml-platform" {
		t.Errorf("labels = %v, want the unrecorded labels kept", got.Labels)
	}
	if !hasTaint(got, gpuTaint, corev1.TaintEffectNoSchedule) {
		t.Errorf("taints = %v, want the unrecorded taint kept", got.Spec.Taints)
	}
	if got.Labels[gpuMemory] != "183359" || !hasTaint(got, gpu.Key, gpu.Effect) {
		t.Errorf("node = %v %v, want the VirtualNode's label and taint applied", got.Labels, got.Spec.Taints)
	}

	// Next run: the VirtualNode drops what this run applied; the record proves it, so it goes.
	p = newRestartedProvider(client, edgeVirtualNode(nil))
	if err := p.ReconcileAppliedMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}

	got = getNode(t, client)
	if _, ok := got.Labels[gpuMemory]; ok {
		t.Errorf("labels = %v, want %s removed once recorded", got.Labels, gpuMemory)
	}
	if hasTaint(got, gpu.Key, gpu.Effect) {
		t.Errorf("taints = %v, want %s removed once recorded", got.Spec.Taints, gpu.Key)
	}
	if got.Labels[gpuLabel] != "NVIDIA-B200" || !hasTaint(got, gpuTaint, corev1.TaintEffectNoSchedule) {
		t.Errorf("node = %v %v, want the never-recorded label and taint still kept", got.Labels, got.Spec.Taints)
	}
}

// While running, labels and taints added to the Node by hand survive VirtualNode updates, a taint whose value
// changes is replaced rather than duplicated, and an unchanged VirtualNode patches nothing.
func TestUpdatesKeepHandAddedLabelsAndTaints(t *testing.T) {
	client := fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: edgeNode}})
	p := newRestartedProvider(client, edgeVirtualNode(nil))
	ctx := context.Background()

	gpu := corev1.Taint{Key: gpuTaint, Value: "b200", Effect: corev1.TaintEffectNoSchedule}
	if err := p.patchLabels(ctx, map[string]string{gpuLabel: "NVIDIA-B200"}); err != nil {
		t.Fatal(err)
	}
	if err := p.patchTaints(ctx, []corev1.Taint{gpu}); err != nil {
		t.Fatal(err)
	}

	hand := getNode(t, client)
	hand.Labels[handLabel] = "ml-platform"
	hand.Spec.Taints = append(hand.Spec.Taints, corev1.Taint{Key: handTaint, Effect: corev1.TaintEffectNoExecute})
	if _, err := client.CoreV1().Nodes().Update(ctx, hand, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	gpu.Value = "h100"
	if err := p.patchLabels(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if err := p.patchTaints(ctx, []corev1.Taint{gpu}); err != nil {
		t.Fatal(err)
	}

	got := getNode(t, client)
	if _, ok := got.Labels[gpuLabel]; ok || got.Labels[handLabel] != "ml-platform" {
		t.Errorf("labels = %v, want the GPU label gone and the hand-added one kept", got.Labels)
	}
	if len(got.Spec.Taints) != 2 || got.Spec.Taints[0] != gpu || got.Spec.Taints[1].Key != handTaint {
		t.Errorf("taints = %v, want [%v, %s]", got.Spec.Taints, gpu, handTaint)
	}

	client.ClearActions()
	if err := p.patchLabels(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if err := p.patchTaints(ctx, []corev1.Taint{gpu}); err != nil {
		t.Fatal(err)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() == "patch" {
			t.Errorf("unchanged VirtualNode sent a patch: %v", a)
		}
	}
}

// Before the Node is registered there is nothing to reconcile: the node controller creates it from the hydrated
// copy, which already carries the record.
func TestStartupBeforeTheNodeExists(t *testing.T) {
	client := fake.NewClientset()
	p := newRestartedProvider(client, edgeVirtualNode(map[string]string{gpuLabel: "NVIDIA-B200"}))
	if err := p.ReconcileAppliedMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}

	want := `["` + gpuLabel + `","` + consts.StorageAvailableLabel + `"]`
	if a := p.node.Annotations[AppliedLabelsAnnotKey]; a != want {
		t.Errorf("hydrated %s = %s, want %s", AppliedLabelsAnnotKey, a, want)
	}
	if p.node.Labels[gpuLabel] != "NVIDIA-B200" {
		t.Errorf("hydrated labels = %v, want the VirtualNode's", p.node.Labels)
	}
}

// Startup carries the hydrated metadata (--node-extra-labels, --node-extra-annotations, VirtualNode annotations) onto
// the live Node it adopts, instead of dropping it with the in-memory copy.
func TestStartupKeepsTheHydratedMetadata(t *testing.T) {
	client := fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{
		Name: edgeNode, Labels: map[string]string{handLabel: "ml-platform"},
	}})
	p := &LiqoNodeProvider{
		localClient: client,
		node: node(&InitConfig{
			NodeName: edgeNode, RemoteClusterID: "remote",
			ExtraLabels:      map[string]string{"extra-label": "x"},
			ExtraAnnotations: map[string]string{"extra-annotation": "y"},
		}),
		lastAppliedLabels: map[string]string{},
	}
	p.recordBaseMetadata()
	vn := edgeVirtualNode(map[string]string{gpuLabel: "NVIDIA-B200"})
	vn.Spec.Annotations = map[string]string{"vn-annotation": "z"}
	p.hydrate(nil, vn)
	if err := p.ReconcileAppliedMetadata(context.Background()); err != nil {
		t.Fatal(err)
	}

	got := getNode(t, client)
	for k, v := range map[string]string{"extra-label": "x", gpuLabel: "NVIDIA-B200", handLabel: "ml-platform"} {
		if got.Labels[k] != v {
			t.Errorf("label %s = %q, want %q", k, got.Labels[k], v)
		}
	}
	for k, v := range map[string]string{"extra-annotation": "y", "vn-annotation": "z"} {
		if got.Annotations[k] != v {
			t.Errorf("annotation %s = %q, want %q", k, got.Annotations[k], v)
		}
	}
}

// A startup failure other than a missing Node is returned, so the virtual kubelet does not build the node controller
// from a copy that would strip labels it never applied. A permanent error is not retried.
func TestStartupReturnsPermanentErrors(t *testing.T) {
	client := fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: edgeNode}})
	gets := 0
	client.PrependReactor("get", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		gets++
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, edgeNode, nil)
	})
	p := newRestartedProvider(client, edgeVirtualNode(nil))

	if err := p.ReconcileAppliedMetadata(context.Background()); !apierrors.IsForbidden(err) {
		t.Fatalf("err = %v, want the Forbidden error", err)
	}
	if gets != 1 {
		t.Errorf("tried %d times, want 1: Forbidden is not transient", gets)
	}
}
