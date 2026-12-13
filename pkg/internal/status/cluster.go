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

package status

type ClusterResults struct {
	DefaultStorageClass Outcome `json:"defaultStorageClass"`
	KubeVirtClusterResults
	Error string `json:"error,omitempty"`
}

type KubeVirtClusterResults struct {
	VersionsResult
	StorageProfiles StorageProfileLists `json:"storageProfiles"`
	Checks          ClusterChecks       `json:"checks"`
}

type VersionsResult struct {
	OCPVersion string  `json:"ocpVersion"`
	CNVVersion string  `json:"cnvVersion"`
	KubeVirt   Outcome `json:"kubevirt"`
}

type StorageProfileLists struct {
	WithSmartClone             Names `json:"withSmartClone"`
	WithRWX                    Names `json:"withRWX"`
	WithSpecClaimPropertySets  Names `json:"withSpecClaimPropertySets"`
	MissingVolumeSnapshotClass Names `json:"missingVolumeSnapshotClass"`
}

type ClusterChecks struct {
	StorageProfilesWithEmptyClaimPropertySets ListResult `json:"storageProfilesWithEmptyClaimPropertySets"`
	GoldenImagesNotUpToDate                   ListResult `json:"goldenImagesNotUpToDate"`
	GoldenImagesNoDataSource                  ListResult `json:"goldenImagesNoDataSource"`
	VMsWithNonVirtRbdStorageClass             ListResult `json:"vmsWithNonVirtRbdStorageClass"`
	VMsWithUnsetEfsStorageClass               ListResult `json:"vmsWithUnsetEfsStorageClass"`
}

type ListResult struct {
	Outcome
	Items Names `json:"items"`
}

func NewListResult(items []string, found Outcome) ListResult {
	if len(items) == 0 {
		return ListResult{Outcome: Passed("")}
	}
	return ListResult{Outcome: found, Items: items}
}

func NewKubeVirtClusterResults() KubeVirtClusterResults {
	notRun := ListResult{Outcome: NotRun()}
	return KubeVirtClusterResults{
		VersionsResult: VersionsResult{KubeVirt: NotRun()},
		Checks: ClusterChecks{
			StorageProfilesWithEmptyClaimPropertySets: notRun,
			GoldenImagesNotUpToDate:                   notRun,
			GoldenImagesNoDataSource:                  notRun,
			VMsWithNonVirtRbdStorageClass:             notRun,
			VMsWithUnsetEfsStorageClass:               notRun,
		},
	}
}

func NewClusterResults() ClusterResults {
	return ClusterResults{DefaultStorageClass: NotRun(), KubeVirtClusterResults: NewKubeVirtClusterResults()}
}

func (k *KubeVirtClusterResults) Failures() []string {
	c := &k.Checks
	return Failures(k.KubeVirt, c.StorageProfilesWithEmptyClaimPropertySets.Outcome, c.GoldenImagesNotUpToDate.Outcome,
		c.GoldenImagesNoDataSource.Outcome, c.VMsWithNonVirtRbdStorageClass.Outcome, c.VMsWithUnsetEfsStorageClass.Outcome)
}
