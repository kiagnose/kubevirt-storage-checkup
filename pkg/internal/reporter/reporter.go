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

package reporter

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"

	"k8s.io/client-go/kubernetes"

	kreporter "github.com/kiagnose/kiagnose/kiagnose/reporter"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/status"
)

const (
	ReportKey     = "report"
	ReportVersion = "v1"

	K8sStatusKey       = "k8s.status"
	KubeVirtStatusKey  = "kubevirt.status"
	KubeVirtMessageKey = "kubevirt.message"

	SelectedStorageClassKey                      = "selectedStorageClass"
	K8sProvisionerKey                            = "k8s.provisioner"
	K8sStorageClassDiscoveryKey                  = "k8s.storageClassDiscovery"
	K8sCSIDriverDiscoveryKey                     = "k8s.csiDriverDiscovery"
	OCPVersionKey                                = "ocpVersion"
	CNVVersionKey                                = "cnvVersion"
	DefaultStorageClassKey                       = "defaultStorageClass"
	PVCBoundKey                                  = "pvcBound"
	StorageProfilesWithEmptyClaimPropertySetsKey = "storageProfilesWithEmptyClaimPropertySets"
	StorageProfilesWithSpecClaimPropertySetsKey  = "storageProfilesWithSpecClaimPropertySets"
	StorageProfilesWithSmartCloneKey             = "storageProfilesWithSmartClone"
	StorageProfilesWithRWXKey                    = "storageProfilesWithRWX"
	StorageProfileMissingVolumeSnapshotClassKey  = "storageProfileMissingVolumeSnapshotClass"
	GoldenImagesNotUpToDateKey                   = "goldenImagesNotUpToDate"
	GoldenImagesNoDataSourceKey                  = "goldenImagesNoDataSource"
	VMsWithNonVirtRbdStorageClassKey             = "vmsWithNonVirtRbdStorageClass"
	VMsWithUnsetEfsStorageClassKey               = "vmsWithUnsetEfsStorageClass"
	VMBootFromGoldenImageKey                     = "vmBootFromGoldenImage"
	VMVolumeCloneKey                             = "vmVolumeClone"
	VMLiveMigrationKey                           = "vmLiveMigration"
	VMHotplugVolumeKey                           = "vmHotplugVolume"
	ConcurrentVMBootKey                          = "concurrentVMBoot"
	VMSnapshotKey                                = "vmSnapshot"
	VMRestoreKey                                 = "vmRestore"
)

const MessageNotRunNoStorageClass = "Not run - no storage class was validated"

type Report struct {
	Version        string                                `json:"version"`
	Summary        Summary                               `json:"summary"`
	Cluster        status.ClusterResults                 `json:"cluster"`
	StorageClasses map[string]status.StorageClassResults `json:"storageClasses"`
}

type Summary struct {
	Status               string       `json:"status"`
	FailedClusterChecks  status.Names `json:"failedClusterChecks"`
	PassedStorageClasses status.Names `json:"passedStorageClasses"`
	FailedStorageClasses status.Names `json:"failedStorageClasses"`
	NotRunStorageClasses status.Names `json:"notRunStorageClasses"`
}

type Reporter struct {
	kreporter.Reporter
}

func New(c kubernetes.Interface, configMapNamespace, configMapName string) *Reporter {
	r := kreporter.New(c, configMapNamespace, configMapName)
	return &Reporter{*r}
}

func (r *Reporter) Report(checkupStatus status.Status) error {
	if !r.Reporter.HasData() {
		return r.Reporter.Report(checkupStatus.Status)
	}

	checkupStatus.Succeeded = len(checkupStatus.FailureReason) == 0

	report := NewReport(checkupStatus.Results, checkupStatus.Succeeded)
	results := FormatResults(checkupStatus.Results)
	if len(results) > 0 {
		maps.Copy(results, SummaryKeys(checkupStatus.Results))
	}
	payload, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode checkup report: %w", err)
	}
	results[ReportKey] = string(payload)
	checkupStatus.Status.Results = results

	return r.Reporter.Report(checkupStatus.Status)
}

func NewReport(results status.Results, succeeded bool) Report {
	report := Report{
		Version:        ReportVersion,
		Summary:        Summary{Status: status.CheckPassed},
		Cluster:        results.Cluster,
		StorageClasses: make(map[string]status.StorageClassResults, len(results.Targets)),
	}
	if !succeeded {
		report.Summary.Status = status.CheckFailed
	}

	cluster := results.Cluster
	clusterChecks := []struct {
		name   string
		status string
	}{
		{"defaultStorageClass", cluster.DefaultStorageClass.Status},
		{"kubevirt", cluster.KubeVirt.Status},
		{"storageProfilesWithEmptyClaimPropertySets", cluster.Checks.StorageProfilesWithEmptyClaimPropertySets.Status},
		{"goldenImagesNotUpToDate", cluster.Checks.GoldenImagesNotUpToDate.Status},
		{"goldenImagesNoDataSource", cluster.Checks.GoldenImagesNoDataSource.Status},
		{"vmsWithNonVirtRbdStorageClass", cluster.Checks.VMsWithNonVirtRbdStorageClass.Status},
		{"vmsWithUnsetEfsStorageClass", cluster.Checks.VMsWithUnsetEfsStorageClass.Status},
	}
	for _, check := range clusterChecks {
		if check.status == status.CheckFailed {
			report.Summary.FailedClusterChecks = append(report.Summary.FailedClusterChecks, check.name)
		}
	}

	summary := &report.Summary
	for i := range results.Targets {
		target := &results.Targets[i]
		report.StorageClasses[target.StorageClass] = target.StorageClassResults
		switch target.Status {
		case status.CheckFailed:
			summary.FailedStorageClasses = append(summary.FailedStorageClasses, target.StorageClass)
		case status.CheckNotRun:
			summary.NotRunStorageClasses = append(summary.NotRunStorageClasses, target.StorageClass)
		default:
			summary.PassedStorageClasses = append(summary.PassedStorageClasses, target.StorageClass)
		}
	}

	return report
}

func SummaryKeys(results status.Results) map[string]string {
	if len(results.Targets) == 0 {
		return map[string]string{
			K8sStatusKey:       status.CheckNotRun,
			KubeVirtStatusKey:  status.CheckNotRun,
			KubeVirtMessageKey: MessageNotRunNoStorageClass,
		}
	}

	target := &results.Targets[0]
	message := ""
	if target.KubeVirt.Status == status.CheckNotRun || target.KubeVirt.Reason == status.ReasonCDIUnavailable {
		message = target.KubeVirt.Message
	}
	return map[string]string{
		K8sStatusKey:       target.K8s.Status,
		KubeVirtStatusKey:  target.KubeVirt.Status,
		KubeVirtMessageKey: message,
	}
}

// FormatResults returns the flat keys: the cluster results and the first StorageClass's results.
// Every key is written, empty when unset, as kiagnose never deletes a key from an earlier run.
func FormatResults(checkupResults status.Results) map[string]string {
	if reflect.DeepEqual(checkupResults, status.Results{}) {
		return map[string]string{}
	}

	cluster := checkupResults.Cluster
	var target status.TargetResults
	if len(checkupResults.Targets) > 0 {
		target = checkupResults.Targets[0]
	}
	checks := &target.KubeVirt.Checks

	formattedResults := map[string]string{
		OCPVersionKey:          cluster.OCPVersion,
		CNVVersionKey:          cluster.CNVVersion,
		DefaultStorageClassKey: cluster.DefaultStorageClass.Message,
		PVCBoundKey:            checks.PVCBound.Message,
		StorageProfilesWithEmptyClaimPropertySetsKey: cluster.Checks.StorageProfilesWithEmptyClaimPropertySets.Items.Text(),
		StorageProfilesWithSpecClaimPropertySetsKey:  cluster.StorageProfiles.WithSpecClaimPropertySets.Text(),
		StorageProfilesWithSmartCloneKey:             cluster.StorageProfiles.WithSmartClone.Text(),
		StorageProfilesWithRWXKey:                    cluster.StorageProfiles.WithRWX.Text(),
		StorageProfileMissingVolumeSnapshotClassKey:  cluster.StorageProfiles.MissingVolumeSnapshotClass.Text(),
		GoldenImagesNotUpToDateKey:                   cluster.Checks.GoldenImagesNotUpToDate.Items.Text(),
		GoldenImagesNoDataSourceKey:                  cluster.Checks.GoldenImagesNoDataSource.Items.Text(),
		VMsWithNonVirtRbdStorageClassKey:             cluster.Checks.VMsWithNonVirtRbdStorageClass.Items.Text(),
		VMsWithUnsetEfsStorageClassKey:               cluster.Checks.VMsWithUnsetEfsStorageClass.Items.Text(),
		VMBootFromGoldenImageKey:                     checks.VMBootFromGoldenImage.Message,
		VMVolumeCloneKey:                             checks.VMVolumeClone.Message,
		VMLiveMigrationKey:                           checks.VMLiveMigration.Message,
		VMHotplugVolumeKey:                           checks.VMHotplugVolume.Message,
		ConcurrentVMBootKey:                          checks.ConcurrentVMBoot.Message,
		VMSnapshotKey:                                checks.VMSnapshot.Message,
		VMRestoreKey:                                 checks.VMRestore.Message,
		SelectedStorageClassKey:                      target.StorageClass,
		K8sProvisionerKey:                            target.K8s.Provisioner,
		K8sStorageClassDiscoveryKey:                  target.K8s.Checks.StorageClassDiscovery.Message,
		K8sCSIDriverDiscoveryKey:                     target.K8s.Checks.CSIDriverDiscovery.Message,
	}

	return formattedResults
}
