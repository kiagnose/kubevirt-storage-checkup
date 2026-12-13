/*
 * This file is part of the kiagnose project
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 *
 * Copyright 2026 Red Hat, Inc.
 *
 */

package client_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"

	kvcorev1 "kubevirt.io/api/core/v1"
	"kubevirt.io/client-go/kubecli"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/client"
)

type kubeVirtStub struct {
	kubecli.KubevirtClient
	discovery discoveryStub
}

func (k kubeVirtStub) DiscoveryClient() discovery.DiscoveryInterface {
	return k.discovery
}

type discoveryStub struct {
	discovery.DiscoveryInterface
	resources []metav1.APIResource
	err       error
}

func (d discoveryStub) ServerResourcesForGroupVersion(groupVersion string) (*metav1.APIResourceList, error) {
	return &metav1.APIResourceList{GroupVersion: groupVersion, APIResources: d.resources}, d.err
}

func TestServesResource(t *testing.T) {
	vmis := kvcorev1.SchemeGroupVersion.WithResource("virtualmachineinstances")
	refused := errors.New("discovery is refused")
	tests := []struct {
		name      string
		resources []metav1.APIResource
		err       error
		want      bool
		wantErr   error
	}{
		{name: "KubeVirt is installed", resources: []metav1.APIResource{{Name: "kubevirts"}, {Name: vmis.Resource}}, want: true},
		{name: "KubeVirt is not installed", err: k8serrors.NewNotFound(schema.GroupResource{Group: vmis.Group}, "")},
		{name: "only the KubeVirt operator is installed", resources: []metav1.APIResource{{Name: "kubevirts"}}},
		{name: "discovery is refused", err: refused, wantErr: refused},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &client.Client{KubevirtClient: kubeVirtStub{discovery: discoveryStub{resources: tc.resources, err: tc.err}}}

			served, err := c.ServesResource(vmis)
			require.ErrorIs(t, err, tc.wantErr)
			require.Equal(t, tc.want, served)
		})
	}
}
