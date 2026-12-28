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

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type KubeVirtResults struct {
	Outcome
	ExecutionID    string                `json:"executionId,omitempty"`
	StorageProfile *StorageProfileResult `json:"storageProfile,omitempty"`
	GoldenImage    *GoldenImageResult    `json:"goldenImage,omitempty"`
	Checks         KubeVirtChecks        `json:"checks"`
}

type StorageProfileResult struct {
	SmartClone                 bool `json:"smartClone"`
	RWX                        bool `json:"rwx"`
	EmptyClaimPropertySets     bool `json:"emptyClaimPropertySets"`
	SpecClaimPropertySets      bool `json:"specClaimPropertySets"`
	MissingVolumeSnapshotClass bool `json:"missingVolumeSnapshotClass"`
}

type GoldenImageResult struct {
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	StorageClass string `json:"storageClass,omitempty"`
}

type KubeVirtChecks struct {
	PVCBound              Outcome               `json:"pvcBound"`
	GoldenImageCopy       GoldenImageCopyResult `json:"goldenImageCopy"`
	VMBootFromGoldenImage Outcome               `json:"vmBootFromGoldenImage"`
	VMVolumeClone         CloneResult           `json:"vmVolumeClone"`
	VMHotplugVolume       HotplugResult         `json:"vmHotplugVolume"`
	VMLiveMigration       Outcome               `json:"vmLiveMigration"`
	VMSnapshot            SnapshotResult        `json:"vmSnapshot"`
	VMRestore             RestoreResult         `json:"vmRestore"`
	ConcurrentVMBoot      BootResult            `json:"concurrentVMBoot"`
}

type CloneResult struct {
	Outcome
	Type           string `json:"type,omitempty"`
	FallbackReason string `json:"fallbackReason,omitempty"`
}

type GoldenImageCopyResult struct {
	CloneResult
	DataVolume         string `json:"dataVolume,omitempty"`
	SourceStorageClass string `json:"sourceStorageClass,omitempty"`
}

type HotplugResult struct {
	Outcome
	VolumeName string  `json:"volumeName,omitempty"`
	Attach     Outcome `json:"attach"`
	Detach     Outcome `json:"detach"`
}

type SnapshotResult struct {
	Outcome
	Name               string       `json:"name,omitempty"`
	ReadyToUse         *bool        `json:"readyToUse,omitempty"`
	CreationTime       *metav1.Time `json:"creationTime,omitempty"`
	CreationDurationMs *int64       `json:"creationDurationMs,omitempty"`
	ReadyDurationMs    *int64       `json:"readyDurationMs,omitempty"`
	Indications        Names        `json:"indications"`
	IncludedVolumes    Names        `json:"includedVolumes"`
	ExcludedVolumes    Names        `json:"excludedVolumes"`
}

type RestoreResult struct {
	Outcome
	Name               string       `json:"name,omitempty"`
	Complete           *bool        `json:"complete,omitempty"`
	RestoreTime        *metav1.Time `json:"restoreTime,omitempty"`
	CompleteDurationMs *int64       `json:"completeDurationMs,omitempty"`
	RestoredVolumes    Names        `json:"restoredVolumes"`
}

type BootResult struct {
	Outcome
	VMCount   int   `json:"vmCount,omitempty"`
	FailedVMs Names `json:"failedVMs"`
}

func NewKubeVirtChecks() KubeVirtChecks {
	return KubeVirtChecks{
		PVCBound:              NotRun(),
		GoldenImageCopy:       GoldenImageCopyResult{CloneResult: CloneResult{Outcome: NotRun()}},
		VMBootFromGoldenImage: NotRun(),
		VMVolumeClone:         CloneResult{Outcome: NotRun()},
		VMHotplugVolume:       HotplugResult{Outcome: NotRun(), Attach: NotRun(), Detach: NotRun()},
		VMLiveMigration:       NotRun(),
		VMSnapshot:            SnapshotResult{Outcome: NotRun()},
		VMRestore:             RestoreResult{Outcome: NotRun()},
		ConcurrentVMBoot:      BootResult{Outcome: NotRun()},
	}
}

func NewKubeVirtResults() KubeVirtResults {
	return KubeVirtResults{Outcome: NotRun(), Checks: NewKubeVirtChecks()}
}

func (k *KubeVirtResults) outcomes() []Outcome {
	c := &k.Checks
	return []Outcome{c.PVCBound, c.GoldenImageCopy.Outcome, c.VMBootFromGoldenImage, c.VMVolumeClone.Outcome,
		c.VMHotplugVolume.Attach, c.VMHotplugVolume.Detach, c.VMLiveMigration, c.VMSnapshot.Outcome,
		c.VMRestore.Outcome, c.ConcurrentVMBoot.Outcome}
}

func (k *KubeVirtResults) Failures() []string {
	return Failures(k.outcomes()...)
}

func (k *KubeVirtResults) Complete(err error) {
	k.Outcome = sectionOutcome(err, k.outcomes())
}
