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

package forge_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/liqotech/liqo/pkg/virtualKubelet/forge"
)

var _ = Describe("DevZero fork pod forging", func() {
	Describe("host namespaces in RemotePodSpec", func() {
		local := func() *corev1.PodSpec {
			return &corev1.PodSpec{HostNetwork: true, HostPID: true, HostIPC: true}
		}

		AfterEach(func() { forge.AllowHostNamespaces = false })

		DescribeTable("copies host namespaces only when allowed",
			func(allow bool) {
				forge.AllowHostNamespaces = allow
				spec := forge.RemotePodSpec(true, local(), &corev1.PodSpec{})
				Expect(spec.HostNetwork).To(Equal(allow))
				Expect(spec.HostPID).To(Equal(allow))
				Expect(spec.HostIPC).To(Equal(allow))
			},
			Entry("stock behaviour forces them off", false),
			Entry("--allow-host-namespaces keeps them", true),
		)

		It("keeps them off for a pod that does not ask for them, even when allowed", func() {
			forge.AllowHostNamespaces = true
			spec := forge.RemotePodSpec(true, &corev1.PodSpec{}, &corev1.PodSpec{})
			Expect(spec.HostNetwork).To(BeFalse())
			Expect(spec.HostPID).To(BeFalse())
		})
	})

	Describe("LocalPodRemoteUIDAnnotation", func() {
		pod := func(annotations map[string]string) *corev1.Pod {
			return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns", Annotations: annotations}}
		}

		It("applies the remote UID when the annotation is missing", func() {
			apply, needed := forge.LocalPodRemoteUIDAnnotation(pod(nil), types.UID("edge-uid"))
			Expect(needed).To(BeTrue())
			Expect(*apply.Name).To(Equal("p"))
			Expect(*apply.Namespace).To(Equal("ns"))
			Expect(apply.Annotations).To(HaveKeyWithValue(forge.RemotePodUIDAnnotKey, "edge-uid"))
		})

		It("updates a stale UID after the remote pod is recreated", func() {
			_, needed := forge.LocalPodRemoteUIDAnnotation(pod(map[string]string{forge.RemotePodUIDAnnotKey: "old"}), "new")
			Expect(needed).To(BeTrue())
		})

		DescribeTable("does nothing",
			func(annotations map[string]string, uid types.UID) {
				_, needed := forge.LocalPodRemoteUIDAnnotation(pod(annotations), uid)
				Expect(needed).To(BeFalse())
			},
			Entry("when the annotation already holds the UID", map[string]string{forge.RemotePodUIDAnnotKey: "edge-uid"}, types.UID("edge-uid")),
			Entry("when the remote UID is unknown", nil, types.UID("")),
		)
	})

	Describe("LocalPodRemoteHostIPAnnotation", func() {
		pod := func(annotations map[string]string) *corev1.Pod {
			return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "ns", Annotations: annotations}}
		}
		annotated := func(ip string) map[string]string { return map[string]string{forge.RemoteHostIPAnnotKey: ip} }

		DescribeTable("sets the remote machine's address",
			func(annotations map[string]string, hostIP string) {
				apply, needed := forge.LocalPodRemoteHostIPAnnotation(pod(annotations), hostIP)
				Expect(needed).To(BeTrue())
				Expect(*apply.Name).To(Equal("p"))
				Expect(*apply.Namespace).To(Equal("ns"))
				Expect(apply.Annotations).To(Equal(map[string]string{forge.RemoteHostIPAnnotKey: hostIP}))
			},
			Entry("when the annotation is missing", nil, "10.60.1.5"),
			Entry("when the remote pod moved to another machine", annotated("10.60.1.5"), "10.60.2.7"),
			Entry("for an IPv6 machine address", nil, "fd00::5"),
		)

		DescribeTable("removes the annotation when the address is unknown",
			func(hostIP string) {
				apply, needed := forge.LocalPodRemoteHostIPAnnotation(pod(annotated("10.60.1.5")), hostIP)
				Expect(needed).To(BeTrue())
				// Applying without the key under the annotation's own field manager removes it.
				Expect(apply.Annotations).To(BeEmpty())
			},
			Entry("remote pod not scheduled yet or gone", ""),
			Entry("unparseable address", "not-an-ip"),
		)

		DescribeTable("does nothing",
			func(annotations map[string]string, hostIP string) {
				_, needed := forge.LocalPodRemoteHostIPAnnotation(pod(annotations), hostIP)
				Expect(needed).To(BeFalse())
			},
			Entry("when the annotation already holds the address", annotated("10.60.1.5"), "10.60.1.5"),
			Entry("when the address is unknown and there is no annotation", nil, ""),
			Entry("when the address is unparseable and there is no annotation", map[string]string{"other": "x"}, "bogus"),
		)
	})
})
