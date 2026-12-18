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
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	offloadingv1beta1 "github.com/liqotech/liqo/apis/offloading/v1beta1"
)

func virtualNodeWithQuota(hard corev1.ResourceList) *offloadingv1beta1.VirtualNode {
	return &offloadingv1beta1.VirtualNode{Spec: offloadingv1beta1.VirtualNodeSpec{
		ResourceQuota: corev1.ResourceQuotaSpec{Hard: hard},
	}}
}

// DevZero fork: the Node's capacity and allocatable follow the VirtualNode quota exactly. A resource the quota drops
// (an edge machine whose GPUs are gone) must leave the Node, or the scheduler keeps placing GPU pods on it.
func TestApplyVirtualNodeStatusFollowsTheQuota(t *testing.T) {
	gpu := corev1.ResourceName("nvidia.com/gpu")
	p := &LiqoNodeProvider{node: &corev1.Node{}}

	p.applyVirtualNodeStatus(virtualNodeWithQuota(corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("192"),
		corev1.ResourceMemory: resource.MustParse("2000Gi"),
		gpu:                   resource.MustParse("8"),
	}))
	for _, list := range []corev1.ResourceList{p.node.Status.Capacity, p.node.Status.Allocatable} {
		if q := list[gpu]; q.Cmp(resource.MustParse("8")) != 0 {
			t.Fatalf("nvidia.com/gpu = %s, want 8", q.String())
		}
	}

	p.applyVirtualNodeStatus(virtualNodeWithQuota(corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("192"),
		corev1.ResourceMemory: resource.MustParse("2000Gi"),
	}))
	for name, list := range map[string]corev1.ResourceList{
		"capacity":    p.node.Status.Capacity,
		"allocatable": p.node.Status.Allocatable,
	} {
		if _, ok := list[gpu]; ok {
			t.Errorf("%s still has nvidia.com/gpu after the quota dropped it: %v", name, list)
		}
		if q := list[corev1.ResourceCPU]; q.Cmp(resource.MustParse("192")) != 0 {
			t.Errorf("%s cpu = %s, want 192", name, q.String())
		}
	}
}
