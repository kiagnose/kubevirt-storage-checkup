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

type K8sResults struct {
	Outcome
	Provisioner string    `json:"provisioner,omitempty"`
	Checks      K8sChecks `json:"checks"`
}

type K8sChecks struct {
	StorageClassDiscovery Outcome `json:"storageClassDiscovery"`
	CSIDriverDiscovery    Outcome `json:"csiDriverDiscovery"`
}

func NewK8sResults() K8sResults {
	return K8sResults{
		Outcome: NotRun(),
		Checks:  K8sChecks{StorageClassDiscovery: NotRun(), CSIDriverDiscovery: NotRun()},
	}
}

func (k *K8sResults) outcomes() []Outcome {
	return []Outcome{k.Checks.StorageClassDiscovery, k.Checks.CSIDriverDiscovery}
}

func (k *K8sResults) Failures() []string {
	return Failures(k.outcomes()...)
}

func (k *K8sResults) Complete(err error) {
	k.Outcome = sectionOutcome(err, k.outcomes())
}
