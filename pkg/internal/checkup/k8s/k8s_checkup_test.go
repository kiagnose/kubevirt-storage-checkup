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

package k8s_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	storagev1 "k8s.io/api/storage/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/stretchr/testify/require"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/k8s"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/shared"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/config"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/status"
)

const testProvisioner = "example.csi.test"

type storageClientStub struct {
	classes   *storagev1.StorageClassList
	listErr   error
	driver    *storagev1.CSIDriver
	driverErr error
	requested []string
}

func (s *storageClientStub) ListStorageClasses(context.Context) (*storagev1.StorageClassList, error) {
	return s.classes.DeepCopy(), s.listErr
}

func (s *storageClientStub) GetCSIDriver(_ context.Context, name string) (*storagev1.CSIDriver, error) {
	s.requested = append(s.requested, name)
	return s.driver.DeepCopy(), s.driverErr
}

func newClass(name, annotation string) storagev1.StorageClass {
	return storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: name, Annotations: map[string]string{annotation: "true"}},
		Provisioner: testProvisioner,
	}
}

type k8sRun struct {
	discovery *shared.Discovery
	cluster   status.ClusterResults
	targets   []status.K8sResults
	resolved  []*shared.Target
	failures  string
	errs      []error
}

func runK8s(t *testing.T, client *storageClientStub, cfg config.Config) k8sRun {
	t.Helper()

	checkup := k8s.New(client, cfg)
	run := k8sRun{cluster: status.NewClusterResults()}

	discovery, defaultStorageClass, err := checkup.DiscoverCluster(context.Background())
	run.discovery, run.cluster.DefaultStorageClass = discovery, defaultStorageClass
	failures := status.Failures(defaultStorageClass)
	if err != nil {
		run.errs = append(run.errs, err)
		return run
	}

	for _, name := range discovery.TargetNames {
		target, results, err := checkup.CheckTarget(context.Background(), discovery, name)
		run.targets = append(run.targets, results)
		run.resolved = append(run.resolved, target)
		failures = append(failures, results.Failures()...)
		if err != nil {
			run.errs = append(run.errs, err)
		}
	}
	run.failures = strings.Join(failures, "\n")
	return run
}

type storageClassCase struct {
	name        string
	classes     []storagev1.StorageClass
	configured  string
	wantError   string
	wantTargets []string
	wantTarget  string
	wantDefault string
	wantStatus  string
}

func storageClassCases() []storageClassCase {
	const (
		standardDefault = shared.AnnDefaultStorageClass
		virtDefault     = shared.AnnDefaultVirtStorageClass
	)
	plain := newClass("selected", "")
	standard := newClass("standard", standardDefault)
	virt := newClass("virt", virtDefault)
	emptyProvisioner := plain.DeepCopy()
	emptyProvisioner.Provisioner = " "
	return []storageClassCase{
		{name: "no classes", wantError: shared.ErrNoDefaultStorageClass, wantStatus: status.CheckFailed},
		{name: "no default", classes: []storagev1.StorageClass{plain}, wantError: shared.ErrNoDefaultStorageClass,
			wantStatus: status.CheckFailed},
		{name: "duplicate standard defaults", classes: []storagev1.StorageClass{standard, newClass("other", standardDefault)},
			wantError: shared.ErrMultipleDefaultStorageClasses, wantTargets: []string{standard.Name},
			wantTarget: standard.Name, wantDefault: standard.Name, wantStatus: status.CheckFailed},
		{name: "duplicate virt defaults", classes: []storagev1.StorageClass{virt, newClass("other", virtDefault)},
			wantError: shared.ErrMultipleDefaultStorageClasses, wantTargets: []string{virt.Name},
			wantTarget: virt.Name, wantDefault: virt.Name, wantStatus: status.CheckFailed},
		{name: "virt default with duplicate standard defaults",
			classes:   []storagev1.StorageClass{standard, newClass("other", standardDefault), virt},
			wantError: shared.ErrMultipleDefaultStorageClasses, wantTargets: []string{virt.Name},
			wantTarget: virt.Name, wantDefault: virt.Name, wantStatus: status.CheckFailed},
		{name: "duplicate defaults with explicit class",
			classes:    []storagev1.StorageClass{plain, standard, newClass("other", standardDefault)},
			configured: plain.Name, wantError: shared.ErrMultipleDefaultStorageClasses,
			wantTargets: []string{plain.Name}, wantTarget: plain.Name, wantDefault: standard.Name, wantStatus: status.CheckFailed},
		{name: "explicit class without default", classes: []storagev1.StorageClass{plain},
			configured: plain.Name, wantTargets: []string{plain.Name}, wantTarget: plain.Name, wantStatus: status.CheckWarning},
		{name: "standard fallback", classes: []storagev1.StorageClass{standard},
			wantTargets: []string{standard.Name}, wantTarget: standard.Name, wantDefault: standard.Name, wantStatus: status.CheckPassed},
		{name: "virt fallback preferred", classes: []storagev1.StorageClass{standard, virt},
			wantTargets: []string{virt.Name}, wantTarget: virt.Name, wantDefault: virt.Name, wantStatus: status.CheckPassed},
		{name: "explicit class preferred", classes: []storagev1.StorageClass{plain, standard, virt},
			configured: plain.Name, wantTargets: []string{plain.Name}, wantTarget: plain.Name, wantDefault: virt.Name,
			wantStatus: status.CheckPassed},
		{name: "selected class missing", classes: []storagev1.StorageClass{standard}, configured: "missing",
			wantError: `storage class "missing" not found`, wantTargets: []string{"missing"}, wantDefault: standard.Name,
			wantStatus: status.CheckPassed},
		{name: "empty provisioner", classes: []storagev1.StorageClass{*emptyProvisioner}, configured: plain.Name,
			wantError: fmt.Sprintf(k8s.ErrEmptyProvisioner, plain.Name), wantTargets: []string{plain.Name},
			wantStatus: status.CheckWarning},
	}
}

func TestStorageClassDiscovery(t *testing.T) {
	for _, testCase := range storageClassCases() {
		t.Run(testCase.name, func(t *testing.T) {
			client := &storageClientStub{
				classes: &storagev1.StorageClassList{Items: testCase.classes},
				driver:  &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: testProvisioner}},
			}
			run := runK8s(t, client, config.Config{StorageClass: testCase.configured})

			require.Empty(t, run.errs)
			if testCase.wantError == "" {
				require.Empty(t, run.failures)
			} else {
				require.Contains(t, run.failures, testCase.wantError)
			}
			require.Equal(t, testCase.wantStatus, run.cluster.DefaultStorageClass.Status)
			if testCase.wantStatus == status.CheckFailed {
				require.Equal(t, testCase.wantError, run.cluster.DefaultStorageClass.Message)
			}
			require.Equal(t, testCase.wantDefault, run.discovery.DefaultStorageClass)
			require.Equal(t, testCase.classes, run.discovery.StorageClasses.Items)
			require.Equal(t, testCase.wantTargets, run.discovery.TargetNames)

			if testCase.wantTarget == "" {
				require.Empty(t, client.requested)
				for i := range run.targets {
					require.Nil(t, run.resolved[i])
					require.Equal(t, status.CheckFailed, run.targets[i].Checks.StorageClassDiscovery.Status)
					require.Contains(t, run.targets[i].Checks.StorageClassDiscovery.Message, testCase.wantError)
					require.Equal(t, k8s.MessageNotRunInvalidStorageClass, run.targets[i].Checks.CSIDriverDiscovery.Message)
				}
				return
			}

			require.Equal(t, []string{testProvisioner}, client.requested)
			require.Len(t, run.resolved, 1)
			require.NotNil(t, run.resolved[0])
			require.Equal(t, testCase.wantTarget, run.resolved[0].Name())
			require.Equal(t, testProvisioner, run.targets[0].Provisioner)
			require.Equal(t, status.CheckPassed, run.targets[0].Checks.StorageClassDiscovery.Status)
		})
	}
}

func TestConfiguredStorageClassesAreTargets(t *testing.T) {
	classes := []storagev1.StorageClass{newClass("a", shared.AnnDefaultStorageClass), newClass("b", ""), newClass("c", "")}
	client := &storageClientStub{
		classes: &storagev1.StorageClassList{Items: classes},
		driver:  &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: testProvisioner}},
	}

	run := runK8s(t, client, config.Config{StorageClass: "b", StorageClasses: []string{"c", "b", "missing"}})

	require.Equal(t, []string{"b", "c", "missing"}, run.discovery.TargetNames)
	require.Len(t, run.targets, 3)
	require.NotNil(t, run.resolved[0])
	require.NotNil(t, run.resolved[1])
	require.Nil(t, run.resolved[2])
	require.Contains(t, run.failures, `storage class "missing" not found`)
}

func TestCSIDriverDiscovery(t *testing.T) {
	resource := schema.GroupResource{Group: "storage.k8s.io", Resource: "csidrivers"}
	forbidden := k8serrors.NewForbidden(resource, testProvisioner, errors.New("permission denied"))
	testCases := []struct {
		name        string
		provisioner string
		modes       []storagev1.VolumeLifecycleMode
		driverErr   error
		wantError   string
		wantMessage string
		wantStatus  string
		wantReason  string
		wantLookup  bool
	}{
		{name: "Persistent declared", modes: []storagev1.VolumeLifecycleMode{storagev1.VolumeLifecyclePersistent},
			wantMessage: fmt.Sprintf(k8s.MessageCSIDriverFound, testProvisioner), wantStatus: status.CheckPassed,
			wantLookup: true},
		{name: "Persistent defaulted", wantMessage: fmt.Sprintf(k8s.MessageCSIDriverFound, testProvisioner),
			wantStatus: status.CheckPassed, wantLookup: true},
		{name: "Ephemeral only", modes: []storagev1.VolumeLifecycleMode{storagev1.VolumeLifecycleEphemeral},
			wantError: fmt.Sprintf(k8s.ErrPersistentLifecycleUnsupported, testProvisioner), wantStatus: status.CheckFailed,
			wantLookup: true},
		{name: "missing metadata warning", driverErr: k8serrors.NewNotFound(resource, testProvisioner),
			wantMessage: fmt.Sprintf(k8s.MessageCSIDriverNotFound, testProvisioner), wantStatus: status.CheckWarning,
			wantLookup: true},
		{name: "Forbidden fails", driverErr: forbidden, wantError: "forbidden", wantStatus: status.CheckFailed,
			wantReason: status.ReasonAPIError, wantLookup: true},
		{name: "static provisioning", provisioner: "kubernetes.io/no-provisioner", wantMessage: k8s.MessageSkipStaticProvisioner,
			wantStatus: status.CheckSkipped, wantReason: status.ReasonStaticProvisioner},
		{name: "legacy provisioning", provisioner: "kubernetes.io/aws-ebs",
			wantMessage: fmt.Sprintf(k8s.MessageSkipLegacyProvisioner, "kubernetes.io/aws-ebs"), wantStatus: status.CheckSkipped,
			wantReason: status.ReasonLegacyProvisioner},
		{name: "non-CSI provisioning", provisioner: "rancher.io/local-path", wantMessage: k8s.MessageSkipNonCSIProvisioner,
			wantStatus: status.CheckSkipped, wantReason: status.ReasonNonCSIProvisioner},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			sc := newClass("selected", "")
			if testCase.provisioner != "" {
				sc.Provisioner = testCase.provisioner
			}
			client := &storageClientStub{
				classes: &storagev1.StorageClassList{Items: []storagev1.StorageClass{sc}},
				driver: &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: testProvisioner},
					Spec: storagev1.CSIDriverSpec{VolumeLifecycleModes: testCase.modes}},
				driverErr: testCase.driverErr,
			}
			run := runK8s(t, client, config.Config{StorageClass: sc.Name})
			require.Len(t, run.targets, 1)
			check := run.targets[0].Checks.CSIDriverDiscovery

			require.Equal(t, testCase.wantStatus, check.Status)
			require.Equal(t, testCase.wantReason, check.Reason)
			if testCase.wantError == "" {
				require.Empty(t, run.errs)
				require.Equal(t, testCase.wantMessage, check.Message)
				require.NotNil(t, run.resolved[0])
			} else {
				require.Contains(t, check.Message, testCase.wantError)
				require.Nil(t, run.resolved[0])
			}
			if testCase.driverErr == forbidden {
				require.Len(t, run.errs, 1)
				require.ErrorIs(t, run.errs[0], forbidden)
				require.Equal(t, status.APIError(run.errs[0]), run.targets[0].Outcome)
				require.Empty(t, run.targets[0].Failures(), "the returned error must not be reported twice")
			}
			require.Equal(t, testCase.wantLookup, len(client.requested) > 0)
			if testCase.wantLookup {
				require.Equal(t, []string{testProvisioner}, client.requested)
			}
		})
	}
}

func TestStorageClassListError(t *testing.T) {
	listErr := errors.New("storage API unavailable")
	client := &storageClientStub{listErr: listErr}

	run := runK8s(t, client, config.Config{StorageClass: "selected"})

	require.Nil(t, run.discovery)
	require.Len(t, run.errs, 1)
	require.ErrorIs(t, run.errs[0], listErr)
	require.Equal(t, status.CheckFailed, run.cluster.DefaultStorageClass.Status)
	require.Contains(t, run.cluster.DefaultStorageClass.Message, listErr.Error())
	require.Empty(t, client.requested)
	require.Empty(t, run.targets)
}
