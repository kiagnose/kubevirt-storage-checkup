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

package k8s

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"

	storagev1 "k8s.io/api/storage/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/shared"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/config"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/status"
)

type Client interface {
	ListStorageClasses(ctx context.Context) (*storagev1.StorageClassList, error)
	GetCSIDriver(ctx context.Context, name string) (*storagev1.CSIDriver, error)
}

const (
	ErrEmptyProvisioner               = "StorageClass %q has an empty provisioner"
	ErrPersistentLifecycleUnsupported = "CSIDriver %q does not declare Persistent volume lifecycle support"
	MessageStorageClassFound          = "StorageClass %q found; provisioner %q"
	MessageCSIDriverFound             = "CSIDriver %q found; Persistent lifecycle declared or defaulted"
	MessageNotRunInvalidStorageClass  = "Not run - StorageClass discovery did not succeed"
	MessageSkipStaticProvisioner      = "Skipped - selected StorageClass uses static provisioning"
	MessageSkipNonCSIProvisioner      = "Skipped - selected StorageClass uses a non-CSI provisioner"
	MessageSkipLegacyProvisioner      = "Skipped - CSI discovery for legacy provisioner %q is unsupported; " +
		"CSI migration was not evaluated"
	MessageCSIDriverNotFound = "Warning - no CSIDriver object found for provisioner %q; " +
		"the provisioner may be non-CSI or its CSI metadata may be missing"
)

type Checkup struct {
	client        Client
	checkupConfig config.Config
}

func New(client Client, checkupConfig config.Config) *Checkup {
	return &Checkup{
		client:        client,
		checkupConfig: checkupConfig,
	}
}

func (c *Checkup) Setup(ctx context.Context) error {
	return ctx.Err()
}

func (c *Checkup) DiscoverCluster(ctx context.Context) (*shared.Discovery, status.Outcome, error) {
	log.Print("DiscoverCluster")

	if err := ctx.Err(); err != nil {
		return nil, status.NotRun(), err
	}

	scs, err := c.client.ListStorageClasses(ctx)
	if err != nil {
		err = fmt.Errorf("list StorageClasses: %w", err)
		return nil, status.APIError(err), err
	}

	discovery := &shared.Discovery{StorageClasses: scs}
	configured := c.checkupConfig.TargetStorageClasses()

	defaultSC, multipleDefaults := shared.FindDefaultStorageClass(scs)
	if defaultSC != nil {
		discovery.DefaultStorageClass = defaultSC.Name
	}

	discovery.TargetNames = configured
	if len(configured) == 0 && discovery.DefaultStorageClass != "" {
		discovery.TargetNames = []string{discovery.DefaultStorageClass}
	}
	log.Printf("StorageClasses to validate: %v", discovery.TargetNames)

	return discovery, defaultStorageClassOutcome(discovery.DefaultStorageClass, multipleDefaults, len(configured) > 0), nil
}

func defaultStorageClassOutcome(name string, multipleDefaults, configured bool) status.Outcome {
	switch {
	case multipleDefaults:
		return failed(shared.ErrMultipleDefaultStorageClasses)
	case name != "":
		return status.Passed(name)
	case configured:
		return status.Warning(shared.ErrNoDefaultStorageClass)
	default:
		return failed(shared.ErrNoDefaultStorageClass)
	}
}

// CheckTarget validates a StorageClass and its CSIDriver. The Target is nil when it is not usable.
func (c *Checkup) CheckTarget(ctx context.Context, discovery *shared.Discovery, name string) (
	*shared.Target, status.K8sResults, error) {
	log.Printf("CheckTarget %q", name)

	results := status.NewK8sResults()
	target, err := c.checkTarget(ctx, discovery, name, &results)
	results.Complete(err)
	return target, results, err
}

func (c *Checkup) checkTarget(ctx context.Context, discovery *shared.Discovery, name string,
	results *status.K8sResults) (*shared.Target, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var sc *storagev1.StorageClass
	sc, results.Checks.StorageClassDiscovery = checkStorageClass(discovery, name)
	if sc == nil {
		results.Checks.CSIDriverDiscovery = status.NotRunBecause(status.ReasonInvalidStorageClass, MessageNotRunInvalidStorageClass)
		return nil, nil
	}
	results.Provisioner = sc.Provisioner

	var err error
	results.Checks.CSIDriverDiscovery, err = c.checkCSIDriver(ctx, sc)
	if err != nil || results.Checks.CSIDriverDiscovery.Status == status.CheckFailed {
		return nil, err
	}

	return &shared.Target{StorageClass: sc}, nil
}

func checkStorageClass(discovery *shared.Discovery, name string) (*storagev1.StorageClass, status.Outcome) {
	log.Print("checkStorageClass")

	sc, err := shared.FindStorageClass(discovery.StorageClasses, name)
	if err != nil {
		return nil, failed(err.Error())
	}
	if strings.TrimSpace(sc.Provisioner) == "" {
		return nil, failed(fmt.Sprintf(ErrEmptyProvisioner, sc.Name))
	}

	message := fmt.Sprintf(MessageStorageClassFound, sc.Name, sc.Provisioner)
	log.Print(message)
	return sc, status.Passed(message)
}

func (c *Checkup) checkCSIDriver(ctx context.Context, sc *storagev1.StorageClass) (status.Outcome, error) {
	log.Print("checkCSIDriver")

	if sc.Provisioner == "kubernetes.io/no-provisioner" {
		return status.Skipped(status.ReasonStaticProvisioner, MessageSkipStaticProvisioner), nil
	}
	if strings.HasPrefix(sc.Provisioner, "kubernetes.io/") {
		return status.Skipped(status.ReasonLegacyProvisioner, fmt.Sprintf(MessageSkipLegacyProvisioner, sc.Provisioner)), nil
	}
	if strings.Contains(sc.Provisioner, "/") {
		return status.Skipped(status.ReasonNonCSIProvisioner, MessageSkipNonCSIProvisioner), nil
	}

	driver, err := c.client.GetCSIDriver(ctx, sc.Provisioner)
	if k8serrors.IsNotFound(err) {
		message := fmt.Sprintf(MessageCSIDriverNotFound, sc.Provisioner)
		log.Print(message)
		return status.Warning(message), nil
	}
	if err != nil {
		err = fmt.Errorf("get CSIDriver %q: %w", sc.Provisioner, err)
		return status.APIError(err), err
	}

	modes := driver.Spec.VolumeLifecycleModes
	if len(modes) > 0 && !slices.Contains(modes, storagev1.VolumeLifecyclePersistent) {
		return failed(fmt.Sprintf(ErrPersistentLifecycleUnsupported, driver.Name)), nil
	}

	message := fmt.Sprintf(MessageCSIDriverFound, driver.Name)
	log.Print(message)
	return status.Passed(message), nil
}

func failed(message string) status.Outcome {
	log.Print(message)
	return status.Failed(message)
}

func (c *Checkup) Teardown(_ context.Context) error {
	return nil
}
