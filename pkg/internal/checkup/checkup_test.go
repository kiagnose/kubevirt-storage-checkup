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

package checkup_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v4/apis/volumesnapshot/v1"
	configv1 "github.com/openshift/api/config/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/kubevirt"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/shared"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/config"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/reporter"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/status"
)

const (
	coordinatorStorageClass = "test-sc"
	coordinatorCSIDriver    = "test.csi.example.com"
)

type coordinatorClientStub struct {
	checkup.Client
	storageErr, discoveryErr, cdiErr error
	storageProfilesErr               error
	noKubeVirtAPI, noCDIAPI          bool
	noCDI, noDefault                 bool
	discoveryCalled, cdiCalled       bool
	csiName                          string
	extraStorageClass                string
	goldenImage                      bool
	firstClassDVErr                  error
	cancelOnCall                     string
	cancelAfterCall                  string
	cancel                           context.CancelFunc
}

func (c *coordinatorClientStub) cancelAfter(method string) {
	if method == c.cancelAfterCall {
		c.cancel()
	}
}

func (c *coordinatorClientStub) cancelOn(ctx context.Context, method string) error {
	if method != c.cancelOnCall {
		return nil
	}
	c.cancel()
	return ctx.Err()
}

func (c *coordinatorClientStub) ListStorageClasses(_ context.Context) (*storagev1.StorageClassList, error) {
	annotations := map[string]string{shared.AnnDefaultStorageClass: "true"}
	if c.noDefault {
		annotations = nil
	}
	list := &storagev1.StorageClassList{Items: []storagev1.StorageClass{{
		ObjectMeta:  metav1.ObjectMeta{Name: coordinatorStorageClass, Annotations: annotations},
		Provisioner: coordinatorCSIDriver,
	}}}
	if c.extraStorageClass != "" {
		list.Items = append(list.Items, storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{Name: c.extraStorageClass}, Provisioner: coordinatorCSIDriver,
		})
	}
	return list, c.storageErr
}

func (c *coordinatorClientStub) GetCSIDriver(ctx context.Context, name string) (*storagev1.CSIDriver, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.csiName = name
	if err := c.cancelOn(ctx, "GetCSIDriver"); err != nil {
		return nil, err
	}
	c.cancelAfter("GetCSIDriver")
	return &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: name}}, nil
}

func (c *coordinatorClientStub) ServesResource(resource schema.GroupVersionResource) (bool, error) {
	c.discoveryCalled = true
	c.cancelAfter("ServesResource")
	missing := (c.noKubeVirtAPI && resource.Resource == "virtualmachineinstances") || (c.noCDIAPI && resource.Resource == "cdis")
	return !missing, c.discoveryErr
}

func (c *coordinatorClientStub) ListCDIs(_ context.Context) (*cdiv1.CDIList, error) {
	c.cdiCalled = true
	result := &cdiv1.CDIList{}
	if !c.noCDI {
		result.Items = []cdiv1.CDI{{}}
	}
	return result, c.cdiErr
}

func (c *coordinatorClientStub) GetClusterVersion(_ context.Context, _ string) (*configv1.ClusterVersion, error) {
	return nil, errors.New("not an OpenShift cluster")
}

func (c *coordinatorClientStub) ListStorageProfiles(_ context.Context) (*cdiv1.StorageProfileList, error) {
	return &cdiv1.StorageProfileList{}, c.storageProfilesErr
}

func (c *coordinatorClientStub) ListVolumeSnapshotClasses(_ context.Context) (*snapshotv1.VolumeSnapshotClassList, error) {
	return &snapshotv1.VolumeSnapshotClassList{}, nil
}

func (c *coordinatorClientStub) ListNamespaces(_ context.Context) (*corev1.NamespaceList, error) {
	return &corev1.NamespaceList{}, nil
}

func (c *coordinatorClientStub) GetNamespace(_ context.Context, name string) (*corev1.Namespace, error) {
	if c.goldenImage {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}, nil
	}
	return nil, k8serrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, name)
}

func (c *coordinatorClientStub) ListDataImportCrons(_ context.Context, _ string) (*cdiv1.DataImportCronList, error) {
	return &cdiv1.DataImportCronList{Items: []cdiv1.DataImportCron{{Status: cdiv1.DataImportCronStatus{
		Conditions: []cdiv1.DataImportCronCondition{{
			Type: cdiv1.DataImportCronUpToDate, ConditionState: cdiv1.ConditionState{Status: corev1.ConditionTrue},
		}},
	}}}}, nil
}

func (c *coordinatorClientStub) GetDataSource(_ context.Context, namespace, _ string) (*cdiv1.DataSource, error) {
	return &cdiv1.DataSource{
		Spec: cdiv1.DataSourceSpec{Source: cdiv1.DataSourceSource{PVC: &cdiv1.DataVolumeSourcePVC{Namespace: namespace, Name: "golden"}}},
		Status: cdiv1.DataSourceStatus{Conditions: []cdiv1.DataSourceCondition{{
			Type: cdiv1.DataSourceReady, ConditionState: cdiv1.ConditionState{Status: corev1.ConditionTrue},
		}}},
	}, nil
}

func (c *coordinatorClientStub) GetDataVolume(_ context.Context, _, _ string) (*cdiv1.DataVolume, error) {
	c.cancelAfter("GetDataVolume")
	return &cdiv1.DataVolume{}, nil
}

func (c *coordinatorClientStub) CreateDataVolume(ctx context.Context, _ string, dv *cdiv1.DataVolume) (*cdiv1.DataVolume, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.firstClassDVErr != nil && *dv.Spec.Storage.StorageClassName == coordinatorStorageClass {
		return nil, c.firstClassDVErr
	}
	return nil, c.cancelOn(ctx, "CreateDataVolume")
}

func (c *coordinatorClientStub) GetPersistentVolumeClaim(ctx context.Context, namespace, name string) (
	*corev1.PersistentVolumeClaim, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}, nil
}

func (c *coordinatorClientStub) DeleteDataVolume(ctx context.Context, _, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.cancelAfter("DeleteDataVolume")
	return nil
}

func TestCoordinatorCheckupBoundaries(t *testing.T) {
	cdiResource := schema.GroupResource{Group: "cdi.kubevirt.io", Resource: "cdis"}
	storageErr := errors.New("storage API unavailable")
	discoveryErr := errors.New("discovery unavailable")
	cdiForbidden := k8serrors.NewForbidden(cdiResource, "", errors.New("access denied"))

	tests := []struct {
		name                string
		storageErr          error
		discoveryErr        error
		cdiErr              error
		noKubeVirtAPI       bool
		noCDIAPI, noCDI     bool
		wantErr             error
		wantDiscovery       bool
		wantCDI             bool
		wantKubeVirt        string
		wantKubeVirtMessage string
	}{
		{name: "k8s checkup failure prevents KubeVirt calls", storageErr: storageErr, wantErr: storageErr},
		{
			name: "missing KubeVirt API skips KubeVirt checkup", noKubeVirtAPI: true, noCDIAPI: true, wantDiscovery: true,
			wantKubeVirt: status.CheckNotRun, wantKubeVirtMessage: kubevirt.MessageNotRunKubeVirtAPIUnavailable,
		},
		{
			name: "missing CDI API fails", noCDIAPI: true, wantDiscovery: true,
			wantKubeVirt: status.CheckFailed, wantKubeVirtMessage: kubevirt.ErrCDIAPIUnavailable,
		},
		{
			name: "no CDI installation fails", noCDI: true, wantDiscovery: true, wantCDI: true,
			wantKubeVirt: status.CheckFailed, wantKubeVirtMessage: kubevirt.ErrNoCDIInstallation,
		},
		{
			name: "discovery error is propagated", discoveryErr: discoveryErr, wantErr: discoveryErr, wantDiscovery: true,
			wantKubeVirt: status.CheckNotRun,
		},
		{
			name: "CDI permission error is propagated", cdiErr: cdiForbidden, wantErr: cdiForbidden,
			wantDiscovery: true, wantCDI: true,
			wantKubeVirt: status.CheckNotRun,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := &coordinatorClientStub{
				storageErr: tc.storageErr, discoveryErr: tc.discoveryErr, cdiErr: tc.cdiErr,
				noKubeVirtAPI: tc.noKubeVirtAPI, noCDIAPI: tc.noCDIAPI, noCDI: tc.noCDI,
			}
			cfg := config.Config{StorageClass: coordinatorStorageClass}
			runner := checkup.New(client, "target-ns", cfg)

			require.NoError(t, runner.Setup(context.Background()))
			require.Equal(t, status.NewClusterResults(), runner.Results().Cluster)

			err := runner.Run(context.Background())
			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			case tc.wantKubeVirt == status.CheckFailed:
				require.EqualError(t, err, tc.wantKubeVirtMessage)
			default:
				require.NoError(t, err)
			}

			require.Equal(t, tc.wantDiscovery, client.discoveryCalled)
			require.Equal(t, tc.wantCDI, client.cdiCalled)

			results := runner.Results()
			formatted := reporter.FormatResults(results)

			if tc.storageErr != nil {
				require.Empty(t, client.csiName)
				require.Empty(t, results.Targets)
				require.Equal(t, status.CheckFailed, results.Cluster.DefaultStorageClass.Status)
				require.Contains(t, results.Cluster.DefaultStorageClass.Message, storageErr.Error())
				require.Equal(t, "list StorageClasses: "+storageErr.Error(), results.Cluster.Error)
				require.NoError(t, runner.Teardown(context.Background()))
				return
			}

			require.Len(t, results.Targets, 1)
			target := results.Targets[0]
			require.Equal(t, coordinatorCSIDriver, client.csiName)
			require.True(t, target.Default)
			require.Equal(t, status.CheckPassed, target.K8s.Status)
			require.Equal(t, tc.wantKubeVirt, results.Cluster.KubeVirt.Status)
			requireKubeVirtNotRunOnTarget(t, results, tc.wantErr, tc.wantKubeVirtMessage)

			require.Equal(t, coordinatorStorageClass, formatted[reporter.SelectedStorageClassKey])
			require.Equal(t, coordinatorStorageClass, formatted[reporter.DefaultStorageClassKey])
			require.Equal(t, coordinatorCSIDriver, formatted[reporter.K8sProvisionerKey])
			require.Equal(t, target.K8s.Checks.StorageClassDiscovery.Message, formatted[reporter.K8sStorageClassDiscoveryKey])
			require.Equal(t, target.K8s.Checks.CSIDriverDiscovery.Message, formatted[reporter.K8sCSIDriverDiscoveryKey])

			require.NoError(t, runner.Teardown(context.Background()))
		})
	}
}

func requireKubeVirtNotRunOnTarget(t *testing.T, results status.Results, wantErr error, wantMessage string) {
	t.Helper()
	target := results.Targets[0]

	want := results.Cluster.KubeVirt
	if wantErr != nil {
		want = status.NotRunBecause(status.ReasonRunStopped, "Not run - "+results.Cluster.Error)
	}
	require.Equal(t, want, target.KubeVirt.Outcome)
	require.Equal(t, map[string]string{
		reporter.K8sStatusKey:       status.CheckPassed,
		reporter.KubeVirtStatusKey:  want.Status,
		reporter.KubeVirtMessageKey: want.Message,
	}, reporter.SummaryKeys(results))

	if wantErr == nil {
		require.Empty(t, results.Cluster.Error)
		require.Equal(t, wantMessage, want.Message)
		require.Equal(t, status.MostSevere(status.CheckPassed, want.Status), target.Status)
		return
	}
	require.Contains(t, results.Cluster.Error, wantErr.Error())
	require.Equal(t, status.CheckNotRun, target.Status)
	require.Equal(t, status.ReasonRunStopped, target.Reason)
}

func TestCoordinatorReportsEveryStorageClass(t *testing.T) {
	client := &coordinatorClientStub{noKubeVirtAPI: true}
	cfg := config.Config{StorageClass: "missing", StorageClasses: []string{coordinatorStorageClass}}
	runner := checkup.New(client, "target-ns", cfg)

	err := runner.Run(context.Background())
	require.ErrorContains(t, err, `[missing] storage class "missing" not found`)

	results := runner.Results()
	require.Len(t, results.Targets, 2)

	missing, usable := results.Targets[0], results.Targets[1]
	require.Equal(t, "missing", reporter.FormatResults(results)[reporter.SelectedStorageClassKey], "the flat keys show the first one")
	require.Equal(t, coordinatorStorageClass, usable.StorageClass)
	require.Equal(t, kubevirt.MessageNotRunKubeVirtAPIUnavailable, results.Cluster.KubeVirt.Message)

	require.Equal(t, status.CheckPassed, usable.K8s.Status)
	require.Equal(t, results.Cluster.KubeVirt, usable.KubeVirt.Outcome)
	require.Equal(t, status.CheckPassed, usable.Status)

	require.Equal(t, "missing", missing.StorageClass)
	require.Equal(t, status.CheckFailed, missing.K8s.Status)
	require.Equal(t, status.CheckFailed, missing.K8s.Checks.StorageClassDiscovery.Status)
	require.Equal(t, `storage class "missing" not found`, missing.K8s.Checks.StorageClassDiscovery.Message)
	require.Equal(t, status.NotRunBecause(status.ReasonK8sChecksFailed, checkup.MessageNotRunK8sChecksFailed), missing.KubeVirt.Outcome)
	require.Equal(t, status.CheckFailed, missing.Status)
}

func TestCoordinatorContinuesAfterKubeVirtAPIError(t *testing.T) {
	client := &coordinatorClientStub{extraStorageClass: "second", firstClassDVErr: errors.New("exceeded quota")}
	cfg := config.Config{StorageClass: coordinatorStorageClass, StorageClasses: []string{"second"}}
	runner := checkup.New(client, "target-ns", cfg)

	require.ErrorIs(t, runner.Run(context.Background()), client.firstClassDVErr)

	results := runner.Results()
	require.Empty(t, results.Cluster.Error)
	require.Len(t, results.Targets, 2)
	require.Equal(t, status.APIError(client.firstClassDVErr), results.Targets[0].KubeVirt.Checks.PVCBound)
	require.Equal(t, status.CheckFailed, results.Targets[0].Status)
	require.Equal(t, status.CheckPassed, results.Targets[1].Status)
}

func TestCoordinatorWithoutUsableStorageClassStillChecksKubeVirt(t *testing.T) {
	client := &coordinatorClientStub{noDefault: true, noCDI: true}
	runner := checkup.New(client, "target-ns", config.Config{})

	err := runner.Run(context.Background())
	require.ErrorContains(t, err, shared.ErrNoDefaultStorageClass)

	results := runner.Results()
	require.Empty(t, results.Targets)
	require.Equal(t, status.CheckFailed, results.Cluster.DefaultStorageClass.Status)
	require.True(t, client.cdiCalled, "KubeVirt cluster checks must run without a usable StorageClass")
	require.Equal(t, kubevirt.ErrNoCDIInstallation, results.Cluster.KubeVirt.Message)
	require.Equal(t, shared.ErrNoDefaultStorageClass, reporter.FormatResults(results)[reporter.DefaultStorageClassKey])
}

func TestCoordinatorReportsKubeVirtClusterCheckError(t *testing.T) {
	profilesErr := errors.New("storageprofiles.cdi.kubevirt.io is forbidden")
	client := &coordinatorClientStub{storageProfilesErr: profilesErr}
	cfg := config.Config{StorageClass: coordinatorStorageClass, StorageClasses: []string{"missing"}}
	runner := checkup.New(client, "target-ns", cfg)

	err := runner.Run(context.Background())
	require.ErrorIs(t, err, profilesErr)

	results := runner.Results()
	require.Equal(t, status.CheckPassed, results.Cluster.KubeVirt.Status)
	require.Equal(t, kubevirt.MessageKubeVirtAvailable, results.Cluster.KubeVirt.Message)
	require.Equal(t, profilesErr.Error(), results.Cluster.Error)

	require.Len(t, results.Targets, 2)
	usable, missing := results.Targets[0], results.Targets[1]
	require.Equal(t, status.CheckPassed, usable.K8s.Status)
	require.Equal(t, status.CheckNotRun, usable.KubeVirt.Status)
	require.Equal(t, status.ReasonRunStopped, usable.KubeVirt.Reason)
	require.Equal(t, status.CheckNotRun, usable.Status)

	require.Equal(t, status.CheckFailed, missing.K8s.Status)
	require.Equal(t, status.CheckNotRun, missing.KubeVirt.Status)
	require.Equal(t, status.CheckFailed, missing.Status)

	summary := reporter.NewReport(results, false).Summary
	require.Equal(t, status.CheckFailed, summary.Status)
	require.Empty(t, summary.FailedClusterChecks)
	require.Equal(t, status.Names{"missing"}, summary.FailedStorageClasses)
	require.Equal(t, status.Names{coordinatorStorageClass}, summary.NotRunStorageClasses)
	require.Empty(t, summary.PassedStorageClasses)

	require.NoError(t, runner.Teardown(context.Background()))
}

func TestCoordinatorStopsWhenTimeoutExpiresBetweenStorageClasses(t *testing.T) {
	tests := []struct {
		name, cancelAfterCall string
		wantFirst             string
	}{
		{name: "after the k8s checks", cancelAfterCall: "GetCSIDriver", wantFirst: status.CheckNotRun},
		{name: "after the KubeVirt checks", cancelAfterCall: "DeleteDataVolume", wantFirst: status.CheckPassed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client := &coordinatorClientStub{extraStorageClass: "second", cancelAfterCall: tc.cancelAfterCall, cancel: cancel}
			cfg := config.Config{StorageClass: coordinatorStorageClass, StorageClasses: []string{"second"}}
			runner := checkup.New(client, "target-ns", cfg)

			require.ErrorIs(t, runner.Run(ctx), context.Canceled)

			results := runner.Results()
			require.Equal(t, context.Canceled.Error(), results.Cluster.Error)
			require.Len(t, results.Targets, 2)
			first, second := results.Targets[0], results.Targets[1]
			require.Equal(t, tc.wantFirst, first.Status)
			require.NotEqual(t, status.ReasonAPIError, first.K8s.Reason)
			require.NotEqual(t, status.ReasonAPIError, first.KubeVirt.Reason)
			require.Equal(t, status.CheckNotRun, second.Status)
			require.Equal(t, status.ReasonRunStopped, second.KubeVirt.Reason)

			summary := reporter.NewReport(results, false).Summary
			require.Empty(t, summary.FailedStorageClasses)
			require.Contains(t, summary.NotRunStorageClasses, "second")
		})
	}
}

func TestCoordinatorReportsTimeoutInLastStorageClass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &coordinatorClientStub{extraStorageClass: "second", goldenImage: true, cancelAfterCall: "GetDataVolume", cancel: cancel}
	runner := checkup.New(client, "target-ns", config.Config{StorageClass: "second"})

	require.ErrorIs(t, runner.Run(ctx), context.Canceled)

	results := runner.Results()
	require.Equal(t, context.Canceled.Error(), results.Cluster.Error)
	require.Len(t, results.Targets, 1)
	require.Equal(t, status.CheckFailed, results.Targets[0].KubeVirt.Checks.GoldenImageCopy.Status)
	require.Empty(t, results.Targets[0].KubeVirt.Checks.GoldenImageCopy.Reason, "a timeout is not an API error")
	require.Equal(t, status.CheckFailed, results.Targets[0].Status)
}

func TestCoordinatorReportsTimeoutWhenKubeVirtChecksDoNotRun(t *testing.T) {
	tests := []struct {
		name            string
		cancelAfterCall string
		noKubeVirtAPI   bool
		storageClasses  []string
		wantStatuses    []string
		wantReason      string
	}{
		{name: "KubeVirt is not installed", cancelAfterCall: "ServesResource", noKubeVirtAPI: true,
			storageClasses: []string{coordinatorStorageClass}, wantStatuses: []string{status.CheckNotRun}, wantReason: status.ReasonRunStopped},
		{name: "the k8s checks of the last one failed", cancelAfterCall: "DeleteDataVolume",
			storageClasses: []string{coordinatorStorageClass, "missing"}, wantStatuses: []string{status.CheckPassed, status.CheckFailed},
			wantReason: status.ReasonK8sChecksFailed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client := &coordinatorClientStub{noKubeVirtAPI: tc.noKubeVirtAPI, cancelAfterCall: tc.cancelAfterCall, cancel: cancel}
			runner := checkup.New(client, "target-ns", config.Config{StorageClasses: tc.storageClasses})

			require.ErrorIs(t, runner.Run(ctx), context.Canceled)

			results := runner.Results()
			require.Equal(t, context.Canceled.Error(), results.Cluster.Error)
			require.Len(t, results.Targets, len(tc.wantStatuses))
			for i, want := range tc.wantStatuses {
				require.Equal(t, want, results.Targets[i].Status, results.Targets[i].StorageClass)
			}
			require.Equal(t, tc.wantReason, results.Targets[len(results.Targets)-1].KubeVirt.Reason)
		})
	}
}

func TestCoordinatorReportsStorageClassNotReachedBeforeTimeout(t *testing.T) {
	for _, cancelOnCall := range []string{"GetCSIDriver", "CreateDataVolume"} {
		t.Run("canceled in "+cancelOnCall, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client := &coordinatorClientStub{extraStorageClass: "second", cancelOnCall: cancelOnCall, cancel: cancel}
			cfg := config.Config{StorageClass: coordinatorStorageClass, StorageClasses: []string{"second"}}
			runner := checkup.New(client, "target-ns", cfg)

			err := runner.Run(ctx)
			require.ErrorIs(t, err, context.Canceled)
			require.Equal(t, 1, strings.Count(err.Error(), context.Canceled.Error()), "the error must be reported once")

			results := runner.Results()
			require.Equal(t, context.Canceled.Error(), results.Cluster.Error)
			require.Len(t, results.Targets, 2)
			require.Equal(t, status.CheckFailed, results.Targets[0].Status)
			require.Equal(t, "second", results.Targets[1].StorageClass)
			require.Equal(t, status.CheckNotRun, results.Targets[1].Status)

			summary := reporter.NewReport(results, false).Summary
			require.Equal(t, status.Names{coordinatorStorageClass}, summary.FailedStorageClasses)
			require.Equal(t, status.Names{"second"}, summary.NotRunStorageClasses)
			require.Empty(t, summary.PassedStorageClasses)
		})
	}
}
