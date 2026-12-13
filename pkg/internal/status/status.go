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
	"encoding/json"
	"strings"

	kstatus "github.com/kiagnose/kiagnose/kiagnose/status"
)

const (
	// CheckNotRun means a prerequisite was missing, for example KubeVirt is not installed.
	CheckNotRun = "notRun"
	// CheckSkipped means the check does not apply, for example live migration on a single node.
	CheckSkipped = "skipped"
	CheckPassed  = "passed"
	CheckWarning = "warning"
	CheckFailed  = "failed"
)

const (
	ReasonAPIError              = "APIError"
	ReasonRunStopped            = "RunStopped"
	ReasonK8sChecksFailed       = "K8sChecksFailed"
	ReasonInvalidStorageClass   = "InvalidStorageClass"
	ReasonStaticProvisioner     = "StaticProvisioner"
	ReasonLegacyProvisioner     = "LegacyProvisioner"
	ReasonNonCSIProvisioner     = "NonCSIProvisioner"
	ReasonKubeVirtUnavailable   = "KubeVirtUnavailable"
	ReasonCDIUnavailable        = "CDIUnavailable"
	ReasonSkippedByConfig       = "SkippedByConfig"
	ReasonNoGoldenImage         = "NoGoldenImage"
	ReasonGoldenImageOnTarget   = "GoldenImageOnTarget"
	ReasonGoldenImageCopyFailed = "GoldenImageCopyFailed"
	ReasonNoVM                  = "NoVM"
	ReasonVMNotBooted           = "VMNotBooted"
	ReasonNoVMSnapshot          = "NoVMSnapshot"
	ReasonSingleNode            = "SingleNode"
	ReasonNotMigratable         = "NotMigratable"
)

var severity = map[string]int{
	"":           0,
	CheckNotRun:  0,
	CheckSkipped: 1,
	CheckPassed:  2,
	CheckWarning: 3,
	CheckFailed:  4,
}

func MostSevere(statuses ...string) string {
	result := CheckNotRun
	for _, s := range statuses {
		if severity[s] > severity[result] {
			result = s
		}
	}
	return result
}

type Names []string

func (n Names) MarshalJSON() ([]byte, error) {
	if n == nil {
		return []byte("[]"), nil
	}
	return json.Marshal([]string(n))
}

func (n Names) Text() string {
	return strings.Join(n, "\n")
}

type Outcome struct {
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

func NotRun() Outcome {
	return Outcome{Status: CheckNotRun}
}

func NotRunBecause(reason, message string) Outcome {
	return Outcome{Status: CheckNotRun, Reason: reason, Message: message}
}

func Skipped(reason, message string) Outcome {
	return Outcome{Status: CheckSkipped, Reason: reason, Message: message}
}

func Passed(message string) Outcome {
	return Outcome{Status: CheckPassed, Message: message}
}

func Warning(message string) Outcome {
	return Outcome{Status: CheckWarning, Message: message}
}

func Failed(message string) Outcome {
	return Outcome{Status: CheckFailed, Message: message}
}

func FailedBecause(reason, message string) Outcome {
	return Outcome{Status: CheckFailed, Reason: reason, Message: message}
}

func APIError(err error) Outcome {
	return Outcome{Status: CheckFailed, Reason: ReasonAPIError, Message: err.Error()}
}

func Combine(steps ...Outcome) Outcome {
	combined := NotRun()
	var messages []string
	for _, step := range steps {
		if severity[step.Status] > severity[combined.Status] {
			combined = step
		}
		if step.Message != "" {
			messages = append(messages, step.Message)
		}
	}
	combined.Message = strings.Join(messages, "\n")
	return combined
}

// Failures returns the messages of the failed outcomes. API errors are left out, as the check that
// hit one also returns it.
func Failures(outcomes ...Outcome) []string {
	var messages []string
	for _, outcome := range outcomes {
		if outcome.Status == CheckFailed && outcome.Reason != ReasonAPIError {
			messages = append(messages, outcome.Message)
		}
	}
	return messages
}

func sectionOutcome(err error, checks []Outcome) Outcome {
	if err != nil {
		return APIError(err)
	}
	statuses := make([]string, 0, len(checks))
	for _, check := range checks {
		statuses = append(statuses, check.Status)
	}
	return Outcome{Status: MostSevere(statuses...)}
}

type Results struct {
	Cluster ClusterResults
	Targets []TargetResults
}

type Status struct {
	kstatus.Status
	Results
}

type TargetResults struct {
	StorageClass string
	StorageClassResults
}

type StorageClassResults struct {
	Outcome
	Default  bool            `json:"default"`
	K8s      K8sResults      `json:"k8s"`
	KubeVirt KubeVirtResults `json:"kubevirt"`
}

func NewTargetResults(storageClass string, isDefault bool) TargetResults {
	return TargetResults{
		StorageClass: storageClass,
		StorageClassResults: StorageClassResults{
			Outcome:  NotRun(),
			Default:  isDefault,
			K8s:      NewK8sResults(),
			KubeVirt: NewKubeVirtResults(),
		},
	}
}

func (r *StorageClassResults) Complete() {
	if r.KubeVirt.Reason == ReasonRunStopped && r.K8s.Status != CheckFailed {
		r.Outcome = r.KubeVirt.Outcome
		return
	}
	r.Outcome = Outcome{Status: MostSevere(r.K8s.Status, r.KubeVirt.Status)}
}
