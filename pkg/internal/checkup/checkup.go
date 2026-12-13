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

package checkup

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/k8s"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/kubevirt"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/shared"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/config"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/status"
)

const MessageNotRunK8sChecksFailed = "Not run - the Kubernetes/CSI checks of the storage class failed"

type Client interface {
	k8s.Client
	kubevirt.Client
}

type Checkup struct {
	k8sCheckup      *k8s.Checkup
	kubevirtCheckup *kubevirt.Checkup
	results         status.Results
}

func New(client Client, namespace string, checkupConfig config.Config) *Checkup {
	return &Checkup{
		k8sCheckup:      k8s.New(client, checkupConfig),
		kubevirtCheckup: kubevirt.New(client, namespace, checkupConfig),
		results:         status.Results{Cluster: status.NewClusterResults()},
	}
}

func (c *Checkup) Setup(ctx context.Context) error {
	if err := c.k8sCheckup.Setup(ctx); err != nil {
		return err
	}

	return c.kubevirtCheckup.Setup(ctx)
}

func (c *Checkup) Run(ctx context.Context) error {
	c.results = status.Results{Cluster: status.NewClusterResults()}
	defer c.completeTargets()

	var failures failureList

	discovery, defaultStorageClass, err := c.k8sCheckup.DiscoverCluster(ctx)
	c.results.Cluster.DefaultStorageClass = defaultStorageClass
	failures.addMessages("", status.Failures(defaultStorageClass))
	if err != nil {
		return c.stop(err, &failures)
	}

	targets, err := c.checkTargets(ctx, discovery, &failures)
	if err != nil {
		return c.stop(err, &failures)
	}

	cluster, err := c.kubevirtCheckup.RunCluster(ctx, discovery)
	c.results.Cluster.KubeVirtClusterResults = cluster
	failures.addMessages("", cluster.Failures())
	if err != nil {
		return c.stop(err, &failures)
	}

	if err := c.runTargets(ctx, discovery, targets, &failures); err != nil {
		return c.stop(err, &failures)
	}
	return failures.join()
}

func (c *Checkup) stop(err error, failures *failureList) error {
	c.results.Cluster.Error = err.Error()
	if !errors.Is(failures.join(), err) {
		failures.addError("", err)
	}
	return failures.join()
}

func (c *Checkup) checkTargets(ctx context.Context, discovery *shared.Discovery, failures *failureList) ([]*shared.Target, error) {
	targets := make([]*shared.Target, len(discovery.TargetNames))
	for _, name := range discovery.TargetNames {
		c.results.Targets = append(c.results.Targets, status.NewTargetResults(name, name == discovery.DefaultStorageClass))
	}

	for i, name := range discovery.TargetNames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		target, k8sResults, err := c.k8sCheckup.CheckTarget(ctx, discovery, name)
		results := &c.results.Targets[i]
		results.K8s = k8sResults
		failures.addSection(failurePrefix(discovery, name), k8sResults.Failures(), err)
		if target == nil {
			results.KubeVirt.Outcome = status.NotRunBecause(status.ReasonK8sChecksFailed, MessageNotRunK8sChecksFailed)
		}
		targets[i] = target
	}

	return targets, ctx.Err()
}

func (c *Checkup) runTargets(ctx context.Context, discovery *shared.Discovery, targets []*shared.Target, failures *failureList) error {
	kubeVirt := c.results.Cluster.KubeVirt
	for i, target := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		results := &c.results.Targets[i]
		if target == nil {
			continue
		}
		if kubeVirt.Status != status.CheckPassed {
			results.KubeVirt.Outcome = kubeVirt
			continue
		}

		kubeVirtResults, err := c.kubevirtCheckup.RunTarget(ctx, target)
		results.KubeVirt = kubeVirtResults
		failures.addSection(failurePrefix(discovery, target.Name()), kubeVirtResults.Failures(), err)
		if kubeVirtResults.Status == status.CheckFailed && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

func (c *Checkup) completeTargets() {
	for i := range c.results.Targets {
		target := &c.results.Targets[i]
		if runErr := c.results.Cluster.Error; runErr != "" {
			stopped := status.NotRunBecause(status.ReasonRunStopped, "Not run - "+runErr)
			if target.K8s.Status == status.CheckNotRun {
				target.K8s.Outcome = stopped
			}
			if target.KubeVirt.Status == status.CheckNotRun && target.KubeVirt.Reason == "" {
				target.KubeVirt.Outcome = stopped
			}
		}
		target.Complete()
	}
}

func (c *Checkup) Teardown(ctx context.Context) error {
	kubevirtErr := c.kubevirtCheckup.Teardown(ctx)
	k8sErr := c.k8sCheckup.Teardown(ctx)

	return errors.Join(kubevirtErr, k8sErr)
}

func (c *Checkup) Results() status.Results {
	return c.results
}

func (c *Checkup) Config() config.Config {
	return c.kubevirtCheckup.Config()
}

func failurePrefix(discovery *shared.Discovery, storageClass string) string {
	if len(discovery.TargetNames) <= 1 {
		return ""
	}
	return fmt.Sprintf("[%s] ", storageClass)
}

type failureList []error

func (f *failureList) addSection(prefix string, messages []string, err error) {
	f.addMessages(prefix, messages)
	if err != nil {
		f.addError(prefix, err)
	}
}

func (f *failureList) addMessages(prefix string, messages []string) {
	for _, message := range messages {
		*f = append(*f, errors.New(prefix+strings.ReplaceAll(message, "\n", "\n"+prefix)))
	}
}

func (f *failureList) addError(prefix string, err error) {
	if prefix != "" {
		err = fmt.Errorf("%s%w", prefix, err)
	}
	*f = append(*f, err)
}

func (f failureList) join() error {
	return errors.Join(f...)
}
