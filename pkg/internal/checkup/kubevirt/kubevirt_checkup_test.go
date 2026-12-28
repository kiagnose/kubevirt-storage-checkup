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
 * Copyright 2023 Red Hat, Inc.
 *
 */

package kubevirt_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v4/apis/volumesnapshot/v1"
	configv1 "github.com/openshift/api/config/v1"
	assert "github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	kvcorev1 "kubevirt.io/api/core/v1"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/kubevirt"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/shared"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/config"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/reporter"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/status"

	snapshotv1alpha1 "kubevirt.io/api/snapshot/v1alpha1"
)

const (
	testNamespace = "target-ns"
)

var (
	testVMIName          = "test-vmi"
	testScName           = "test-sc"
	testScName2          = "test-sc2"
	efsSc                = "efs.csi.aws.com"
	testDIC              = "test-dic"
	testGoldenImageOnSC2 = "test-pvc2"
	testPodName          = "test-pod"
	testPodUID           = "test-uid"
	testOCPVersion       = "1.2.3"
	testCNVVersion       = "4.5.6"
)

func TestCheckupShouldSucceed(t *testing.T) {
	testClient := newClientStub(clientConfig{})
	testConfig := newTestConfig()

	testCheckup := kubevirt.New(testClient, testNamespace, testConfig)
	assert.NoError(t, testCheckup.Setup(context.Background()))
	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
	assert.NoError(t, err)

	vmiUnderTestName := testClient.VMIName(kubevirt.VMIUnderTestNamePrefix)
	assert.NotEmpty(t, vmiUnderTestName)

	assert.NoError(t, testCheckup.Teardown(context.Background()))

	target := results.Targets[0]
	assert.Empty(t, testClient.createdVMs)
	assert.Empty(t, testClient.createdVMIs)
	assert.Empty(t, testClient.createdSnapshots)
	assert.Empty(t, testClient.createdRestores)
	assert.Contains(t, testClient.deletedDVs, objectFullName(testNamespace, "hotplug-volume-"+target.KubeVirt.ExecutionID))

	expectedResults := successfulRunResults(vmiUnderTestName, target.KubeVirt.ExecutionID)
	actualResults := reporter.FormatResults(results)
	assert.Equal(t, expectedResults, actualResults)

	assert.Equal(t, status.CheckPassed, target.Status)
	assert.Equal(t, status.CheckPassed, target.KubeVirt.Status)
	assert.Equal(t, kubevirt.VMIUnderTestNamePrefix+"-"+target.KubeVirt.ExecutionID, vmiUnderTestName)
	assert.Equal(t, &status.GoldenImageResult{
		Kind: "PersistentVolumeClaim", Name: testNamespace + "/test-pvc", StorageClass: testScName,
	}, target.KubeVirt.GoldenImage)
	assert.Equal(t, &status.StorageProfileResult{SmartClone: true, RWX: true}, target.KubeVirt.StorageProfile)
	assert.Equal(t, status.CheckPassed, results.Cluster.KubeVirt.Status)
}

func TestCheckupUsesTargetStorageClass(t *testing.T) {
	testClient := newClientStub(clientConfig{})
	testConfig := newTestConfig()
	testConfig.NumOfDataVolumes = 1

	testCheckup := kubevirt.New(testClient, testNamespace, testConfig)
	assert.NoError(t, testCheckup.Setup(context.Background()))
	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName2))
	assert.NoError(t, err)
	copyName := "golden-copy-" + results.Targets[0].KubeVirt.ExecutionID

	vmName := testClient.VMIName(kubevirt.VMIUnderTestNamePrefix)
	vm, exists := testClient.createdVMs[objectFullName(testNamespace, vmName)]
	assert.True(t, exists)
	assert.Len(t, vm.Spec.DataVolumeTemplates, 1+testConfig.NumOfDataVolumes)
	for _, dvt := range vm.Spec.DataVolumeTemplates {
		assert.NotNil(t, dvt.Spec.Storage.StorageClassName, "VM DataVolume %s", dvt.Name)
		assert.Equal(t, testScName2, *dvt.Spec.Storage.StorageClassName, "VM DataVolume %s", dvt.Name)
	}
	assert.Equal(t, &cdiv1.DataVolumeSourcePVC{Namespace: testNamespace, Name: copyName},
		vm.Spec.DataVolumeTemplates[0].Spec.Source.PVC)
	assert.Equal(t, status.CheckPassed, results.Targets[0].KubeVirt.Checks.GoldenImageCopy.Status)
	assert.Equal(t, "test-pvc", strings.TrimPrefix(results.Targets[0].KubeVirt.GoldenImage.Name, testNamespace+"/"),
		"the report names the golden image, not its copy")

	assert.Len(t, testClient.createdDVs, 3)
	for name, dv := range testClient.createdDVs {
		assert.NotNil(t, dv.Spec.Storage.StorageClassName, "DataVolume %s", name)
		assert.Equal(t, testScName2, *dv.Spec.Storage.StorageClassName, "DataVolume %s", name)
	}

	goldenCopy, exists := testClient.createdDVs[objectFullName(testNamespace, copyName)]
	assert.True(t, exists)
	assert.Equal(t, &cdiv1.DataVolumeSourcePVC{Namespace: testNamespace, Name: "test-pvc"}, goldenCopy.Spec.Source.PVC)
	assert.Equal(t, kubevirt.StrTrue, goldenCopy.Annotations["cdi.kubevirt.io/storage.bind.immediate.requested"])
	hotplug := testClient.createdDVs[objectFullName(testNamespace, "hotplug-volume-"+results.Targets[0].KubeVirt.ExecutionID)]
	assert.Equal(t, copyName, hotplug.Spec.Source.PVC.Name)
	assert.Equal(t, copyName, results.Targets[0].KubeVirt.Checks.GoldenImageCopy.DataVolume)

	assert.NoError(t, testCheckup.Teardown(context.Background()))
	assert.Contains(t, testClient.deletedDVs, objectFullName(testNamespace, copyName))
}

func TestCheckupRequiresTargetAndClusterChecks(t *testing.T) {
	testClient := newClientStub(clientConfig{})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())
	storageClass := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: testScName}}

	_, err := testCheckup.RunTarget(context.Background(), nil)
	assert.Error(t, err)
	_, err = testCheckup.RunTarget(context.Background(), &shared.Target{StorageClass: storageClass})
	assert.ErrorContains(t, err, "cluster checks")

	testClient.listNamespacesErr = fmt.Errorf("namespaces is forbidden")
	_, err = testCheckup.RunCluster(context.Background(), newDiscovery(t, testClient))
	assert.ErrorIs(t, err, testClient.listNamespacesErr)
	_, err = testCheckup.RunTarget(context.Background(), &shared.Target{StorageClass: storageClass})
	assert.ErrorContains(t, err, "cluster checks")

	assert.Empty(t, testClient.createdVMs)
	assert.Empty(t, testClient.createdDVs)
}

func TestCheckupValidatesEveryTarget(t *testing.T) {
	testClient := newClientStub(clientConfig{})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName, testScName2))
	assert.NoError(t, err)

	assert.Len(t, results.Targets, 2)
	assert.True(t, results.Targets[0].Default)
	assert.False(t, results.Targets[1].Default)
	assert.NotEqual(t, results.Targets[0].KubeVirt.ExecutionID, results.Targets[1].KubeVirt.ExecutionID)
	assert.Equal(t, "vmim-"+results.Targets[1].KubeVirt.ExecutionID, testClient.createdMigration.Name)
	for _, target := range results.Targets {
		assert.Equal(t, status.CheckPassed, target.Status, target.StorageClass)

		vm, exists := testClient.createdVMs[objectFullName(testNamespace, kubevirt.VMIUnderTestNamePrefix+"-"+target.KubeVirt.ExecutionID)]
		assert.True(t, exists, target.StorageClass)
		assert.Equal(t, target.StorageClass, *vm.Spec.DataVolumeTemplates[0].Spec.Storage.StorageClassName)

		for _, dvName := range []string{"checkup-pvc-" + target.KubeVirt.ExecutionID, "hotplug-volume-" + target.KubeVirt.ExecutionID} {
			dv, exists := testClient.createdDVs[objectFullName(testNamespace, dvName)]
			assert.True(t, exists, dvName)
			assert.Equal(t, target.StorageClass, *dv.Spec.Storage.StorageClassName, dvName)
		}
	}

	_, copied := testClient.createdDVs[objectFullName(testNamespace, "golden-copy-"+results.Targets[0].KubeVirt.ExecutionID)]
	assert.False(t, copied)
	assert.Empty(t, results.Targets[0].KubeVirt.Checks.GoldenImageCopy.DataVolume)
	secondCopy := "golden-copy-" + results.Targets[1].KubeVirt.ExecutionID
	assert.Equal(t, secondCopy, results.Targets[1].KubeVirt.Checks.GoldenImageCopy.DataVolume)
	assert.Equal(t, kubevirt.MessageSkipGoldenImageOnTarget, results.Targets[0].KubeVirt.Checks.GoldenImageCopy.Message)
	assert.Equal(t, status.CheckPassed, results.Targets[1].KubeVirt.Checks.GoldenImageCopy.Status)

	assert.NoError(t, testCheckup.Teardown(context.Background()))
	assert.Empty(t, testClient.createdVMs)
	assert.Contains(t, testClient.deletedDVs, objectFullName(testNamespace, secondCopy))
}

func TestCheckupSkipsChecksListedInConfig(t *testing.T) {
	optionalChecks := []string{
		reporter.VMHotplugVolumeKey,
		reporter.VMLiveMigrationKey,
		reporter.VMSnapshotKey,
		reporter.VMRestoreKey,
		reporter.ConcurrentVMBootKey,
	}
	for _, check := range optionalChecks {
		t.Run(check, func(t *testing.T) {
			testClient := newClientStub(clientConfig{})
			testConfig := newTestConfig()
			testConfig.SkipChecks = []string{check}
			testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

			results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
			assert.NoError(t, err)

			target := results.Targets[0]
			expectedResults := successfulRunResults(testClient.VMIName(kubevirt.VMIUnderTestNamePrefix), target.KubeVirt.ExecutionID)
			expectedResults[check] = kubevirt.MessageSkipByConfig
			if check == reporter.VMSnapshotKey {
				expectedResults[reporter.VMRestoreKey] = kubevirt.MessageSkipNoSnapshot
			}
			assert.Equal(t, expectedResults, reporter.FormatResults(results))
			assert.NoError(t, testCheckup.Teardown(context.Background()))
		})
	}

	t.Run("on every storage class", func(t *testing.T) {
		testClient := newClientStub(clientConfig{})
		testConfig := newTestConfig()
		testConfig.SkipChecks = []string{reporter.VMSnapshotKey}
		testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

		results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName, testScName2))
		assert.NoError(t, err)

		assert.Len(t, results.Targets, 2)
		for _, target := range results.Targets {
			checks := target.KubeVirt.Checks
			assert.Equal(t, status.CheckSkipped, checks.VMSnapshot.Status, target.StorageClass)
			assert.Equal(t, kubevirt.MessageSkipByConfig, checks.VMSnapshot.Message, target.StorageClass)
			assert.Equal(t, kubevirt.MessageSkipNoSnapshot, checks.VMRestore.Message, target.StorageClass)
		}
	})
}

func TestCheckupUsesGoldenImageOnTarget(t *testing.T) {
	testClient := newClientStub(clientConfig{goldenImageOnSC2: true})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName, testScName2))
	assert.NoError(t, err)

	for i, wantGoldenImage := range []string{"test-pvc", testGoldenImageOnSC2} {
		target := results.Targets[i]
		assert.Empty(t, target.KubeVirt.Checks.GoldenImageCopy.DataVolume, target.StorageClass)
		assert.Equal(t, testNamespace+"/"+wantGoldenImage, target.KubeVirt.GoldenImage.Name, target.StorageClass)
		assert.Equal(t, kubevirt.MessageSkipGoldenImageOnTarget, target.KubeVirt.Checks.GoldenImageCopy.Message)

		vm := testClient.createdVMs[objectFullName(testNamespace, kubevirt.VMIUnderTestNamePrefix+"-"+target.KubeVirt.ExecutionID)]
		assert.Equal(t, wantGoldenImage, vm.Spec.DataVolumeTemplates[0].Spec.Source.PVC.Name, target.StorageClass)
	}
}

func TestCheckupReportsGoldenImageCopyFailure(t *testing.T) {
	testClient := newClientStub(clientConfig{failGoldenImageCopy: true})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName2))
	assert.ErrorContains(t, err, "clone source pod failed")

	checks := results.Targets[0].KubeVirt.Checks
	assert.Equal(t, status.CheckFailed, checks.GoldenImageCopy.Status)
	assert.Contains(t, checks.GoldenImageCopy.Message, "clone source pod failed")
	assert.Equal(t, kubevirt.MessageSkipGoldenImageCopyFailed, checks.VMBootFromGoldenImage.Message)
	assert.Equal(t, kubevirt.MessageSkipGoldenImageCopyFailed, checks.ConcurrentVMBoot.Message)
	assert.Equal(t, kubevirt.MessageSkipNoVMI, checks.VMHotplugVolume.Message)
	assert.Empty(t, testClient.createdVMs)
}

func TestCheckupTellsAPIErrorFromFailedGoldenImageCopy(t *testing.T) {
	tests := []struct {
		name       string
		config     clientConfig
		wantReason string
		wantBoot   string
	}{
		{"copy failed", clientConfig{failGoldenImageCopy: true}, "", status.CheckSkipped},
		{"copy took too long", clientConfig{goldenImageCopyPending: true}, "", status.CheckSkipped},
		{"copy cannot be created", clientConfig{rejectCalls: []string{"CreateDataVolume"}}, status.ReasonAPIError, status.CheckNotRun},
		{"copy cannot be read", clientConfig{rejectCalls: []string{"GetDataVolume"}}, status.ReasonAPIError, status.CheckNotRun},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testClient := newClientStub(tc.config)
			testConfig := newTestConfig()
			testConfig.VMITimeout = 10 * time.Millisecond

			results, err := runChecks(t, kubevirt.New(testClient, testNamespace, testConfig), newDiscovery(t, testClient, testScName2))
			kubeVirt := results.Targets[0].KubeVirt
			assert.EqualError(t, err, kubeVirt.Checks.GoldenImageCopy.Message, "the problem must be reported once")
			assert.Equal(t, status.CheckFailed, kubeVirt.Checks.GoldenImageCopy.Status)
			assert.Equal(t, tc.wantReason, kubeVirt.Checks.GoldenImageCopy.Reason)
			assert.Equal(t, tc.wantReason, kubeVirt.Reason)
			assert.Equal(t, tc.wantBoot, kubeVirt.Checks.VMBootFromGoldenImage.Status)
		})
	}
}

func TestCheckupWarnsWhenGoldenImageCopyIsHostAssisted(t *testing.T) {
	testClient := newClientStub(clientConfig{copyCloneFallback: true})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName2))
	assert.NoError(t, err)

	target := results.Targets[0]
	assert.Equal(t, status.CheckWarning, target.KubeVirt.Checks.GoldenImageCopy.Status)
	assert.Equal(t, "copy", target.KubeVirt.Checks.GoldenImageCopy.Type)
	assert.Equal(t, "provisioners differ", target.KubeVirt.Checks.GoldenImageCopy.FallbackReason)
	assert.Equal(t, `Golden image copied from StorageClass "test-sc" using a host-assisted fallback: provisioners differ`,
		target.KubeVirt.Checks.GoldenImageCopy.Message)
	assert.Equal(t, status.CheckWarning, target.Status)
}

func TestCheckupWithSnapshotGoldenImage(t *testing.T) {
	testClient := newClientStub(clientConfig{goldenImageSnapshot: true})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName, testScName2))
	assert.NoError(t, err)

	onDefault, other := results.Targets[0], results.Targets[1]
	assert.Equal(t, "VolumeSnapshot", onDefault.KubeVirt.GoldenImage.Kind)
	assert.Equal(t, kubevirt.MessageSkipGoldenImageOnTarget, onDefault.KubeVirt.Checks.GoldenImageCopy.Message)
	assert.Equal(t, `DV cloneType: ""`, onDefault.KubeVirt.Checks.VMVolumeClone.Message)
	vm := testClient.createdVMs[objectFullName(testNamespace, kubevirt.VMIUnderTestNamePrefix+"-"+onDefault.KubeVirt.ExecutionID)]
	assert.Equal(t, "test-snapshot", vm.Spec.DataVolumeTemplates[0].Spec.Source.Snapshot.Name)

	goldenCopy := testClient.createdDVs[objectFullName(testNamespace, "golden-copy-"+other.KubeVirt.ExecutionID)]
	assert.Equal(t, "test-snapshot", goldenCopy.Spec.Source.Snapshot.Name)
	assert.Equal(t, status.CheckPassed, other.KubeVirt.Checks.GoldenImageCopy.Status)
	vm = testClient.createdVMs[objectFullName(testNamespace, kubevirt.VMIUnderTestNamePrefix+"-"+other.KubeVirt.ExecutionID)]
	assert.Equal(t, "golden-copy-"+other.KubeVirt.ExecutionID, vm.Spec.DataVolumeTemplates[0].Spec.Source.PVC.Name)
}

func TestCheckupReadsStorageClassOfSnapshotGoldenImage(t *testing.T) {
	testClient := newClientStub(clientConfig{goldenImageSnapshot: true, goldenImageSnapshotSC: testScName2})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName, testScName2))
	assert.NoError(t, err)

	other, onSnapshotSC := results.Targets[0].KubeVirt, results.Targets[1].KubeVirt
	goldenImage := &status.GoldenImageResult{Kind: "VolumeSnapshot", Name: testNamespace + "/test-snapshot", StorageClass: testScName2}
	assert.Equal(t, goldenImage, other.GoldenImage)
	assert.Equal(t, goldenImage, onSnapshotSC.GoldenImage)
	assert.Equal(t, status.CheckPassed, other.Checks.GoldenImageCopy.Status)
	assert.Equal(t, testScName2, other.Checks.GoldenImageCopy.SourceStorageClass)
	assert.Equal(t, kubevirt.MessageSkipGoldenImageOnTarget, onSnapshotSC.Checks.GoldenImageCopy.Message)
}

func TestCheckupPrefersSnapshotOnTarget(t *testing.T) {
	testClient := newClientStub(clientConfig{goldenImageSnapshot: true, goldenImageSnapshotSC: testScName, goldenImageOnSC2: true})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient, testScName, testScName2))
	assert.NoError(t, err)

	for i, wantKind := range []string{"VolumeSnapshot", "PersistentVolumeClaim"} {
		target := results.Targets[i]
		assert.Equal(t, wantKind, target.KubeVirt.GoldenImage.Kind, target.StorageClass)
		assert.Equal(t, target.StorageClass, target.KubeVirt.GoldenImage.StorageClass)
		assert.Equal(t, kubevirt.MessageSkipGoldenImageOnTarget, target.KubeVirt.Checks.GoldenImageCopy.Message)
	}
}

func TestCheckupRunsDoNotShareResources(t *testing.T) {
	testClient := newClientStub(clientConfig{})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())
	discovery := newDiscovery(t, testClient)

	first, err := runChecks(t, testCheckup, discovery)
	assert.NoError(t, err)
	second, err := runChecks(t, testCheckup, discovery)
	assert.NoError(t, err)

	assert.NotEqual(t, first.Targets[0].KubeVirt.ExecutionID, second.Targets[0].KubeVirt.ExecutionID)
	assert.Len(t, testClient.createdVMs, 2)
	assert.Equal(t, status.CheckPassed, first.Targets[0].Status)
	assert.Equal(t, status.CheckPassed, second.Targets[0].Status)
	assert.Equal(t, successfulRunResults(kubevirt.VMIUnderTestNamePrefix+"-"+second.Targets[0].KubeVirt.ExecutionID,
		second.Targets[0].KubeVirt.ExecutionID), reporter.FormatResults(second))

	assert.NoError(t, testCheckup.Teardown(context.Background()))
	assert.Empty(t, testClient.createdVMs)
}

func TestCheckupStopsVMWhenRestoreIsSkipped(t *testing.T) {
	testClient := newClientStub(clientConfig{failSnapshot: true})
	testClient.onConcurrentVM = func() {
		assert.Empty(t, testClient.createdVMIs, "the VM must be stopped before the concurrent VMs start")
	}
	testConfig := newTestConfig()
	testConfig.NumOfVMs = 1
	testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
	assert.ErrorContains(t, err, "snapshot failed")
	assert.Equal(t, status.CheckSkipped, results.Targets[0].KubeVirt.Checks.VMRestore.Status)
	assert.Equal(t, status.CheckPassed, results.Targets[0].KubeVirt.Checks.ConcurrentVMBoot.Status)

	vmName := objectFullName(testNamespace, kubevirt.VMIUnderTestNamePrefix+"-"+results.Targets[0].KubeVirt.ExecutionID)
	vm, exists := testClient.createdVMs[vmName]
	assert.True(t, exists, "the VM is kept until teardown")
	_, running := testClient.createdVMIs[vmName]
	assert.False(t, running, "the VM must be stopped once its checks are done")
	assert.Equal(t, kvcorev1.RunStrategyHalted, *vm.Spec.RunStrategy)

	assert.NoError(t, testCheckup.Teardown(context.Background()))
	assert.Empty(t, testClient.createdVMs)
}

func TestCheckupStopsVMAfterAPIError(t *testing.T) {
	tests := []struct {
		rejectCall string
		wantErr    string
		check      func(status.KubeVirtChecks) status.Outcome
	}{
		{"CreateVirtualMachine", "failed to create VM: CreateVirtualMachine rejected",
			func(c status.KubeVirtChecks) status.Outcome { return c.VMBootFromGoldenImage }},
		{"CreateVirtualMachineInstanceMigration", "failed to create VMI LiveMigration: CreateVirtualMachineInstanceMigration rejected",
			func(c status.KubeVirtChecks) status.Outcome { return c.VMLiveMigration }},
		{"CreateVirtualMachineSnapshot", "failed to create VMSnapshot: CreateVirtualMachineSnapshot rejected",
			func(c status.KubeVirtChecks) status.Outcome { return c.VMSnapshot.Outcome }},
		{"CreateVirtualMachineRestore", "failed to create VMRestore: CreateVirtualMachineRestore rejected",
			func(c status.KubeVirtChecks) status.Outcome { return c.VMRestore.Outcome }},
	}
	for _, tc := range tests {
		t.Run(tc.rejectCall, func(t *testing.T) {
			testClient := newClientStub(clientConfig{rejectCalls: []string{tc.rejectCall}})
			testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

			results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
			assert.EqualError(t, err, tc.wantErr)
			assert.Equal(t, status.APIError(err), results.Targets[0].KubeVirt.Outcome)
			assert.Equal(t, status.APIError(err), tc.check(results.Targets[0].KubeVirt.Checks))
			assert.Empty(t, testClient.createdVMIs, "the VM must be stopped before the next StorageClass")
		})
	}
}

func TestCheckupReportsVMThatDoesNotStop(t *testing.T) {
	tests := []struct {
		name           string
		rejectCalls    []string
		skipChecks     []string
		wantErr        string
		wantRestore    string
		wantConcurrent string
	}{
		{"for the restore", nil, nil, `failed to stop VM before restore: failed to stop VM "%s": failed to stop VM`,
			status.CheckFailed, status.CheckNotRun},
		{"after an API error", []string{"CreateVirtualMachineSnapshot"}, nil,
			`failed to create VMSnapshot: CreateVirtualMachineSnapshot rejected; failed to stop VM "%s": failed to stop VM`,
			status.CheckNotRun, status.CheckNotRun},
		{"before the concurrent boot", nil, []string{"vmRestore"}, `failed to stop VM "%s": failed to stop VM`,
			status.CheckSkipped, status.CheckNotRun},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testClient := newClientStub(clientConfig{failStop: true, rejectCalls: tc.rejectCalls})
			testConfig := newTestConfig()
			testConfig.SkipChecks = tc.skipChecks
			testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

			results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
			assert.EqualError(t, err, fmt.Sprintf(tc.wantErr, testClient.VMIName(kubevirt.VMIUnderTestNamePrefix)))
			assert.Equal(t, tc.wantRestore, results.Targets[0].KubeVirt.Checks.VMRestore.Status)
			assert.Equal(t, tc.wantConcurrent, results.Targets[0].KubeVirt.Checks.ConcurrentVMBoot.Status)
		})
	}
}

func TestCheckupReportsTypedResults(t *testing.T) {
	testClient := newClientStub(clientConfig{})
	testConfig := newTestConfig()
	testConfig.NumOfVMs = 2
	testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
	assert.NoError(t, err)

	kubeVirt := results.Targets[0].KubeVirt
	checks := kubeVirt.Checks
	vmName := kubevirt.VMIUnderTestNamePrefix + "-" + kubeVirt.ExecutionID

	assert.Equal(t, "hotplug-volume-"+kubeVirt.ExecutionID, checks.VMHotplugVolume.VolumeName)
	assert.Equal(t, status.CheckPassed, checks.VMHotplugVolume.Attach.Status)
	assert.Equal(t, status.CheckPassed, checks.VMHotplugVolume.Detach.Status)

	assert.Equal(t, "snapshot-"+vmName, checks.VMSnapshot.Name)
	assert.True(t, *checks.VMSnapshot.ReadyToUse)
	assert.NotNil(t, checks.VMSnapshot.ReadyDurationMs)
	assert.Equal(t, status.Names{"Online", "GuestAgent"}, checks.VMSnapshot.Indications)
	assert.Equal(t, status.Names{vmName + "-dv"}, checks.VMSnapshot.IncludedVolumes)

	assert.Equal(t, "restore-"+vmName, checks.VMRestore.Name)
	assert.True(t, *checks.VMRestore.Complete)
	assert.Equal(t, status.Names{vmName + "-dv"}, checks.VMRestore.RestoredVolumes)

	assert.Equal(t, 2, checks.ConcurrentVMBoot.VMCount)
	assert.Empty(t, checks.ConcurrentVMBoot.FailedVMs)
}

func TestCheckupNamesConcurrentVMsThatFailed(t *testing.T) {
	testClient := newClientStub(clientConfig{failSecondConcurrentVM: true})
	testConfig := newTestConfig()
	testConfig.NumOfVMs = 3
	testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
	assert.ErrorContains(t, err, kubevirt.ErrBootFailedOnSomeVMs)

	kubeVirt := results.Targets[0].KubeVirt
	failedVM := kubevirt.VMIUnderTestNamePrefix + "-" + kubeVirt.ExecutionID + "-2"
	boot := kubeVirt.Checks.ConcurrentVMBoot
	assert.Equal(t, status.Failed(kubevirt.ErrBootFailedOnSomeVMs+": "+failedVM+": exceeded quota"), boot.Outcome)
	assert.Equal(t, 3, boot.VMCount)
	assert.Equal(t, status.Names{failedVM}, boot.FailedVMs)
}

func TestCheckupReportsAPIErrorOnItsCheck(t *testing.T) {
	testClient := newClientStub(clientConfig{failHotplugDV: true})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
	assert.EqualError(t, err, "exceeded quota", "the error must be reported once")

	kubeVirt := results.Targets[0].KubeVirt
	assert.Equal(t, status.APIError(err), kubeVirt.Outcome)
	assert.Equal(t, status.CheckPassed, kubeVirt.Checks.VMBootFromGoldenImage.Status, "earlier results are kept")
	assert.Equal(t, status.APIError(err), kubeVirt.Checks.VMHotplugVolume.Outcome)
	assert.Equal(t, status.APIError(err), kubeVirt.Checks.VMHotplugVolume.Attach)
	assert.Equal(t, status.CheckNotRun, kubeVirt.Checks.VMHotplugVolume.Detach.Status)
	assert.Equal(t, status.CheckNotRun, kubeVirt.Checks.VMLiveMigration.Status)
	assert.Equal(t, "exceeded quota", reporter.FormatResults(results)[reporter.VMHotplugVolumeKey])
}

func TestCheckupDetachesVolumeThatFailedToAttach(t *testing.T) {
	testClient := newClientStub(clientConfig{hotplugNeverReady: true})
	testConfig := newTestConfig()
	testConfig.VMITimeout = 10 * time.Millisecond
	testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
	assert.ErrorContains(t, err, "hotplug volume ready")

	kubeVirt := results.Targets[0].KubeVirt
	assert.Equal(t, status.CheckFailed, kubeVirt.Checks.VMHotplugVolume.Status)
	assert.Equal(t, status.CheckFailed, kubeVirt.Checks.VMHotplugVolume.Attach.Status)
	assert.Equal(t, status.CheckPassed, kubeVirt.Checks.VMHotplugVolume.Detach.Status)
	assert.Equal(t, status.CheckPassed, kubeVirt.Checks.VMLiveMigration.Status)
	assert.Equal(t, status.CheckPassed, kubeVirt.Checks.VMRestore.Status)

	vm := testClient.createdVMs[objectFullName(testNamespace, kubevirt.VMIUnderTestNamePrefix+"-"+kubeVirt.ExecutionID)]
	for _, volume := range vm.Spec.Template.Spec.Volumes {
		assert.NotEqual(t, kubeVirt.Checks.VMHotplugVolume.VolumeName, volume.Name, "the volume must be unplugged")
	}
}

func TestCheckupSkipsVMChecksWhenVMDoesNotBoot(t *testing.T) {
	testClient := newClientStub(clientConfig{vmNeverBoots: true})
	testConfig := newTestConfig()
	testConfig.VMITimeout = 10 * time.Millisecond
	testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
	assert.ErrorContains(t, err, "successfully booted")

	kubeVirt := results.Targets[0].KubeVirt
	checks := kubeVirt.Checks
	assert.Equal(t, status.CheckFailed, kubeVirt.Status)
	assert.Equal(t, status.CheckFailed, checks.VMBootFromGoldenImage.Status)
	assert.Equal(t, status.CheckPassed, checks.VMVolumeClone.Status, "the clone type is known without a boot")
	notBooted := status.Skipped(status.ReasonVMNotBooted, kubevirt.MessageSkipVMNotBooted)
	for name, outcome := range map[string]status.Outcome{
		reporter.VMHotplugVolumeKey:  checks.VMHotplugVolume.Outcome,
		reporter.VMLiveMigrationKey:  checks.VMLiveMigration,
		reporter.VMSnapshotKey:       checks.VMSnapshot.Outcome,
		reporter.VMRestoreKey:        checks.VMRestore.Outcome,
		reporter.ConcurrentVMBootKey: checks.ConcurrentVMBoot.Outcome,
	} {
		assert.Equal(t, notBooted, outcome, name)
	}
	assert.Empty(t, testClient.createdVMIs, "the VM must be stopped before the next StorageClass")
	assert.NoError(t, testCheckup.Teardown(context.Background()))
	assert.Empty(t, testClient.createdVMs)
}

func TestCheckupReportsUnfinishedClone(t *testing.T) {
	tests := []struct {
		name   string
		config clientConfig
		want   string
	}{
		{"clone finished", clientConfig{}, status.CheckPassed},
		{"clone did not finish", clientConfig{vmDiskPending: true}, status.CheckSkipped},
		{"host-assisted clone did not finish", clientConfig{vmDiskPending: true, cloneFallback: true}, status.CheckFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.vmNeverBoots = true
			testClient := newClientStub(tc.config)
			testConfig := newTestConfig()
			testConfig.VMITimeout = 10 * time.Millisecond

			results, err := runChecks(t, kubevirt.New(testClient, testNamespace, testConfig), newDiscovery(t, testClient))
			assert.ErrorContains(t, err, "successfully booted")
			assert.Equal(t, tc.want, results.Targets[0].KubeVirt.Checks.VMVolumeClone.Status)
		})
	}
}

func TestCheckupKeepsVMRunningWhenTeardownMayBeSkipped(t *testing.T) {
	for _, mode := range []config.SkipTeardownMode{config.SkipTeardownOnFailure, config.SkipTeardownAlways} {
		t.Run(string(mode), func(t *testing.T) {
			testClient := newClientStub(clientConfig{vmNeverBoots: true})
			testConfig := newTestConfig()
			testConfig.VMITimeout = 10 * time.Millisecond
			testConfig.SkipTeardown = mode

			_, err := runChecks(t, kubevirt.New(testClient, testNamespace, testConfig), newDiscovery(t, testClient))
			assert.ErrorContains(t, err, "successfully booted")
			assert.Len(t, testClient.createdVMIs, 1, "the VM that did not boot must stay for debugging")
		})
	}
}

func TestCheckupStopsVMBeforeItsVMIExists(t *testing.T) {
	testClient := newClientStub(clientConfig{})
	testClient.vmiGetFailure = errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachineinstances"}, "")
	testConfig := newTestConfig()
	testConfig.VMITimeout = 10 * time.Millisecond

	_, err := runChecks(t, kubevirt.New(testClient, testNamespace, testConfig), newDiscovery(t, testClient))
	assert.ErrorContains(t, err, "successfully booted")
	assert.Len(t, testClient.createdVMs, 1)
	for _, vm := range testClient.createdVMs {
		assert.Equal(t, kvcorev1.RunStrategyHalted, *vm.Spec.RunStrategy, "the VM must not start during the next StorageClass")
	}
}

func TestTeardownDeletesTestPVCAfterTimeout(t *testing.T) {
	testClient := newClientStub(clientConfig{failPvcBound: true})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())
	discovery := newDiscovery(t, testClient)
	_, err := testCheckup.RunCluster(context.Background(), discovery)
	assert.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	results, err := testCheckup.RunTarget(ctx, &shared.Target{StorageClass: &discovery.StorageClasses.Items[0]})
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, testClient.deletedDVs)

	assert.NoError(t, testCheckup.Teardown(context.Background()))
	assert.Equal(t, []string{objectFullName(testNamespace, "checkup-pvc-"+results.ExecutionID)}, testClient.deletedDVs)
}

func TestCheckupLeavesVMForTeardownAfterTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	testClient := newClientStub(clientConfig{rejectCalls: []string{"CreateVirtualMachineSnapshot"}})
	testClient.onReject = cancel
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())
	discovery := newDiscovery(t, testClient)
	_, err := testCheckup.RunCluster(ctx, discovery)
	assert.NoError(t, err)

	_, err = testCheckup.RunTarget(ctx, &shared.Target{StorageClass: &discovery.StorageClasses.Items[0]})
	assert.EqualError(t, err, "failed to create VMSnapshot: CreateVirtualMachineSnapshot rejected")
	assert.Len(t, testClient.createdVMIs, 1, "the VM must not be stopped")

	assert.NoError(t, testCheckup.Teardown(context.Background()))
	assert.Empty(t, testClient.createdVMs)
}

func TestCheckupStartsNoConcurrentVMsAfterTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	testClient := newClientStub(clientConfig{rejectCalls: []string{"GetVirtualMachineRestore"}})
	testClient.onReject = cancel
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())
	discovery := newDiscovery(t, testClient)
	_, err := testCheckup.RunCluster(ctx, discovery)
	assert.NoError(t, err)

	results, err := testCheckup.RunTarget(ctx, &shared.Target{StorageClass: &discovery.StorageClasses.Items[0]})
	assert.NoError(t, err)
	assert.Equal(t, status.CheckFailed, results.Checks.VMRestore.Status)
	assert.Equal(t, status.CheckFailed, results.Checks.ConcurrentVMBoot.Status)
	assert.Equal(t, "Concurrent VMs not started: context canceled", results.Checks.ConcurrentVMBoot.Message)
}

func TestConcurrentVMsAreDeletedAfterTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	testClient := newClientStub(clientConfig{})
	testClient.onConcurrentVM = cancel
	testConfig := newTestConfig()
	testConfig.NumOfVMs = 2
	testCheckup := kubevirt.New(testClient, testNamespace, testConfig)
	discovery := newDiscovery(t, testClient)
	_, err := testCheckup.RunCluster(ctx, discovery)
	assert.NoError(t, err)

	results, err := testCheckup.RunTarget(ctx, &shared.Target{StorageClass: &discovery.StorageClasses.Items[0]})
	assert.NoError(t, err)
	assert.Equal(t, testConfig.NumOfVMs, results.Checks.ConcurrentVMBoot.VMCount)
	assert.ErrorIs(t, ctx.Err(), context.Canceled)

	assert.Len(t, testClient.createdVMs, 1, "only the VM under test is left for Teardown")
	assert.Contains(t, testClient.createdVMs, objectFullName(testNamespace, kubevirt.VMIUnderTestNamePrefix+"-"+results.ExecutionID))
}

func TestCheckupAcceptsGoldenImageWithoutStorageClass(t *testing.T) {
	testClient := newClientStub(clientConfig{goldenImageNoSC: true})
	testCheckup := kubevirt.New(testClient, testNamespace, newTestConfig())

	results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))
	assert.NoError(t, err)
	assert.Equal(t, testNamespace+"/test-pvc", results.Targets[0].KubeVirt.GoldenImage.Name)
}

var tests = map[string]struct {
	clientConfig    clientConfig
	expectedResults map[string]string
	expectedErr     string
	resultsContains bool
	vmiTimeout      time.Duration
}{
	"failPvcBound": {
		clientConfig:    clientConfig{failPvcBound: true},
		expectedResults: map[string]string{reporter.PVCBoundKey: kubevirt.ErrPvcNotBound},
		expectedErr:     kubevirt.ErrPvcNotBound,
	},
	"storageProfileIncomplete": {
		clientConfig: clientConfig{spIncomplete: true},
		expectedResults: map[string]string{reporter.StorageProfilesWithEmptyClaimPropertySetsKey: testScName,
			reporter.StorageProfilesWithSpecClaimPropertySetsKey: testScName, reporter.StorageProfilesWithRWXKey: ""},
		expectedErr: kubevirt.ErrEmptyClaimPropertySets,
	},
	"noVolumeSnapshotClasses": {
		clientConfig: clientConfig{noVolumeSnapshotClasses: true},
		expectedResults: map[string]string{reporter.StorageProfileMissingVolumeSnapshotClassKey: testScName,
			reporter.StorageProfilesWithSmartCloneKey: ""},
		expectedErr: "",
	},
	"dataSourceNotReady": {
		clientConfig: clientConfig{dataSourceNotReady: true, expectNoVMI: true},
		expectedResults: map[string]string{reporter.GoldenImagesNotUpToDateKey: testNamespace + "/" + testDIC,
			reporter.VMBootFromGoldenImageKey: kubevirt.MessageSkipNoGoldenImage,
			reporter.ConcurrentVMBootKey:      kubevirt.MessageSkipNoGoldenImage,
		},
		expectedErr: kubevirt.ErrGoldenImagesNotUpToDate,
	},
	"dicNoDataSource": {
		clientConfig: clientConfig{dicNoDataSource: true, expectNoVMI: true},
		expectedResults: map[string]string{reporter.GoldenImagesNoDataSourceKey: testNamespace + "/" + testDIC,
			reporter.VMBootFromGoldenImageKey: kubevirt.MessageSkipNoGoldenImage,
			reporter.ConcurrentVMBootKey:      kubevirt.MessageSkipNoGoldenImage,
		},
		expectedErr: kubevirt.ErrGoldenImageNoDataSource,
	},
	"vmisWithUnsetEfsSC": {
		clientConfig:    clientConfig{unsetEfsStorageClass: true},
		expectedResults: map[string]string{reporter.VMsWithUnsetEfsStorageClassKey: testNamespace + "/" + testVMIName},
		expectedErr:     kubevirt.ErrVMsWithUnsetEfsStorageClass,
	},
	"dvCloneFallback": {
		clientConfig:    clientConfig{cloneFallback: true},
		expectedResults: map[string]string{reporter.VMVolumeCloneKey: "DV cloneType: \"host-assisted\"\nDV clone fallback reason: reason"},
		expectedErr:     "DV clone fallback reason: reason",
	},
	"migrationFails": {
		clientConfig: clientConfig{failMigration: true},
		expectedResults: map[string]string{reporter.VMLiveMigrationKey: "failed waiting for VMI \"%s\" migration completed: " +
			"migration failed: insufficient memory on target node"},
		expectedErr: "migration failed: insufficient memory on target node",
	},
	"snapshotFails": {
		clientConfig: clientConfig{failSnapshot: true},
		expectedResults: map[string]string{
			reporter.VMSnapshotKey: `failed waiting for VMSnapshot "snapshot-%s" after `,
			reporter.VMRestoreKey:  kubevirt.MessageSkipNoSnapshot,
		},
		resultsContains: true,
		expectedErr:     `snapshot failed: VolumeSnapshotClass not found`,
	},
	"restoreFails": {
		clientConfig: clientConfig{failRestore: true},
		expectedResults: map[string]string{
			reporter.VMRestoreKey: `VMRestore "restore-%s" has no volume restores`,
		},
		expectedErr: `has no volume restores`,
	},
	"stopFails": {
		clientConfig: clientConfig{failStop: true},
		expectedResults: map[string]string{
			reporter.VMSnapshotKey: `VMSnapshot for VM "%s" succeeded`,
		},
		resultsContains: true,
		expectedErr:     "failed to stop VM",
	},
	"skipMigrationOnSingleNode": {
		clientConfig:    clientConfig{singleNode: true},
		expectedResults: map[string]string{reporter.VMLiveMigrationKey: kubevirt.MessageSkipSingleNode},
		expectedErr:     "",
	},
}

func TestCheckupShouldReturnErrorWhen(t *testing.T) {
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			testClient := newClientStub(tc.clientConfig)
			testConfig := newTestConfig()
			if tc.vmiTimeout > 0 {
				testConfig.VMITimeout = tc.vmiTimeout
			}

			testCheckup := kubevirt.New(testClient, testNamespace, testConfig)

			assert.NoError(t, testCheckup.Setup(context.Background()))
			results, err := runChecks(t, testCheckup, newDiscovery(t, testClient))

			vmiUnderTestName := testClient.VMIName(kubevirt.VMIUnderTestNamePrefix)
			if testClient.expectNoVMI {
				assert.Empty(t, vmiUnderTestName)
			} else {
				assert.NotEmpty(t, vmiUnderTestName)
				checkOwnerRef(t, testClient)
			}

			actualResults := reporter.FormatResults(results)
			if tc.resultsContains {
				for key, substr := range tc.expectedResults {
					substr = strings.ReplaceAll(substr, "%s", vmiUnderTestName)
					assert.Contains(t, actualResults[key], substr, "key %s", key)
				}
			} else {
				expectedResults := fullExpectedResults(vmiUnderTestName, results.Targets[0].KubeVirt.ExecutionID, tc.expectedResults)
				assert.Equal(t, expectedResults, actualResults)
			}
			if tc.expectedErr != "" {
				assert.ErrorContains(t, err, tc.expectedErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func checkOwnerRef(t *testing.T, testClient *clientStub) {
	vmiUnderTestName := testClient.VMIName(kubevirt.VMIUnderTestNamePrefix)
	vmFullName := objectFullName(testNamespace, vmiUnderTestName)
	vm, exists := testClient.createdVMs[vmFullName]
	assert.True(t, exists)
	assert.Len(t, vm.OwnerReferences, 1)
	ownerRef := vm.OwnerReferences[0]
	assert.Equal(t, ownerRef.Name, testPodName)
	assert.Equal(t, ownerRef.UID, types.UID(testPodUID))
}

func fullExpectedResults(vmiUnderTestName, executionID string, expectedResults map[string]string) map[string]string {
	fullResults := successfulRunResults(vmiUnderTestName, executionID)
	if vmiUnderTestName == "" {
		expectedResultsNoVMI(fullResults)
	}
	for key, expectedResult := range expectedResults {
		expectedResult = strings.ReplaceAll(expectedResult, "%s", vmiUnderTestName)
		fullResults[key] = expectedResult
	}
	return fullResults
}

func expectedResultsNoVMI(expectedResults map[string]string) {
	expectedResults[reporter.VMHotplugVolumeKey] = kubevirt.MessageSkipNoVMI
	expectedResults[reporter.VMLiveMigrationKey] = kubevirt.MessageSkipNoVMI
	expectedResults[reporter.VMSnapshotKey] = kubevirt.MessageSkipNoVMI
	expectedResults[reporter.VMRestoreKey] = kubevirt.MessageSkipNoVMI
	expectedResults[reporter.VMVolumeCloneKey] = ""
}

// FIXME: fill relevant results
func successfulRunResults(vmiUnderTestName, executionID string) map[string]string {
	return map[string]string{
		reporter.SelectedStorageClassKey:                      testScName,
		reporter.K8sProvisionerKey:                            "",
		reporter.K8sStorageClassDiscoveryKey:                  "",
		reporter.K8sCSIDriverDiscoveryKey:                     "",
		reporter.OCPVersionKey:                                testOCPVersion,
		reporter.CNVVersionKey:                                testCNVVersion,
		reporter.DefaultStorageClassKey:                       "",
		reporter.PVCBoundKey:                                  fmt.Sprintf("PVC %q bound", "checkup-pvc-"+executionID),
		reporter.StorageProfilesWithEmptyClaimPropertySetsKey: "",
		reporter.StorageProfilesWithSpecClaimPropertySetsKey:  "",
		reporter.StorageProfilesWithSmartCloneKey:             testScName,
		reporter.StorageProfilesWithRWXKey:                    testScName,
		reporter.StorageProfileMissingVolumeSnapshotClassKey:  "",
		reporter.GoldenImagesNotUpToDateKey:                   "",
		reporter.GoldenImagesNoDataSourceKey:                  "",
		reporter.VMsWithNonVirtRbdStorageClassKey:             "",
		reporter.VMsWithUnsetEfsStorageClassKey:               "",
		reporter.VMBootFromGoldenImageKey:                     fmt.Sprintf("VMI %q successfully booted", vmiUnderTestName),
		reporter.VMVolumeCloneKey:                             "DV cloneType: \"\"",
		reporter.VMLiveMigrationKey:                           fmt.Sprintf("VMI %q migration completed", vmiUnderTestName),
		reporter.VMHotplugVolumeKey: fmt.Sprintf("VMI %q hotplug volume ready\nVMI %q hotplug volume removed",
			vmiUnderTestName, vmiUnderTestName),
		reporter.ConcurrentVMBootKey: "Boot completed on all VMs on time",
		reporter.VMSnapshotKey:       fmt.Sprintf("VMSnapshot for VM %q succeeded", vmiUnderTestName),
		reporter.VMRestoreKey:        fmt.Sprintf("VMRestore for VM %q succeeded", vmiUnderTestName),
	}
}

type clientConfig struct {
	skipDeletion            bool
	failPvcBound            bool
	unsetEfsStorageClass    bool
	spIncomplete            bool
	noVolumeSnapshotClasses bool
	dicNoDataSource         bool
	dataSourceNotReady      bool
	expectNoVMI             bool
	cloneFallback           bool
	failMigration           bool
	failSnapshot            bool
	failRestore             bool
	failStop                bool
	singleNode              bool
	failGoldenImageCopy     bool
	failHotplugDV           bool
	rejectCalls             []string
	vmNeverBoots            bool
	vmDiskPending           bool
	hotplugNeverReady       bool
	failSecondConcurrentVM  bool
	goldenImageNoSC         bool
	goldenImageCopyPending  bool
	copyCloneFallback       bool
	goldenImageOnSC2        bool
	goldenImageSnapshot     bool
	goldenImageSnapshotSC   string
}

type clientStub struct {
	mu                sync.Mutex
	createdDVs        map[string]*cdiv1.DataVolume
	deletedDVs        []string
	createdVMs        map[string]*kvcorev1.VirtualMachine
	createdVMIs       map[string]*kvcorev1.VirtualMachineInstance
	createdSnapshots  map[string]*snapshotv1alpha1.VirtualMachineSnapshot
	createdRestores   map[string]*snapshotv1alpha1.VirtualMachineRestore
	vmCreationFailure error
	vmDeletionFailure error
	vmiGetFailure     error
	listNamespacesErr error
	createdMigration  *kvcorev1.VirtualMachineInstanceMigration
	onConcurrentVM    func()
	onReject          func()
	clientConfig
}

func newClientStub(clientConfig clientConfig) *clientStub {
	return &clientStub{
		createdDVs:       map[string]*cdiv1.DataVolume{},
		createdVMs:       map[string]*kvcorev1.VirtualMachine{},
		createdVMIs:      map[string]*kvcorev1.VirtualMachineInstance{},
		createdSnapshots: map[string]*snapshotv1alpha1.VirtualMachineSnapshot{},
		createdRestores:  map[string]*snapshotv1alpha1.VirtualMachineRestore{},
		clientConfig:     clientConfig,
	}
}

func (cs *clientStub) rejected(call string) error {
	if !slices.Contains(cs.rejectCalls, call) {
		return nil
	}
	if cs.onReject != nil {
		cs.onReject()
	}
	return fmt.Errorf("%s rejected", call)
}

func (cs *clientStub) CreateVirtualMachine(ctx context.Context, namespace string, vm *kvcorev1.VirtualMachine) (
	*kvcorev1.VirtualMachine, error) {
	if err := cs.rejected("CreateVirtualMachine"); err != nil {
		return nil, err
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.vmCreationFailure != nil {
		return nil, cs.vmCreationFailure
	}
	if cs.failSecondConcurrentVM && strings.HasSuffix(vm.Name, "-2") {
		return nil, fmt.Errorf("exceeded quota")
	}

	if cs.onConcurrentVM != nil && strings.Count(vm.Name, "-") > strings.Count(kubevirt.VMIUnderTestNamePrefix, "-")+1 {
		cs.onConcurrentVM()
	}

	vm.Namespace = namespace
	vmFullName := objectFullName(vm.Namespace, vm.Name)
	cs.createdVMs[vmFullName] = vm

	vmi := &kvcorev1.VirtualMachineInstance{
		ObjectMeta: vm.Spec.Template.ObjectMeta,
		Spec:       vm.Spec.Template.Spec,
		Status: kvcorev1.VirtualMachineInstanceStatus{
			Conditions: []kvcorev1.VirtualMachineInstanceCondition{
				{
					Type:   kvcorev1.VirtualMachineInstanceReady,
					Status: corev1.ConditionTrue,
				},
				{
					Type:   kvcorev1.VirtualMachineInstanceIsMigratable,
					Status: corev1.ConditionTrue,
				},
				{
					Type:   kvcorev1.VirtualMachineInstanceAgentConnected,
					Status: corev1.ConditionTrue,
				},
			},
		},
	}

	if cs.vmNeverBoots {
		vmi.Status.Conditions = nil
	}
	vmi.Name = vm.Name
	vmi.Namespace = namespace
	cs.createdVMIs[vmFullName] = vmi

	return vm, nil
}

func (cs *clientStub) StopVirtualMachine(ctx context.Context, namespace, name string, stopOptions *kvcorev1.StopOptions) error {
	if cs.failStop {
		return fmt.Errorf("failed to stop VM")
	}
	vmFullName := objectFullName(namespace, name)
	vm, exist := cs.createdVMs[vmFullName]
	if !exist {
		return errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachines"}, name)
	}
	// Mimic Stop on Always: KubeVirt moves to Halted and removes the VMI.
	runStrategy := kvcorev1.RunStrategyHalted
	vm.Spec.RunStrategy = &runStrategy
	vm.Spec.Running = nil
	delete(cs.createdVMIs, vmFullName)
	return nil
}

func (cs *clientStub) DeleteVirtualMachine(ctx context.Context, namespace, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.vmDeletionFailure != nil {
		return cs.vmDeletionFailure
	}

	vmFullName := objectFullName(namespace, name)
	if _, exist := cs.createdVMs[vmFullName]; !exist {
		return errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachines"}, name)
	}

	if !cs.skipDeletion {
		delete(cs.createdVMs, vmFullName)
		delete(cs.createdVMIs, vmFullName)
	}

	return nil
}

func (cs *clientStub) GetVirtualMachineInstance(ctx context.Context, namespace, name string) (*kvcorev1.VirtualMachineInstance, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.vmiGetFailure != nil {
		return nil, cs.vmiGetFailure
	}

	vmiFullName := objectFullName(namespace, name)
	vmi, exist := cs.createdVMIs[vmiFullName]
	if !exist {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachineinstances"}, name)
	}

	return vmi, nil
}

func (cs *clientStub) CreateVirtualMachineInstanceMigration(ctx context.Context, namespace string,
	vmim *kvcorev1.VirtualMachineInstanceMigration) (*kvcorev1.VirtualMachineInstanceMigration, error) {
	if err := cs.rejected("CreateVirtualMachineInstanceMigration"); err != nil {
		return nil, err
	}
	name := vmim.Spec.VMIName
	vmiFullName := objectFullName(namespace, name)
	vmi, exist := cs.createdVMIs[vmiFullName]
	if !exist {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachineinstances"}, name)
	}
	now := metav1.Now()
	vmi.Status.MigrationState = &kvcorev1.VirtualMachineInstanceMigrationState{
		Completed:    true,
		EndTimestamp: &now,
	}
	if cs.failMigration {
		vmi.Status.MigrationState = &kvcorev1.VirtualMachineInstanceMigrationState{
			Completed: false,
			Failed:    true,
		}
		vmim.Status.Conditions = []kvcorev1.VirtualMachineInstanceMigrationCondition{
			{Status: corev1.ConditionTrue, Message: "insufficient memory on target node"},
		}
	}
	cs.createdMigration = vmim

	return vmim, nil
}

func (cs *clientStub) GetVirtualMachineInstanceMigration(namespace, name string) (*kvcorev1.VirtualMachineInstanceMigration, error) {
	if cs.createdMigration == nil {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachineinstancemigrations"}, name)
	}
	return cs.createdMigration, nil
}

func (cs *clientStub) GetVirtualMachine(ctx context.Context, namespace, name string) (*kvcorev1.VirtualMachine, error) {
	vmFullName := objectFullName(namespace, name)
	vm, exist := cs.createdVMs[vmFullName]
	if !exist {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachines"}, name)
	}
	return vm.DeepCopy(), nil
}

func (cs *clientStub) PatchVirtualMachine(ctx context.Context, namespace string, _, modified *kvcorev1.VirtualMachine) (
	*kvcorev1.VirtualMachine, error) {
	vmFullName := objectFullName(namespace, modified.Name)
	if _, exist := cs.createdVMs[vmFullName]; !exist {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachines"}, modified.Name)
	}
	cs.createdVMs[vmFullName] = modified

	if vmi, exist := cs.createdVMIs[vmFullName]; exist {
		syncHotplugVolumeStatus(vmi, modified)
		if cs.hotplugNeverReady {
			for i := range vmi.Status.VolumeStatus {
				vmi.Status.VolumeStatus[i].Phase = kvcorev1.VolumePending
			}
		}
	}

	return modified, nil
}

func syncHotplugVolumeStatus(vmi *kvcorev1.VirtualMachineInstance, vm *kvcorev1.VirtualMachine) {
	hotplugNames := map[string]struct{}{}
	for _, vol := range vm.Spec.Template.Spec.Volumes {
		if vol.DataVolume != nil && vol.DataVolume.Hotpluggable {
			hotplugNames[vol.Name] = struct{}{}
		}
	}

	var volumeStatus []kvcorev1.VolumeStatus
	existingHotplug := map[string]struct{}{}
	for _, vs := range vmi.Status.VolumeStatus {
		if vs.HotplugVolume == nil {
			volumeStatus = append(volumeStatus, vs)
			continue
		}
		if _, ok := hotplugNames[vs.Name]; ok {
			volumeStatus = append(volumeStatus, vs)
			existingHotplug[vs.Name] = struct{}{}
		}
	}
	for name := range hotplugNames {
		if _, ok := existingHotplug[name]; ok {
			continue
		}
		volumeStatus = append(volumeStatus, kvcorev1.VolumeStatus{
			Name:          name,
			HotplugVolume: &kvcorev1.HotplugVolumeStatus{},
			Phase:         kvcorev1.VolumeReady,
		})
	}
	vmi.Status.VolumeStatus = volumeStatus
}

func (cs *clientStub) CreateDataVolume(ctx context.Context, namespace string, dv *cdiv1.DataVolume) (*cdiv1.DataVolume, error) {
	if err := cs.rejected("CreateDataVolume"); err != nil {
		return nil, err
	}
	if cs.failHotplugDV && strings.HasPrefix(dv.Name, "hotplug-volume-") {
		return nil, fmt.Errorf("exceeded quota")
	}
	cs.createdDVs[objectFullName(namespace, dv.Name)] = dv.DeepCopy()
	return nil, nil
}

func (cs *clientStub) GetDataVolume(_ context.Context, namespace, name string) (*cdiv1.DataVolume, error) {
	if err := cs.rejected("GetDataVolume"); err != nil {
		return nil, err
	}
	dv, exists := cs.createdDVs[objectFullName(namespace, name)]
	if !exists {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "cdi.kubevirt.io", Resource: "datavolumes"}, name)
	}
	dv = dv.DeepCopy()
	dv.Status.Phase = cdiv1.Succeeded
	if cs.goldenImageCopyPending {
		dv.Status.Phase = cdiv1.CloneInProgress
	}
	if cs.failGoldenImageCopy {
		dv.Status.Phase = cdiv1.Failed
		dv.Status.Conditions = []cdiv1.DataVolumeCondition{{Type: cdiv1.DataVolumeReady, Message: "clone source pod failed"}}
	}
	return dv, nil
}

func (cs *clientStub) DeleteDataVolume(ctx context.Context, namespace, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cs.deletedDVs = append(cs.deletedDVs, objectFullName(namespace, name))
	return nil
}

func (cs *clientStub) DeletePersistentVolumeClaim(ctx context.Context, namespace, name string) error {
	return nil
}

func (cs *clientStub) ListNodes(ctx context.Context) (*corev1.NodeList, error) {
	nodeList := &corev1.NodeList{}
	itemCount := 2
	if cs.singleNode {
		itemCount = 1
	}
	for i := 0; i < itemCount; i++ {
		nodeList.Items = append(nodeList.Items, corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: fmt.Sprintf("node-%d", i),
			},
		})
	}

	return nodeList, nil
}

func (cs *clientStub) ListNamespaces(ctx context.Context) (*corev1.NamespaceList, error) {
	nsList := &corev1.NamespaceList{
		Items: []corev1.Namespace{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: testNamespace,
				},
			},
		},
	}
	return nsList, cs.listNamespacesErr
}

func (cs *clientStub) ListStorageClasses(_ context.Context) (*storagev1.StorageClassList, error) {
	scList := &storagev1.StorageClassList{
		Items: []storagev1.StorageClass{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: testScName,
					Annotations: map[string]string{
						shared.AnnDefaultVirtStorageClass: kubevirt.StrTrue,
						shared.AnnDefaultStorageClass:     kubevirt.StrFalse,
					},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: testScName2,
					Annotations: map[string]string{
						shared.AnnDefaultVirtStorageClass: kubevirt.StrFalse,
						shared.AnnDefaultStorageClass:     kubevirt.StrTrue,
					},
				},
			},
		},
	}

	if cs.unsetEfsStorageClass {
		scList.Items = append(scList.Items, storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "test-sc-unset-efs",
				Annotations: map[string]string{shared.AnnDefaultStorageClass: kubevirt.StrFalse},
			},
			Provisioner: efsSc,
			Parameters:  map[string]string{"uid": ""},
		})
	}

	return scList, nil
}

func (cs *clientStub) ListStorageProfiles(ctx context.Context) (*cdiv1.StorageProfileList, error) {
	spList := &cdiv1.StorageProfileList{
		Items: []cdiv1.StorageProfile{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: testScName,
				},
				Status: cdiv1.StorageProfileStatus{
					Provisioner:       &testScName,
					ClaimPropertySets: []cdiv1.ClaimPropertySet{{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}}},
				},
			},
		},
	}
	if cs.spIncomplete {
		spList.Items[0].Status.ClaimPropertySets = []cdiv1.ClaimPropertySet{}
		spList.Items[0].Spec.ClaimPropertySets = []cdiv1.ClaimPropertySet{
			{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}},
		}
	}
	return spList, nil
}

func (cs *clientStub) ListVolumeSnapshotClasses(ctx context.Context) (*snapshotv1.VolumeSnapshotClassList, error) {
	if cs.noVolumeSnapshotClasses {
		return &snapshotv1.VolumeSnapshotClassList{}, nil
	}
	vscList := &snapshotv1.VolumeSnapshotClassList{
		Items: []snapshotv1.VolumeSnapshotClass{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: testScName,
				},
				Driver: testScName,
			},
		},
	}
	return vscList, nil
}

func (cs *clientStub) ListDataImportCrons(ctx context.Context, namespace string) (*cdiv1.DataImportCronList, error) {
	if namespace != testNamespace {
		return &cdiv1.DataImportCronList{}, nil
	}

	dicList := &cdiv1.DataImportCronList{
		Items: []cdiv1.DataImportCron{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testDIC,
					Namespace: testNamespace,
				},
				Status: cdiv1.DataImportCronStatus{
					Conditions: []cdiv1.DataImportCronCondition{
						{
							Type: cdiv1.DataImportCronUpToDate,
							ConditionState: cdiv1.ConditionState{
								Status: corev1.ConditionTrue,
							},
						},
					},
				},
			},
		},
	}
	if cs.goldenImageOnSC2 {
		dic := *dicList.Items[0].DeepCopy()
		dic.Name, dic.Spec.ManagedDataSource = testDIC+"2", testGoldenImageOnSC2
		dicList.Items = append(dicList.Items, dic)
	}
	if cs.goldenImageSnapshotSC != "" {
		dicList.Items[0].Annotations = map[string]string{"cdi.kubevirt.io/storage.import.storageClass": cs.goldenImageSnapshotSC}
	}
	return dicList, nil
}

func (cs *clientStub) ListVirtualMachinesInstances(ctx context.Context, namespace string) (*kvcorev1.VirtualMachineInstanceList, error) {
	vmiList := &kvcorev1.VirtualMachineInstanceList{
		Items: []kvcorev1.VirtualMachineInstance{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:      testVMIName,
					Namespace: testNamespace,
				},
				Spec: kvcorev1.VirtualMachineInstanceSpec{
					Volumes: []kvcorev1.Volume{
						{
							Name: "test-vol",
							VolumeSource: kvcorev1.VolumeSource{
								PersistentVolumeClaim: &kvcorev1.PersistentVolumeClaimVolumeSource{
									PersistentVolumeClaimVolumeSource: corev1.PersistentVolumeClaimVolumeSource{
										ClaimName: "test-pvc",
									},
								},
							},
						},
					},
				},
				Status: kvcorev1.VirtualMachineInstanceStatus{
					Phase: kvcorev1.Running,
					Conditions: []kvcorev1.VirtualMachineInstanceCondition{
						{
							Type:   kvcorev1.VirtualMachineInstanceReady,
							Status: corev1.ConditionTrue,
						},
						{
							Type:   kvcorev1.VirtualMachineInstanceIsMigratable,
							Status: corev1.ConditionTrue,
						},
					},
				},
			},
		},
	}

	return vmiList, nil
}

func (cs *clientStub) GetNamespace(ctx context.Context, name string) (*corev1.Namespace, error) {
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	}
	return ns, nil
}

func (cs *clientStub) GetPersistentVolumeClaim(ctx context.Context, namespace, name string) (*corev1.PersistentVolumeClaim, error) {
	blockMode := corev1.PersistentVolumeBlock
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			VolumeMode:       &blockMode,
			StorageClassName: &testScName,
		},
		Status: corev1.PersistentVolumeClaimStatus{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
		},
	}

	if name == testGoldenImageOnSC2 {
		pvc.Spec.StorageClassName = &testScName2
	}
	if cs.goldenImageNoSC {
		pvc.Spec.StorageClassName = nil
	}

	if cs.failPvcBound || (cs.vmDiskPending && strings.HasSuffix(name, "-dv")) {
		pvc.Status.Phase = corev1.ClaimPending
	} else {
		pvc.Status.Phase = corev1.ClaimBound
	}

	if cs.copyCloneFallback && strings.HasPrefix(name, "golden-copy-") {
		pvc.Annotations = map[string]string{
			"cdi.kubevirt.io/cloneType":           "copy",
			"cdi.kubevirt.io/cloneFallbackReason": "provisioners differ",
		}
	}

	if cs.cloneFallback {
		pvc.Annotations = map[string]string{
			"cdi.kubevirt.io/cloneType":           "host-assisted",
			"cdi.kubevirt.io/cloneFallbackReason": "reason",
		}
	}

	return pvc, nil
}

func (cs *clientStub) GetPersistentVolume(ctx context.Context, name string) (*corev1.PersistentVolume, error) {
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-pv",
			Namespace: testNamespace,
		},
		Spec: corev1.PersistentVolumeSpec{},
	}
	if cs.unsetEfsStorageClass {
		pv.Spec.PersistentVolumeSource = corev1.PersistentVolumeSource{
			CSI: &corev1.CSIPersistentVolumeSource{
				Driver: efsSc,
			},
		}
		pv.Spec.StorageClassName = "test-sc-unset-efs"
	}

	return pv, nil
}

func (cs *clientStub) GetVolumeSnapshot(ctx context.Context, namespace, name string) (*snapshotv1.VolumeSnapshot, error) {
	if !cs.goldenImageSnapshot {
		return nil, nil
	}
	return &snapshotv1.VolumeSnapshot{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}, nil
}

func (cs *clientStub) GetCSIDriver(ctx context.Context, name string) (*storagev1.CSIDriver, error) {
	return nil, nil
}

func (cs *clientStub) GetDataSource(ctx context.Context, namespace, name string) (*cdiv1.DataSource, error) {
	das := &cdiv1.DataSource{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-das",
			Namespace: testNamespace,
		},
		Spec: cdiv1.DataSourceSpec{
			Source: cdiv1.DataSourceSource{
				PVC: &cdiv1.DataVolumeSourcePVC{
					Name:      "test-pvc",
					Namespace: testNamespace,
				},
			},
		},
		Status: cdiv1.DataSourceStatus{
			Conditions: []cdiv1.DataSourceCondition{
				{
					Type: cdiv1.DataSourceReady,
					ConditionState: cdiv1.ConditionState{
						Status: corev1.ConditionTrue,
					},
				},
			},
		},
	}
	if name == testGoldenImageOnSC2 {
		das.Spec.Source.PVC.Name = testGoldenImageOnSC2
	}
	if cs.goldenImageSnapshot && name != testGoldenImageOnSC2 {
		das.Spec.Source = cdiv1.DataSourceSource{
			Snapshot: &cdiv1.DataVolumeSourceSnapshot{Name: "test-snapshot", Namespace: testNamespace},
		}
	}
	if cs.dicNoDataSource {
		das.Spec.Source = cdiv1.DataSourceSource{}
	}
	if cs.dataSourceNotReady {
		das.Status.Conditions[0].Status = corev1.ConditionFalse
	}
	return das, nil
}

func (cs *clientStub) GetClusterVersion(ctx context.Context, name string) (*configv1.ClusterVersion, error) {
	ver := &configv1.ClusterVersion{
		Status: configv1.ClusterVersionStatus{
			History: []configv1.UpdateHistory{
				{
					State:   configv1.PartialUpdate,
					Version: "partial-version",
				},
				{
					State:   configv1.CompletedUpdate,
					Version: testOCPVersion,
				},
				{
					State:   configv1.CompletedUpdate,
					Version: "old-version",
				},
			},
		},
	}

	return ver, nil
}

func (cs *clientStub) CreateVirtualMachineSnapshot(ctx context.Context, namespace string,
	snapshot *snapshotv1alpha1.VirtualMachineSnapshot) (*snapshotv1alpha1.VirtualMachineSnapshot, error) {
	if err := cs.rejected("CreateVirtualMachineSnapshot"); err != nil {
		return nil, err
	}
	snapshot.Namespace = namespace
	snapshotFullName := objectFullName(snapshot.Namespace, snapshot.Name)
	cs.createdSnapshots[snapshotFullName] = snapshot
	vmFullName := objectFullName(namespace, snapshot.Spec.Source.Name)
	vm, exists := cs.createdVMs[vmFullName]
	if !exists {
		return nil, fmt.Errorf("virtual machine %s not found", vmFullName)
	}
	var includedVolumes []string
	for _, volume := range vm.Spec.Template.Spec.Volumes {
		includedVolumes = append(includedVolumes, volume.Name)
	}

	readyToUse := true
	creationTime := metav1.Time{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	snapshot.CreationTimestamp = creationTime

	phase := snapshotv1alpha1.Succeeded
	if cs.failSnapshot {
		phase = snapshotv1alpha1.Failed
		readyToUse = false
	}

	indications := []snapshotv1alpha1.Indication{
		snapshotv1alpha1.VMSnapshotOnlineSnapshotIndication,
		snapshotv1alpha1.VMSnapshotGuestAgentIndication,
	}

	snapshotVolumes := &snapshotv1alpha1.SnapshotVolumesLists{
		IncludedVolumes: includedVolumes,
		ExcludedVolumes: []string{},
	}

	snapshot.Status = &snapshotv1alpha1.VirtualMachineSnapshotStatus{
		Phase:           phase,
		ReadyToUse:      &readyToUse,
		CreationTime:    &creationTime,
		Indications:     indications,
		SnapshotVolumes: snapshotVolumes,
	}

	if cs.failSnapshot {
		msg := "VolumeSnapshotClass not found"
		snapshot.Status.Error = &snapshotv1alpha1.Error{Message: &msg}
	}
	return snapshot, nil
}

func (cs *clientStub) GetVirtualMachineSnapshot(ctx context.Context, namespace,
	name string) (*snapshotv1alpha1.VirtualMachineSnapshot, error) {
	snapshotFullName := objectFullName(namespace, name)
	snapshot, exists := cs.createdSnapshots[snapshotFullName]
	if !exists {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachinesnapshots"}, name)
	}
	return snapshot, nil
}

func (cs *clientStub) DeleteVirtualMachineSnapshot(ctx context.Context, namespace, name string) error {
	snapshotFullName := objectFullName(namespace, name)
	delete(cs.createdSnapshots, snapshotFullName)
	return nil
}

func (cs *clientStub) CreateVirtualMachineRestore(ctx context.Context, namespace string,
	restore *snapshotv1alpha1.VirtualMachineRestore) (*snapshotv1alpha1.VirtualMachineRestore, error) {
	if err := cs.rejected("CreateVirtualMachineRestore"); err != nil {
		return nil, err
	}
	restore.Namespace = namespace
	// 1. snapshot
	snapshotFullName := objectFullName(namespace, restore.Spec.VirtualMachineSnapshotName)
	snapshot, exists := cs.createdSnapshots[snapshotFullName]
	if !exists {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "snapshot.kubevirt.io", Resource: "virtualmachinesnapshots"},
			restore.Spec.VirtualMachineSnapshotName)
	}
	// 2. VM from snapshot source
	vmFullName := objectFullName(namespace, snapshot.Spec.Source.Name)
	vm, exists := cs.createdVMs[vmFullName]
	if !exists {
		return nil, fmt.Errorf("virtual machine %s not found", vmFullName)
	}
	// 3. build status from VM disks
	var restores []snapshotv1alpha1.VolumeRestore
	for _, vol := range vm.Spec.Template.Spec.Volumes {
		vsName := fmt.Sprintf("vs-%s", vol.Name)
		restores = append(restores, snapshotv1alpha1.VolumeRestore{
			VolumeName:                vol.Name,
			PersistentVolumeClaimName: vol.Name,
			VolumeSnapshotName:        vsName,
		})
	}
	var deletedDVs []string
	for _, dvt := range vm.Spec.DataVolumeTemplates {
		deletedDVs = append(deletedDVs, dvt.Name)
	}

	complete := true
	restoreTime := metav1.Time{Time: time.Date(2026, 1, 2, 3, 5, 6, 0, time.UTC)}
	if cs.failRestore {
		restores = nil
	}

	restore.Status = &snapshotv1alpha1.VirtualMachineRestoreStatus{
		Complete:           &complete,
		RestoreTime:        &restoreTime,
		Restores:           restores,
		DeletedDataVolumes: deletedDVs,
		Conditions: []snapshotv1alpha1.Condition{
			{
				Type:   snapshotv1alpha1.ConditionReady,
				Status: corev1.ConditionTrue,
			},
			{
				Type:   snapshotv1alpha1.ConditionProgressing,
				Status: corev1.ConditionFalse,
			},
		},
	}
	cs.createdRestores[objectFullName(namespace, restore.Name)] = restore
	return restore, nil
}

func (cs *clientStub) GetVirtualMachineRestore(ctx context.Context, namespace,
	name string) (*snapshotv1alpha1.VirtualMachineRestore, error) {
	if err := cs.rejected("GetVirtualMachineRestore"); err != nil {
		return nil, err
	}
	restoreFullName := objectFullName(namespace, name)
	restore, exists := cs.createdRestores[restoreFullName]
	if !exists {
		return nil, errors.NewNotFound(schema.GroupResource{Group: "snapshot.kubevirt.io", Resource: "virtualmachinerestores"}, name)
	}
	return restore, nil
}

func (cs *clientStub) DeleteVirtualMachineRestore(ctx context.Context, namespace, name string) error {
	restoreFullName := objectFullName(namespace, name)
	delete(cs.createdRestores, restoreFullName)
	return nil
}

func (cs *clientStub) ServesResource(_ schema.GroupVersionResource) (bool, error) {
	return true, nil
}

func (cs *clientStub) ListCDIs(ctx context.Context) (*cdiv1.CDIList, error) {
	cdis := &cdiv1.CDIList{
		Items: []cdiv1.CDI{
			{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app.kubernetes.io/version": testCNVVersion,
					},
				},
			},
		},
	}

	return cdis, nil
}

func (cs *clientStub) VMIName(namePrefix string) string {
	for _, vmi := range cs.createdVMs {
		if strings.Contains(vmi.Name, namePrefix) {
			return vmi.Name
		}
	}

	return ""
}

func newTestConfig() config.Config {
	return config.Config{
		PodName: testPodName,
		PodUID:  testPodUID,
	}
}

func objectFullName(namespace, name string) string {
	return fmt.Sprintf("%s/%s", namespace, name)
}

func newDiscovery(t *testing.T, client *clientStub, targetNames ...string) *shared.Discovery {
	t.Helper()

	classes, err := client.ListStorageClasses(context.Background())
	assert.NoError(t, err)

	defaultClass, multiple := shared.FindDefaultStorageClass(classes)
	assert.False(t, multiple)
	assert.NotNil(t, defaultClass)

	if len(targetNames) == 0 {
		targetNames = []string{defaultClass.Name}
	}
	return &shared.Discovery{
		StorageClasses:      classes,
		DefaultStorageClass: defaultClass.Name,
		TargetNames:         targetNames,
	}
}

func runChecks(t *testing.T, testCheckup *kubevirt.Checkup, discovery *shared.Discovery) (status.Results, error) {
	t.Helper()

	ctx := context.Background()
	results := status.Results{Cluster: status.NewClusterResults()}

	cluster, err := testCheckup.RunCluster(ctx, discovery)
	assert.NoError(t, err)
	assert.Equal(t, status.CheckPassed, cluster.KubeVirt.Status)
	results.Cluster.KubeVirtClusterResults = cluster
	problems := cluster.Failures()

	for _, name := range discovery.TargetNames {
		storageClass, err := shared.FindStorageClass(discovery.StorageClasses, name)
		assert.NoError(t, err)

		target := status.NewTargetResults(name, name == discovery.DefaultStorageClass)
		target.KubeVirt, err = testCheckup.RunTarget(ctx, &shared.Target{StorageClass: storageClass})
		problems = append(problems, target.KubeVirt.Failures()...)
		if err != nil {
			problems = append(problems, err.Error())
		}
		target.Complete()
		results.Targets = append(results.Targets, target)
	}

	if len(problems) == 0 {
		return results, nil
	}
	return results, fmt.Errorf("%s", strings.Join(problems, "\n"))
}
