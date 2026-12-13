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

package reporter_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	assert "github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	kconfigmap "github.com/kiagnose/kiagnose/kiagnose/configmap"
	kstatus "github.com/kiagnose/kiagnose/kiagnose/status"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/reporter"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/status"
)

const (
	testNamespace     = "target-ns"
	testConfigMapName = "storage-checkup-config"
	failureReason1    = "some reason"
	failureReason2    = "some other reason"
	reportDataKey     = "status.result." + reporter.ReportKey
)

func TestReportShouldSucceed(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(newConfigMap())
	testReporter := reporter.New(fakeClient, testNamespace, testConfigMapName)

	assert.NoError(t, testReporter.Report(status.Status{}))
}

func newTestResults() status.Results {
	results := status.Results{Cluster: status.NewClusterResults(), Targets: []status.TargetResults{
		status.NewTargetResults("test_sc", true),
	}}

	cluster := &results.Cluster
	cluster.OCPVersion = "1.2.3"
	cluster.CNVVersion = "4.5.6"
	cluster.KubeVirt = status.Passed("available")
	cluster.DefaultStorageClass = status.Passed("test_sc")
	cluster.StorageProfiles = status.StorageProfileLists{
		WithSpecClaimPropertySets:  []string{"sc3", "sc4"},
		WithSmartClone:             []string{"sc4", "sc5"},
		WithRWX:                    []string{"sc5", "sc6"},
		MissingVolumeSnapshotClass: []string{"sc7", "sc8"},
	}
	cluster.Checks.StorageProfilesWithEmptyClaimPropertySets = status.NewListResult([]string{"sc1", "sc2"}, status.Failed("empty"))
	cluster.Checks.GoldenImagesNotUpToDate = status.NewListResult([]string{"dic1", "dic2"}, status.Failed("not up to date"))
	cluster.Checks.GoldenImagesNoDataSource = status.NewListResult([]string{"dic3"}, status.Failed("no data source"))
	cluster.Checks.VMsWithNonVirtRbdStorageClass = status.NewListResult([]string{"vm1", "vm2"}, status.Warning("non virt"))
	cluster.Checks.VMsWithUnsetEfsStorageClass = status.NewListResult([]string{"vm3", "vm4"}, status.Failed("unset efs"))

	target := &results.Targets[0]
	target.K8s.Provisioner = "csi.example.com"
	target.K8s.Checks.StorageClassDiscovery = status.Passed("found")
	checks := &target.KubeVirt.Checks
	checks.PVCBound = status.Passed("ok")
	checks.VMBootFromGoldenImage = status.Passed("ok")
	checks.VMVolumeClone.Outcome = status.Passed("snapshot")
	checks.VMLiveMigration = status.Passed("success")
	hotplug := &checks.VMHotplugVolume
	hotplug.Attach, hotplug.Detach = status.Passed("ready"), status.Failed("fail")
	hotplug.Outcome = status.Combine(hotplug.Attach, hotplug.Detach)
	checks.ConcurrentVMBoot.Outcome = status.Passed("ok")
	checks.VMSnapshot.Outcome = status.Skipped(status.ReasonSkippedByConfig, "skipped")
	checks.VMRestore.Outcome = status.Skipped(status.ReasonSkippedByConfig, "skipped")
	target.K8s.Complete(nil)
	target.KubeVirt.Complete(nil)
	target.Complete()

	return results
}

func expectedFlatResults() map[string]string {
	return map[string]string{
		"status.result.selectedStorageClass":                      "test_sc",
		"status.result.k8s.provisioner":                           "csi.example.com",
		"status.result.k8s.csiDriverDiscovery":                    "",
		"status.result.k8s.storageClassDiscovery":                 "found",
		"status.result.ocpVersion":                                "1.2.3",
		"status.result.cnvVersion":                                "4.5.6",
		"status.result.defaultStorageClass":                       "test_sc",
		"status.result.pvcBound":                                  "ok",
		"status.result.storageProfilesWithEmptyClaimPropertySets": "sc1\nsc2",
		"status.result.storageProfilesWithSpecClaimPropertySets":  "sc3\nsc4",
		"status.result.storageProfilesWithSmartClone":             "sc4\nsc5",
		"status.result.storageProfilesWithRWX":                    "sc5\nsc6",
		"status.result.storageProfileMissingVolumeSnapshotClass":  "sc7\nsc8",
		"status.result.goldenImagesNotUpToDate":                   "dic1\ndic2",
		"status.result.goldenImagesNoDataSource":                  "dic3",
		"status.result.vmsWithNonVirtRbdStorageClass":             "vm1\nvm2",
		"status.result.vmsWithUnsetEfsStorageClass":               "vm3\nvm4",
		"status.result.vmBootFromGoldenImage":                     "ok",
		"status.result.vmVolumeClone":                             "snapshot",
		"status.result.vmLiveMigration":                           "success",
		"status.result.vmHotplugVolume":                           "ready\nfail",
		"status.result.concurrentVMBoot":                          "ok",
		"status.result.vmSnapshot":                                "skipped",
		"status.result.vmRestore":                                 "skipped",
		"status.result.k8s.status":                                "passed",
		"status.result.kubevirt.status":                           "failed",
		"status.result.kubevirt.message":                          "",
	}
}

func TestReportShouldSuccessfullyReportResults(t *testing.T) {
	t.Run("on checkup success", func(t *testing.T) {
		fakeClient := fake.NewSimpleClientset(newConfigMap())
		testReporter := reporter.New(fakeClient, testNamespace, testConfigMapName)
		checkupStatus := status.Status{Status: kstatus.Status{StartTimestamp: time.Now()}}
		assert.NoError(t, testReporter.Report(checkupStatus))
		checkupStatus.FailureReason = []string{}
		checkupStatus.CompletionTimestamp = time.Now()
		checkupStatus.Results = newTestResults()
		assert.NoError(t, testReporter.Report(checkupStatus))

		expectedReportData := expectedFlatResults()
		expectedReportData["status.succeeded"] = strconv.FormatBool(true)
		expectedReportData["status.failureReason"] = ""
		expectedReportData["status.startTimestamp"] = timestamp(checkupStatus.StartTimestamp)
		expectedReportData["status.completionTimestamp"] = timestamp(checkupStatus.CompletionTimestamp)
		data := getCheckupData(t, fakeClient)
		report := decodeReport(t, data)
		delete(data, reportDataKey)
		assert.Equal(t, expectedReportData, data)

		assert.Equal(t, reporter.ReportVersion, report.Version)
		assert.Equal(t, status.CheckPassed, report.Summary.Status)
		assert.Len(t, report.StorageClasses, 1)
		kubeVirt := report.StorageClasses["test_sc"].KubeVirt
		assert.Equal(t, status.CheckFailed, kubeVirt.Status)
		assert.Equal(t, status.Passed("ready"), kubeVirt.Checks.VMHotplugVolume.Attach)
		assert.Equal(t, status.Failed("fail"), kubeVirt.Checks.VMHotplugVolume.Detach)
	})
	t.Run("on checkup failure", func(t *testing.T) {
		fakeClient := fake.NewSimpleClientset(newConfigMap())
		testReporter := reporter.New(fakeClient, testNamespace, testConfigMapName)

		var checkupStatus status.Status
		checkupStatus.StartTimestamp = time.Now()
		assert.NoError(t, testReporter.Report(checkupStatus))

		checkupStatus.FailureReason = []string{failureReason1}
		checkupStatus.CompletionTimestamp = time.Now()
		assert.NoError(t, testReporter.Report(checkupStatus))

		expectedReportData := map[string]string{
			"status.succeeded":           strconv.FormatBool(false),
			"status.failureReason":       failureReason1,
			"status.startTimestamp":      timestamp(checkupStatus.StartTimestamp),
			"status.completionTimestamp": timestamp(checkupStatus.CompletionTimestamp),
		}
		data := getCheckupData(t, fakeClient)
		report := decodeReport(t, data)
		delete(data, reportDataKey)
		assert.Equal(t, expectedReportData, data)
		assert.Equal(t, status.CheckFailed, report.Summary.Status)
		assert.Empty(t, report.StorageClasses)
	})

	t.Run("on checkup with multiple failures", func(t *testing.T) {
		fakeClient := fake.NewSimpleClientset(newConfigMap())
		testReporter := reporter.New(fakeClient, testNamespace, testConfigMapName)

		var checkupStatus status.Status
		checkupStatus.StartTimestamp = time.Now()
		checkupStatus.CompletionTimestamp = time.Now()
		assert.NoError(t, testReporter.Report(checkupStatus))

		checkupStatus.FailureReason = []string{failureReason1, failureReason2}
		assert.NoError(t, testReporter.Report(checkupStatus))

		expectedReportData := map[string]string{
			"status.succeeded":           strconv.FormatBool(false),
			"status.failureReason":       failureReason1 + "," + failureReason2,
			"status.startTimestamp":      timestamp(checkupStatus.StartTimestamp),
			"status.completionTimestamp": timestamp(checkupStatus.CompletionTimestamp),
		}

		data := getCheckupData(t, fakeClient)
		decodeReport(t, data)
		delete(data, reportDataKey)
		assert.Equal(t, expectedReportData, data)
	})
}

func TestReportSummaryKeys(t *testing.T) {
	const kubeVirtMissing = "Not run - KubeVirt API is not available"
	notRun := status.Results{Targets: []status.TargetResults{status.NewTargetResults("test_sc", true)}}
	notRun.Targets[0].K8s.Status = status.CheckPassed
	notRun.Targets[0].KubeVirt.Outcome = status.NotRunBecause(status.ReasonKubeVirtUnavailable, kubeVirtMissing)

	tests := []struct {
		name                                   string
		results                                status.Results
		wantK8s, wantKubeVirt, wantKubeVirtMsg string
	}{
		{
			name:    "KubeVirt checks ran",
			results: newTestResults(),
			wantK8s: status.CheckPassed, wantKubeVirt: status.CheckFailed,
		},
		{
			name:    "KubeVirt checks did not run",
			results: notRun,
			wantK8s: status.CheckPassed, wantKubeVirt: status.CheckNotRun, wantKubeVirtMsg: kubeVirtMissing,
		},
		{
			name:    "no storage class validated",
			results: status.Results{Cluster: status.NewClusterResults()},
			wantK8s: status.CheckNotRun, wantKubeVirt: status.CheckNotRun, wantKubeVirtMsg: reporter.MessageNotRunNoStorageClass,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, map[string]string{
				reporter.K8sStatusKey:       tc.wantK8s,
				reporter.KubeVirtStatusKey:  tc.wantKubeVirt,
				reporter.KubeVirtMessageKey: tc.wantKubeVirtMsg,
			}, reporter.SummaryKeys(tc.results))
		})
	}
}

func TestNewReportSummary(t *testing.T) {
	results := newTestResults()
	for _, name := range []string{"z_sc", "a_sc"} {
		passing := status.NewTargetResults(name, false)
		passing.K8s.Checks.StorageClassDiscovery = status.Passed("found")
		passing.K8s.Complete(nil)
		passing.Complete()
		results.Targets = append(results.Targets, passing)
	}
	results.Targets = append(results.Targets, status.NewTargetResults("unreached_sc", false))

	report := reporter.NewReport(results, false)

	assert.Equal(t, status.CheckFailed, report.Summary.Status)
	assert.Equal(t, status.Names{"storageProfilesWithEmptyClaimPropertySets", "goldenImagesNotUpToDate",
		"goldenImagesNoDataSource", "vmsWithUnsetEfsStorageClass"}, report.Summary.FailedClusterChecks)
	assert.Equal(t, status.Names{"test_sc"}, report.Summary.FailedStorageClasses)
	assert.Equal(t, status.Names{"z_sc", "a_sc"}, report.Summary.PassedStorageClasses, "in validation order")
	assert.Equal(t, status.Names{"unreached_sc"}, report.Summary.NotRunStorageClasses)
	assert.Len(t, report.StorageClasses, len(results.Targets))
	for _, target := range results.Targets {
		assert.Equal(t, target.StorageClassResults, report.StorageClasses[target.StorageClass], target.StorageClass)
	}
}

func TestReportEncodesTypedResults(t *testing.T) {
	results := newTestResults()
	checks := &results.Targets[0].KubeVirt.Checks
	checks.VMVolumeClone = status.CloneResult{Outcome: status.Passed("ok"), Type: "csi-clone"}
	checks.VMSnapshot = status.SnapshotResult{Outcome: status.Passed("ok"), ReadyDurationMs: new(int64(4200))}

	payload, err := json.Marshal(reporter.NewReport(results, true))
	assert.NoError(t, err)
	assert.Contains(t, string(payload), `"storageClasses":{"test_sc":{"status":"failed","default":true,"k8s":{"status":"passed"`)
	assert.Contains(t, string(payload), `"vmVolumeClone":{"status":"passed","message":"ok","type":"csi-clone"}`)
	assert.Contains(t, string(payload), `"vmSnapshot":{"status":"passed","message":"ok","readyDurationMs":4200,`+
		`"indications":[],"includedVolumes":[],"excludedVolumes":[]}`)
}

func TestReportGivesEveryCheckAStatus(t *testing.T) {
	results := status.Results{
		Cluster: status.NewClusterResults(),
		Targets: []status.TargetResults{status.NewTargetResults("sc-a", true)},
	}
	payload, err := json.Marshal(reporter.NewReport(results, false))
	assert.NoError(t, err)
	assert.NotContains(t, string(payload), `"status":""`)
}

func TestReportEncodesEmptyListsAsArrays(t *testing.T) {
	payload, err := json.Marshal(reporter.NewReport(status.Results{}, true))
	assert.NoError(t, err)

	var decoded map[string]any
	assert.NoError(t, json.Unmarshal(payload, &decoded))
	assert.Equal(t, map[string]any{}, decoded["storageClasses"])
	summary := decoded["summary"].(map[string]any)
	assert.Equal(t, []any{}, summary["failedStorageClasses"])
	assert.Equal(t, []any{}, summary["notRunStorageClasses"])
	items := decoded["cluster"].(map[string]any)["checks"].(map[string]any)["goldenImagesNotUpToDate"].(map[string]any)["items"]
	assert.Equal(t, []any{}, items)
}

func TestReportReplacesStorageClassKeysOfEarlierRun(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(newConfigMap())

	firstRun := status.Status{Status: kstatus.Status{StartTimestamp: time.Now()}}
	firstReporter := reporter.New(fakeClient, testNamespace, testConfigMapName)
	assert.NoError(t, firstReporter.Report(firstRun))
	firstRun.CompletionTimestamp = time.Now()
	firstRun.Results = newTestResults()
	firstRun.Results.Targets[0].K8s.Checks.CSIDriverDiscovery = status.Passed("CSIDriver found")
	assert.NoError(t, firstReporter.Report(firstRun))

	secondRun := status.Status{Status: kstatus.Status{StartTimestamp: time.Now()}}
	secondReporter := reporter.New(fakeClient, testNamespace, testConfigMapName)
	assert.NoError(t, secondReporter.Report(secondRun))
	secondRun.CompletionTimestamp = time.Now()
	secondRun.FailureReason = []string{failureReason1}
	secondRun.Results = status.Results{Cluster: status.NewClusterResults(), Targets: []status.TargetResults{}}
	assert.NoError(t, secondReporter.Report(secondRun))

	data := getCheckupData(t, fakeClient)
	for _, key := range []string{
		reporter.SelectedStorageClassKey,
		reporter.K8sProvisionerKey,
		reporter.K8sStorageClassDiscoveryKey,
		reporter.K8sCSIDriverDiscoveryKey,
	} {
		value, written := data["status.result."+key]
		assert.True(t, written, key)
		assert.Empty(t, value, key)
	}
	assert.Equal(t, status.CheckNotRun, data["status.result."+reporter.KubeVirtStatusKey])
}

func TestReportShouldFailWhenCannotUpdateConfigMap(t *testing.T) {
	// ConfigMap does not exist
	fakeClient := fake.NewSimpleClientset()

	testReporter := reporter.New(fakeClient, testNamespace, testConfigMapName)

	assert.ErrorContains(t, testReporter.Report(status.Status{}), "not found")
}

func decodeReport(t *testing.T, data map[string]string) reporter.Report {
	t.Helper()

	payload, exists := data[reportDataKey]
	assert.True(t, exists, "the JSON report must be written on completion")
	var report reporter.Report
	assert.NoError(t, json.Unmarshal([]byte(payload), &report))
	return report
}

func newConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      testConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{},
	}
}

func getCheckupData(t *testing.T, client kubernetes.Interface) map[string]string {
	configMap, err := kconfigmap.Get(client, testNamespace, testConfigMapName)
	assert.NoError(t, err)

	return configMap.Data
}

func timestamp(t time.Time) string {
	return t.Format(time.RFC3339)
}
