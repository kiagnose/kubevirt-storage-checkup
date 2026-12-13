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

package kubevirt

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"

	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v4/apis/volumesnapshot/v1"
	configv1 "github.com/openshift/api/config/v1"

	kvcorev1 "kubevirt.io/api/core/v1"
	cdiv1 "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	snapshotv1alpha1 "kubevirt.io/api/snapshot/v1alpha1"

	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/checkup/shared"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/config"
	"github.com/kiagnose/kubevirt-storage-checkup/pkg/internal/status"
)

type Client interface {
	CreateVirtualMachine(ctx context.Context, namespace string, vm *kvcorev1.VirtualMachine) (*kvcorev1.VirtualMachine, error)
	DeleteVirtualMachine(ctx context.Context, namespace, name string) error
	StopVirtualMachine(ctx context.Context, namespace, name string, stopOptions *kvcorev1.StopOptions) error
	GetVirtualMachine(ctx context.Context, namespace, name string) (*kvcorev1.VirtualMachine, error)
	PatchVirtualMachine(ctx context.Context, namespace string, original, modified *kvcorev1.VirtualMachine) (*kvcorev1.VirtualMachine, error)
	GetVirtualMachineInstance(ctx context.Context, namespace, name string) (*kvcorev1.VirtualMachineInstance, error)
	CreateVirtualMachineInstanceMigration(ctx context.Context, namespace string,
		vmim *kvcorev1.VirtualMachineInstanceMigration) (*kvcorev1.VirtualMachineInstanceMigration, error)
	GetVirtualMachineInstanceMigration(namespace, name string) (*kvcorev1.VirtualMachineInstanceMigration, error)
	CreateDataVolume(ctx context.Context, namespace string, dv *cdiv1.DataVolume) (*cdiv1.DataVolume, error)
	GetDataVolume(ctx context.Context, namespace, name string) (*cdiv1.DataVolume, error)
	DeleteDataVolume(ctx context.Context, namespace, name string) error
	DeletePersistentVolumeClaim(ctx context.Context, namespace, name string) error
	ListNodes(ctx context.Context) (*corev1.NodeList, error)
	ListNamespaces(ctx context.Context) (*corev1.NamespaceList, error)
	ListStorageProfiles(ctx context.Context) (*cdiv1.StorageProfileList, error)
	ListVolumeSnapshotClasses(ctx context.Context) (*snapshotv1.VolumeSnapshotClassList, error)
	ListDataImportCrons(ctx context.Context, namespace string) (*cdiv1.DataImportCronList, error)
	ListVirtualMachinesInstances(ctx context.Context, namespace string) (*kvcorev1.VirtualMachineInstanceList, error)
	ServesResource(resource schema.GroupVersionResource) (bool, error)
	ListCDIs(ctx context.Context) (*cdiv1.CDIList, error)
	GetNamespace(ctx context.Context, name string) (*corev1.Namespace, error)
	GetPersistentVolumeClaim(ctx context.Context, namespace, name string) (*corev1.PersistentVolumeClaim, error)
	GetPersistentVolume(ctx context.Context, name string) (*corev1.PersistentVolume, error)
	GetVolumeSnapshot(ctx context.Context, namespace, name string) (*snapshotv1.VolumeSnapshot, error)
	GetCSIDriver(ctx context.Context, name string) (*storagev1.CSIDriver, error)
	GetDataSource(ctx context.Context, namespace, name string) (*cdiv1.DataSource, error)
	GetClusterVersion(ctx context.Context, name string) (*configv1.ClusterVersion, error)
	CreateVirtualMachineSnapshot(ctx context.Context, namespace string,
		snapshot *snapshotv1alpha1.VirtualMachineSnapshot) (*snapshotv1alpha1.VirtualMachineSnapshot, error)
	GetVirtualMachineSnapshot(ctx context.Context, namespace, name string) (*snapshotv1alpha1.VirtualMachineSnapshot, error)
	DeleteVirtualMachineSnapshot(ctx context.Context, namespace, name string) error
	CreateVirtualMachineRestore(ctx context.Context, namespace string,
		restore *snapshotv1alpha1.VirtualMachineRestore) (*snapshotv1alpha1.VirtualMachineRestore, error)
	GetVirtualMachineRestore(ctx context.Context, namespace, name string) (*snapshotv1alpha1.VirtualMachineRestore, error)
	DeleteVirtualMachineRestore(ctx context.Context, namespace, name string) error
}

const (
	VMIUnderTestNamePrefix = "vmi-under-test"
	StrTrue                = "true"
	StrFalse               = "false"

	ErrPvcNotBound = "PVC binding check failed: a test PVC did not bind within the timeout. " +
		"Check that the storage provisioner is healthy and the StorageClass is functional"
	ErrEmptyClaimPropertySets = "Some StorageProfiles have empty ClaimPropertySets (unknown provisioners). " +
		"Check that all provisioners are properly configured"
	// FIXME: need to decide of we want to return errors in this cases
	// errMissingVolumeSnapshotClass    = "there are StorageProfiles missing VolumeSnapshotClass"
	// errVMsWithNonVirtRbdStorageClass = "there are VMs using the plain RBD storageclass when the virtualization storageclass exists"
	ErrVMsWithUnsetEfsStorageClass = "VMs are using an EFS StorageClass where uid/gid are not set. " +
		"Configure uid and gid in the StorageClass parameters"
	ErrGoldenImagesNotUpToDate = "Golden images are not up to date: DataImportCron is not current or DataSource is not ready"
	ErrGoldenImageNoDataSource = "Golden image DataSource has no PVC or Snapshot source configured"
	ErrCDIAPIUnavailable       = "CDI API is not available. The KubeVirt checks need CDI: check that it is installed"
	ErrNoCDIInstallation       = "No CDI installation found. The KubeVirt checks need CDI: check that it is installed"
	ErrBootFailedOnSomeVMs     = "Concurrent VM boot check failed: one or more VMs did not boot successfully. " +
		"Check the logs and the concurrentVMBoot result for details"
	MessageBootCompletedOnAllVMs         = "Boot completed on all VMs on time"
	MessageSkipNoGoldenImage             = "Skipped - no golden image PVC or Snapshot"
	MessageSkipGoldenImageOnTarget       = "Skipped - the golden image is stored on this StorageClass"
	MessageSkipGoldenImageCopyFailed     = "Skipped - the golden image copy failed"
	MessageSkipNoVMI                     = "Skipped - no VMI"
	MessageSkipVMNotBooted               = "Skipped - the VM under test did not boot"
	MessageSkipNoSnapshot                = "Skipped - no VM snapshot"
	MessageSkipSingleNode                = "Skipped - single node"
	MessageSkipByConfig                  = "Skipped - listed in spec.param." + config.SkipChecksParamName
	MessageKubeVirtAvailable             = "KubeVirt API and CDI installation available"
	MessageNotRunKubeVirtAPIUnavailable  = "Not run - KubeVirt API is not available"
	MessageVMsWithNonVirtRbdStorageClass = "VMs use the plain RBD StorageClass while the virtualization RBD StorageClass exists"

	pollInterval  = 5 * time.Second
	deleteTimeout = time.Minute
)

const (
	vmHotplugVolumeCheck  = "vmHotplugVolume"
	vmLiveMigrationCheck  = "vmLiveMigration"
	vmSnapshotCheck       = "vmSnapshot"
	vmRestoreCheck        = "vmRestore"
	concurrentVMBootCheck = "concurrentVMBoot"
)

// Internal sentinel errors used for golden image control flow. The customer-facing
// messages are the ErrGoldenImages* constants above; these lowercase errors satisfy
// the Go convention (staticcheck ST1005) that error strings are not capitalized.
var (
	errGoldenImagesNotUpToDate = errors.New("golden images not up to date")
	errGoldenImageNoDataSource = errors.New("golden image has no data source")
	errDataVolumeFailed        = errors.New("DataVolume failed")
)

// UnsupportedProvisioners is a hash of provisioners which are known not to work with CDI
var UnsupportedProvisioners = map[string]struct{}{
	"kubernetes.io/no-provisioner": {},
	// The following provisioners may be found in Rook/Ceph deployments and are related to object storage
	"openshift-storage.ceph.rook.io/bucket": {},

	"openshift-storage.noobaa.io/obc": {},
}

type Checkup struct {
	client        Client
	namespace     string
	checkupConfig config.Config
	cluster       *clusterState
	executions    []*execution
}

type clusterState struct {
	defaultStorageClass string
	primaryTarget       string
	goldenImageScs      []string
	goldenImagePvc      *corev1.PersistentVolumeClaim
	goldenImageSnap     *goldenImageSnapshot
	goldenImagePvcBySC  map[string]*corev1.PersistentVolumeClaim
	goldenImageSnapBySC map[string]*goldenImageSnapshot
	storageProfiles     map[string]status.StorageProfileResult
}

type goldenImageSnapshot struct {
	*snapshotv1.VolumeSnapshot
	storageClass string
}

type execution struct {
	*Checkup
	id                      string
	target                  *shared.Target
	goldenImagePvc          *corev1.PersistentVolumeClaim
	goldenImageSnap         *goldenImageSnapshot
	goldenImageStorageClass string
	goldenImageCopy         string
	goldenImageCopyFailed   bool
	testPVC                 string
	vmUnderTest             *kvcorev1.VirtualMachine
	vmBooted                bool
	vmSnapshotReady         bool
	vmStopRequested         bool
}

type goldenImagesCheckState struct {
	notReadyDicNames     []string
	noDataSourceDicNames []string
	fallbackPvcDefaultSC *corev1.PersistentVolumeClaim
	fallbackPvc          *corev1.PersistentVolumeClaim
}

func New(client Client, namespace string, checkupConfig config.Config) *Checkup {
	return &Checkup{
		client:        client,
		namespace:     namespace,
		checkupConfig: checkupConfig,
	}
}

func (c *Checkup) Setup(ctx context.Context) error {
	return nil
}

func (c *Checkup) RunCluster(ctx context.Context, discovery *shared.Discovery) (status.KubeVirtClusterResults, error) {
	results := status.NewKubeVirtClusterResults()
	c.cluster = nil

	var err error
	if results.VersionsResult, err = c.checkVersions(ctx); err != nil {
		return results, err
	}
	if results.KubeVirt.Status != status.CheckPassed {
		log.Printf("Skipping KubeVirt validation: %s", results.KubeVirt.Message)
		return results, nil
	}

	log.Print("Starting KubeVirt cluster validation")
	c.cluster = &clusterState{
		defaultStorageClass: discovery.DefaultStorageClass,
		primaryTarget:       discovery.PrimaryTarget(),
		goldenImagePvcBySC:  map[string]*corev1.PersistentVolumeClaim{},
		goldenImageSnapBySC: map[string]*goldenImageSnapshot{},
		storageProfiles:     map[string]status.StorageProfileResult{},
	}
	if err = c.runClusterChecks(ctx, discovery, &results); err != nil {
		c.cluster = nil
		return results, err
	}
	return results, nil
}

func (c *Checkup) runClusterChecks(ctx context.Context, discovery *shared.Discovery, results *status.KubeVirtClusterResults) error {
	sps, err := c.client.ListStorageProfiles(ctx)
	if err != nil {
		return err
	}

	vscs, err := c.client.ListVolumeSnapshotClasses(ctx)
	if err != nil {
		return err
	}

	checks := &results.Checks
	results.StorageProfiles, checks.StorageProfilesWithEmptyClaimPropertySets = c.checkStorageProfiles(ctx, sps, vscs)
	results.StorageProfiles.MissingVolumeSnapshotClass = c.checkVolumeSnapShotClasses(sps, vscs)

	nss, err := c.client.ListNamespaces(ctx)
	if err != nil {
		return err
	}

	notUpToDate, noDataSource, err := c.checkGoldenImages(ctx, nss)
	if err != nil {
		return err
	}
	checks.GoldenImagesNotUpToDate, checks.GoldenImagesNoDataSource = notUpToDate, noDataSource

	nonVirtRbd, unsetEfs, err := c.checkVMIs(ctx, nss, discovery.StorageClasses)
	if err != nil {
		return err
	}
	checks.VMsWithNonVirtRbdStorageClass, checks.VMsWithUnsetEfsStorageClass = nonVirtRbd, unsetEfs
	return nil
}

// RunTarget runs the checks on one StorageClass. The results are valid also on an error, which is an
// API error that stopped the checks; a failed check is only in the results.
func (c *Checkup) RunTarget(ctx context.Context, target *shared.Target) (status.KubeVirtResults, error) {
	results := status.NewKubeVirtResults()
	err := c.runTarget(ctx, target, &results)
	results.Complete(err)
	return results, err
}

func (c *Checkup) runTarget(ctx context.Context, target *shared.Target, results *status.KubeVirtResults) error {
	if target == nil {
		return errors.New("KubeVirt checkup requires a resolved StorageClass")
	}
	if c.cluster == nil {
		return errors.New("KubeVirt cluster checks must succeed before the StorageClass checks")
	}

	e := c.newExecution(target)
	results.ExecutionID = e.id
	if profile, found := c.cluster.storageProfiles[target.Name()]; found {
		results.StorageProfile = &profile
	}
	results.GoldenImage = e.goldenImage()

	log.Printf("Starting KubeVirt validation on StorageClass %q (execution %s)", target.Name(), e.id)
	err := e.run(ctx, &results.Checks)
	if err == nil || ctx.Err() != nil {
		return err
	}

	if stopErr := e.stopVMUnderTestIfRunning(ctx); stopErr != nil {
		return fmt.Errorf("%w; %w", err, stopErr)
	}
	return err
}

func (c *Checkup) newExecution(target *shared.Target) *execution {
	const idLength = 5
	e := &execution{
		Checkup: c,
		id:      rand.String(idLength),
		target:  target,
	}
	if pvc, found := c.cluster.goldenImagePvcBySC[target.Name()]; found {
		e.goldenImagePvc = pvc
	} else if snap, found := c.cluster.goldenImageSnapBySC[target.Name()]; found {
		e.goldenImageSnap = snap
	} else {
		e.goldenImagePvc, e.goldenImageSnap = c.cluster.goldenImagePvc, c.cluster.goldenImageSnap
	}
	e.goldenImageStorageClass = goldenImageStorageClass(e.goldenImagePvc, e.goldenImageSnap, c.cluster.defaultStorageClass)
	c.executions = append(c.executions, e)
	return e
}

func (e *execution) run(ctx context.Context, checks *status.KubeVirtChecks) (err error) {
	if err = e.startGoldenImageCopy(ctx); err != nil {
		checks.GoldenImageCopy.Outcome = status.APIError(err)
		return err
	}
	if checks.PVCBound, err = e.checkPVCCreationAndBinding(ctx); err != nil {
		return err
	}
	if checks.GoldenImageCopy, err = e.checkGoldenImageCopy(ctx); err != nil {
		return err
	}
	if checks.VMBootFromGoldenImage, err = e.checkVMIBoot(ctx); err != nil {
		return err
	}
	if checks.VMVolumeClone, err = e.checkVMVolumeClone(ctx); err != nil {
		return err
	}
	if checks.VMHotplugVolume, err = e.checkVMHotplugVolume(ctx); err != nil {
		return err
	}
	if checks.VMLiveMigration, err = e.checkVMILiveMigration(ctx); err != nil {
		return err
	}
	if checks.VMSnapshot, err = e.checkVMSnapshot(ctx); err != nil {
		return err
	}
	if checks.VMRestore, err = e.checkVMRestore(ctx); err != nil {
		return err
	}
	if err := e.stopVMUnderTestIfRunning(ctx); err != nil {
		return err
	}
	checks.ConcurrentVMBoot = e.checkConcurrentVMIBoot(ctx)
	return nil
}

func (e *execution) skippedByConfig(check string) *status.Outcome {
	if !slices.Contains(e.checkupConfig.SkipChecks, check) {
		return nil
	}
	return skipped(status.ReasonSkippedByConfig, MessageSkipByConfig)
}

func (e *execution) vmCheckSkipped(check string) *status.Outcome {
	if outcome := e.skippedByConfig(check); outcome != nil {
		return outcome
	}
	if e.vmUnderTest == nil {
		return skipped(status.ReasonNoVM, MessageSkipNoVMI)
	}
	if !e.vmBooted {
		return skipped(status.ReasonVMNotBooted, MessageSkipVMNotBooted)
	}
	return nil
}

func skipped(reason, message string) *status.Outcome {
	log.Print(message)
	outcome := status.Skipped(reason, message)
	return &outcome
}

func passed(message string) status.Outcome {
	log.Print(message)
	return status.Passed(message)
}

func failed(message string) status.Outcome {
	log.Print(message)
	return status.Failed(message)
}

func (e *execution) vmName() string {
	return fmt.Sprintf("%s-%s", VMIUnderTestNamePrefix, e.id)
}

func (e *execution) pvcName() string {
	return "checkup-pvc-" + e.id
}

func (e *execution) hotplugVolumeName() string {
	return "hotplug-volume-" + e.id
}

func (e *execution) migrationName() string {
	return "vmim-" + e.id
}

func (e *execution) goldenImageCopyName() string {
	return "golden-copy-" + e.id
}

func goldenImageStorageClass(pvc *corev1.PersistentVolumeClaim, snap *goldenImageSnapshot, defaultStorageClass string) string {
	if pvc != nil && pvc.Spec.StorageClassName != nil {
		return *pvc.Spec.StorageClassName
	}
	if pvc == nil && snap != nil && snap.storageClass != "" {
		return snap.storageClass
	}
	return defaultStorageClass
}

func (e *execution) goldenImage() *status.GoldenImageResult {
	if pvc := e.goldenImagePvc; pvc != nil {
		result := &status.GoldenImageResult{Kind: "PersistentVolumeClaim", Name: pvc.Namespace + "/" + pvc.Name}
		if pvc.Spec.StorageClassName != nil {
			result.StorageClass = *pvc.Spec.StorageClassName
		}
		return result
	}
	if snap := e.goldenImageSnap; snap != nil {
		return &status.GoldenImageResult{Kind: "VolumeSnapshot", Name: snap.Namespace + "/" + snap.Name, StorageClass: snap.storageClass}
	}
	return nil
}

func (c *Checkup) checkVersions(ctx context.Context) (status.VersionsResult, error) {
	log.Print("checkVersions")

	result := status.VersionsResult{KubeVirt: status.NotRun()}
	served, err := c.client.ServesResource(kvcorev1.SchemeGroupVersion.WithResource("virtualmachineinstances"))
	if err != nil {
		return result, fmt.Errorf("check KubeVirt API availability: %w", err)
	}
	if !served {
		result.KubeVirt = status.NotRunBecause(status.ReasonKubeVirtUnavailable, MessageNotRunKubeVirtAPIUnavailable)
		return result, nil
	}

	served, err = c.client.ServesResource(cdiv1.SchemeGroupVersion.WithResource("cdis"))
	if err != nil {
		return result, fmt.Errorf("check CDI API availability: %w", err)
	}
	if !served {
		result.KubeVirt = status.FailedBecause(status.ReasonCDIUnavailable, ErrCDIAPIUnavailable)
		return result, nil
	}
	cdis, err := c.client.ListCDIs(ctx)
	if err != nil {
		return result, fmt.Errorf("check CDI availability: %w", err)
	}
	if len(cdis.Items) == 0 {
		result.KubeVirt = status.FailedBecause(status.ReasonCDIUnavailable, ErrNoCDIInstallation)
		return result, nil
	}
	if len(cdis.Items) != 1 {
		return result, errors.New("expecting single CDI instance in cluster")
	}

	ocpVersion := ""
	ver, err := c.client.GetClusterVersion(ctx, "version")
	if err != nil {
		log.Printf(
			"OpenShift ClusterVersion not available (non-OpenShift cluster): %v",
			err,
		)
	} else {
		for _, update := range ver.Status.History {
			if update.State == configv1.CompletedUpdate {
				ocpVersion = update.Version
				break
			}
		}
	}

	cnvVersion := cdis.Items[0].Labels["app.kubernetes.io/version"]

	log.Printf("OCP version: %s, CNV version: %s", ocpVersion, cnvVersion)

	return status.VersionsResult{
		OCPVersion: ocpVersion,
		CNVVersion: cnvVersion,
		KubeVirt:   status.Passed(MessageKubeVirtAvailable),
	}, nil
}

// FIXME: allow providing specific golden image namespace in the config, instead of scanning all namespaces
func (c *Checkup) checkGoldenImages(ctx context.Context, namespaces *corev1.NamespaceList) (
	notUpToDate, noDataSource status.ListResult, err error) {
	log.Print("checkGoldenImages")

	const defaultGoldenImagesNamespace = "openshift-virtualization-os-images"
	var cs goldenImagesCheckState

	if ns, err := c.client.GetNamespace(ctx, defaultGoldenImagesNamespace); err == nil {
		if err := c.checkDataImportCrons(ctx, ns.Name, &cs); err != nil {
			return notUpToDate, noDataSource, err
		}
	}

	for i := range namespaces.Items {
		if ns := namespaces.Items[i].Name; ns != defaultGoldenImagesNamespace {
			if err := c.checkDataImportCrons(ctx, ns, &cs); err != nil {
				return notUpToDate, noDataSource, err
			}
		}
	}

	if c.cluster.goldenImagePvc == nil {
		if cs.fallbackPvcDefaultSC != nil {
			c.cluster.goldenImagePvc = cs.fallbackPvcDefaultSC
		} else if cs.fallbackPvc != nil {
			c.cluster.goldenImagePvc = cs.fallbackPvc
		}
	}

	storageClass := goldenImageStorageClass(c.cluster.goldenImagePvc, c.cluster.goldenImageSnap, c.cluster.defaultStorageClass)
	if pvc := c.cluster.goldenImagePvc; pvc != nil {
		log.Printf("Selected golden image PVC: %s/%s %v on StorageClass %q", pvc.Namespace, pvc.Name, pvc.Status.AccessModes, storageClass)
	} else if snap := c.cluster.goldenImageSnap; snap != nil {
		log.Printf("Selected golden image Snapshot: %s/%s on StorageClass %q", snap.Namespace, snap.Name, storageClass)
	} else {
		log.Print("No golden image PVC or Snapshot found")
	}

	return status.NewListResult(cs.notReadyDicNames, status.Failed(ErrGoldenImagesNotUpToDate)),
		status.NewListResult(cs.noDataSourceDicNames, status.Failed(ErrGoldenImageNoDataSource)), nil
}

func (c *Checkup) checkDataImportCrons(ctx context.Context, namespace string, cs *goldenImagesCheckState) error {
	dics, err := c.client.ListDataImportCrons(ctx, namespace)
	if err != nil {
		return err
	}

	sort.Slice(dics.Items, func(i, j int) bool {
		iTS := dics.Items[i].Status.LastImportTimestamp
		jTS := dics.Items[j].Status.LastImportTimestamp
		if iTS != nil && jTS != nil {
			return iTS.After(jTS.Time)
		}
		return iTS != nil && jTS == nil
	})

	for i := range dics.Items {
		dic := &dics.Items[i]
		pvc, snap, err := c.getGoldenImage(ctx, dic)
		if err != nil {
			if errors.Is(err, errGoldenImageNoDataSource) {
				cs.noDataSourceDicNames = append(cs.noDataSourceDicNames, dic.Namespace+"/"+dic.Name)
				continue
			} else if errors.Is(err, errGoldenImagesNotUpToDate) {
				cs.notReadyDicNames = append(cs.notReadyDicNames, dic.Namespace+"/"+dic.Name)
				continue
			}
			return err
		}

		c.updateGoldenImageSnapshot(snap)
		c.updateGoldenImagePvc(pvc, cs)
	}

	return nil
}

func (c *Checkup) getGoldenImage(ctx context.Context, dic *cdiv1.DataImportCron) (
	*corev1.PersistentVolumeClaim, *goldenImageSnapshot, error) {
	if !isDataImportCronUpToDate(dic.Status.Conditions) {
		return nil, nil, errGoldenImagesNotUpToDate
	}
	das, err := c.client.GetDataSource(ctx, dic.Namespace, dic.Spec.ManagedDataSource)
	if err != nil {
		return nil, nil, err
	}
	if !isDataSourceReady(das.Status.Conditions) {
		return nil, nil, errGoldenImagesNotUpToDate
	}

	if srcPvc := das.Spec.Source.PVC; srcPvc != nil {
		pvc, err := c.client.GetPersistentVolumeClaim(ctx, srcPvc.Namespace, srcPvc.Name)
		if err != nil {
			return nil, nil, err
		}
		return pvc, nil, nil
	}
	if srcSnap := das.Spec.Source.Snapshot; srcSnap != nil {
		snap, err := c.client.GetVolumeSnapshot(ctx, srcSnap.Namespace, srcSnap.Name)
		if err != nil {
			return nil, nil, err
		}
		storageClass := dic.Annotations["cdi.kubevirt.io/storage.import.storageClass"]
		return nil, &goldenImageSnapshot{VolumeSnapshot: snap, storageClass: storageClass}, nil
	}

	return nil, nil, errGoldenImageNoDataSource
}

func isDataImportCronUpToDate(conditions []cdiv1.DataImportCronCondition) bool {
	for i := range conditions {
		cond := conditions[i]
		if cond.Type == cdiv1.DataImportCronUpToDate && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func isDataSourceReady(conditions []cdiv1.DataSourceCondition) bool {
	for i := range conditions {
		cond := conditions[i]
		if cond.Type == cdiv1.DataSourceReady && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func (c *Checkup) updateGoldenImagePvc(pvc *corev1.PersistentVolumeClaim, cs *goldenImagesCheckState) {
	if pvc == nil {
		return
	}

	if sc := pvc.Spec.StorageClassName; sc != nil {
		if _, found := c.cluster.goldenImagePvcBySC[*sc]; !found {
			c.cluster.goldenImagePvcBySC[*sc] = pvc
		}
	}

	// Prefer golden image with configured/default storage class
	if c.cluster.goldenImagePvc != nil {
		sc := c.cluster.goldenImagePvc.Spec.StorageClassName
		if sc == nil {
			return
		}
		if *sc == c.cluster.defaultStorageClass || *sc == c.cluster.primaryTarget {
			return
		}
	}

	sc := pvc.Spec.StorageClassName
	if sc != nil && contains(c.cluster.goldenImageScs, *sc) {
		c.cluster.goldenImagePvc = pvc
	} else if cs.fallbackPvcDefaultSC == nil && (sc == nil || *sc == c.cluster.defaultStorageClass) {
		cs.fallbackPvcDefaultSC = pvc
	} else if cs.fallbackPvc == nil {
		cs.fallbackPvc = pvc
	}
}

func (c *Checkup) updateGoldenImageSnapshot(snap *goldenImageSnapshot) {
	if snap == nil {
		return
	}

	if _, found := c.cluster.goldenImageSnapBySC[snap.storageClass]; !found {
		c.cluster.goldenImageSnapBySC[snap.storageClass] = snap
	}
	if c.cluster.goldenImageSnap == nil {
		c.cluster.goldenImageSnap = snap
	}
}

func (e *execution) checkPVCCreationAndBinding(ctx context.Context) (status.Outcome, error) {
	log.Print("checkPVCCreationAndBinding")

	dv := &cdiv1.DataVolume{
		ObjectMeta: metav1.ObjectMeta{
			Name: e.pvcName(),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "v1",
				Kind:       "Pod",
				Name:       e.checkupConfig.PodName,
				UID:        types.UID(e.checkupConfig.PodUID),
			}},
			Annotations: map[string]string{
				"cdi.kubevirt.io/storage.bind.immediate.requested": StrTrue,
			},
		},
		Spec: cdiv1.DataVolumeSpec{
			Storage: &cdiv1.StorageSpec{
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("10Mi"),
					},
				},
			},
			Source: &cdiv1.DataVolumeSource{
				Blank: &cdiv1.DataVolumeBlankImage{},
			},
		},
	}

	sc := e.target.Name()
	log.Printf("PVC storage class %q", sc)
	dv.Spec.Storage.StorageClassName = &sc

	if _, err := e.client.CreateDataVolume(ctx, e.namespace, dv); err != nil {
		return status.APIError(err), err
	}
	e.testPVC = dv.Name

	outcome := e.waitForPVCBound(ctx)

	if err := e.client.DeleteDataVolume(ctx, e.namespace, dv.Name); err != nil {
		return outcome, err
	}
	e.testPVC = ""
	return outcome, nil
}

func (e *execution) waitForPVCBound(ctx context.Context) status.Outcome {
	pvcName := e.pvcName()
	conditionFn := func(ctx context.Context) (bool, error) {
		pvc, err := e.client.GetPersistentVolumeClaim(ctx, e.namespace, pvcName)
		if err != nil {
			return false, ignoreNotFound(err)
		}
		return pvc.Status.Phase == corev1.ClaimBound, nil
	}

	log.Printf("Waiting for PVC %q bound", pvcName)
	if err := wait.PollImmediateWithContext(ctx, pollInterval, time.Minute, conditionFn); err != nil {
		log.Printf("PVC %q failed to bound: %v", pvcName, err)
		return status.Failed(ErrPvcNotBound)
	}

	return passed(fmt.Sprintf("PVC %q bound", pvcName))
}

func (c *Checkup) hasSmartClone(ctx context.Context, sp *cdiv1.StorageProfile, vscs *snapshotv1.VolumeSnapshotClassList) bool {
	strategy := sp.Status.CloneStrategy
	provisioner := sp.Status.Provisioner

	if strategy != nil {
		if *strategy == cdiv1.CloneStrategyHostAssisted {
			return false
		}
		if *strategy == cdiv1.CloneStrategyCsiClone && provisioner != nil {
			_, err := c.client.GetCSIDriver(ctx, *provisioner)
			return err == nil
		}
	}

	if (strategy == nil || *strategy == cdiv1.CloneStrategySnapshot) && provisioner != nil {
		return hasDriver(vscs, *provisioner)
	}

	return false
}

func storageProfileClass(sp *cdiv1.StorageProfile) string {
	if sp.Status.StorageClass != nil {
		return *sp.Status.StorageClass
	}
	return sp.Name
}

func (c *Checkup) checkStorageProfiles(ctx context.Context, sps *cdiv1.StorageProfileList,
	vscs *snapshotv1.VolumeSnapshotClassList) (status.StorageProfileLists, status.ListResult) {
	var profiles status.StorageProfileLists
	var withEmptyClaimPropertySets []string

	log.Print("checkStorageProfiles")
	for i := range sps.Items {
		sp := &sps.Items[i]
		provisioner := sp.Status.Provisioner
		if provisioner == nil || unsupportedProvisioner(*provisioner) {
			continue
		}

		sc := sp.Status.StorageClass
		hasSmartClone := c.hasSmartClone(ctx, sp, vscs)
		hasRWX := hasRWX(sp.Status.ClaimPropertySets)
		if sc != nil && hasSmartClone && hasRWX {
			c.cluster.goldenImageScs = append(c.cluster.goldenImageScs, *sc)
		}

		profile := status.StorageProfileResult{
			SmartClone:             hasSmartClone,
			RWX:                    hasRWX,
			EmptyClaimPropertySets: len(sp.Status.ClaimPropertySets) == 0,
			SpecClaimPropertySets:  len(sp.Spec.ClaimPropertySets) != 0,
		}
		c.cluster.storageProfiles[storageProfileClass(sp)] = profile

		if profile.EmptyClaimPropertySets {
			withEmptyClaimPropertySets = append(withEmptyClaimPropertySets, sp.Name)
		}
		if profile.SpecClaimPropertySets {
			profiles.WithSpecClaimPropertySets = append(profiles.WithSpecClaimPropertySets, sp.Name)
		}
		if hasSmartClone {
			profiles.WithSmartClone = append(profiles.WithSmartClone, sp.Name)
		}
		if hasRWX {
			profiles.WithRWX = append(profiles.WithRWX, sp.Name)
		}
	}

	return profiles, status.NewListResult(withEmptyClaimPropertySets, status.Failed(ErrEmptyClaimPropertySets))
}

func hasRWX(cpSets []cdiv1.ClaimPropertySet) bool {
	for i := range cpSets {
		cpSet := cpSets[i]
		for i := range cpSet.AccessModes {
			am := cpSet.AccessModes[i]
			if am == corev1.ReadWriteMany {
				return true
			}
		}
	}
	return false
}

func (c *Checkup) checkVolumeSnapShotClasses(sps *cdiv1.StorageProfileList,
	vscs *snapshotv1.VolumeSnapshotClassList) status.Names {
	log.Print("checkVolumeSnapShotClasses")

	var spNames status.Names
	for i := range sps.Items {
		sp := &sps.Items[i]
		strategy := sp.Status.CloneStrategy
		provisioner := sp.Status.Provisioner
		if (strategy == nil || *strategy == cdiv1.CloneStrategySnapshot) &&
			provisioner != nil && !unsupportedProvisioner(*provisioner) &&
			!hasDriver(vscs, *provisioner) {
			spNames = append(spNames, sp.Name)
			if profile, found := c.cluster.storageProfiles[storageProfileClass(sp)]; found {
				profile.MissingVolumeSnapshotClass = true
				c.cluster.storageProfiles[storageProfileClass(sp)] = profile
			}
		}
	}
	// FIXME: not sure the checkup should fail on this one
	return spNames
}

func unsupportedProvisioner(provisioner string) bool {
	_, ok := UnsupportedProvisioners[provisioner]
	return ok
}

func hasDriver(vscs *snapshotv1.VolumeSnapshotClassList, driver string) bool {
	for i := range vscs.Items {
		vsc := vscs.Items[i]
		if vsc.Driver == driver {
			return true
		}
	}
	return false
}

func (c *Checkup) checkVMIs(ctx context.Context, namespaces *corev1.NamespaceList, scs *storagev1.StorageClassList) (
	nonVirtRbd, unsetEfs status.ListResult, err error) {
	var vmisWithNonVirtRbdSC, vmisWithUnsetEfsSC []string

	log.Print("checkVMIs")
	virtSC, err := c.getVirtStorageClass(scs)
	if err != nil {
		return nonVirtRbd, unsetEfs, err
	}
	unsetEfsSC, err := c.getUnsetEfsStorageClass(scs)
	if err != nil {
		return nonVirtRbd, unsetEfs, err
	}
	if virtSC == nil && unsetEfsSC == nil {
		none := status.ListResult{Outcome: status.Passed("")}
		return none, none, nil
	}

	for i := range namespaces.Items {
		ns := namespaces.Items[i]
		vmis, err := c.client.ListVirtualMachinesInstances(ctx, ns.Name)
		if err != nil {
			return nonVirtRbd, unsetEfs, fmt.Errorf("failed ListVirtualMachinesInstances: %s", err)
		}
		for i := range vmis.Items {
			vmi := vmis.Items[i]
			if vmi.Status.Phase != kvcorev1.Running {
				continue
			}

			hasNonVirtRbdSC, hasUnsetEfsSC, err := c.checkVMIVolumes(ctx, &vmi, virtSC, unsetEfsSC)
			if err != nil {
				return nonVirtRbd, unsetEfs, err
			}
			if hasNonVirtRbdSC {
				vmisWithNonVirtRbdSC = append(vmisWithNonVirtRbdSC, vmi.Namespace+"/"+vmi.Name)
			}
			if hasUnsetEfsSC {
				vmisWithUnsetEfsSC = append(vmisWithUnsetEfsSC, vmi.Namespace+"/"+vmi.Name)
			}
		}
	}

	// FIXME: not sure the checkup should fail on this one
	nonVirtRbd = status.NewListResult(vmisWithNonVirtRbdSC, status.Warning(MessageVMsWithNonVirtRbdStorageClass))
	unsetEfs = status.NewListResult(vmisWithUnsetEfsSC, status.Failed(ErrVMsWithUnsetEfsStorageClass))
	return nonVirtRbd, unsetEfs, nil
}

func (c *Checkup) getVirtStorageClass(scs *storagev1.StorageClassList) (*string, error) {
	var virtSC *string

	hasVirtParams := func(sc *storagev1.StorageClass) bool {
		return strings.Contains(sc.Provisioner, "rbd.csi.ceph.com") &&
			sc.Parameters["mounter"] == "rbd" &&
			sc.Parameters["mapOptions"] == "krbd:rxbounce"
	}

	// First look for SC named with virtualization suffix
	for i := range scs.Items {
		sc := &scs.Items[i]
		if strings.HasSuffix(sc.Name, "-ceph-rbd-virtualization") {
			if virtSC != nil {
				return nil, errors.New("multiple virt StorageClasses")
			}
			if hasVirtParams(sc) {
				virtSC = &sc.Name
			}
		}
	}

	if virtSC != nil {
		return virtSC, nil
	}

	// If virt SC not found, look for one with virt params
	for i := range scs.Items {
		sc := &scs.Items[i]
		if hasVirtParams(sc) {
			if virtSC != nil {
				return nil, errors.New("multiple virt StorageClasses")
			}
			virtSC = &sc.Name
		}
	}

	return virtSC, nil
}

func (c *Checkup) getUnsetEfsStorageClass(scs *storagev1.StorageClassList) (*string, error) {
	var unsetEfsSC *string
	for i := range scs.Items {
		sc := scs.Items[i]
		if strings.Contains(sc.Provisioner, "efs.csi.aws.com") &&
			(sc.Parameters["uid"] == "" || sc.Parameters["gid"] == "") {
			if unsetEfsSC != nil {
				return nil, errors.New("multiple unset EFS StorageClasses")
			}
			unsetEfsSC = &sc.Name
		}
	}
	return unsetEfsSC, nil
}

func (c *Checkup) checkVMIVolumes(ctx context.Context, vmi *kvcorev1.VirtualMachineInstance, virtSC, unsetEfsSC *string) (
	hasNonVirtRbdSC bool, hasUnsetEfsSC bool, err error) {
	vols := vmi.Spec.Volumes
	for i := range vols {
		var pv *corev1.PersistentVolume
		pv, err = c.getVolumePV(ctx, vols[i], vmi.Namespace)
		if err != nil || pv == nil {
			return
		}
		if !hasNonVirtRbdSC && pvHasNonVirtRbdStorageClass(pv, virtSC) {
			hasNonVirtRbdSC = true
		}
		if !hasUnsetEfsSC && pvHasUnsetEfsStorageClass(pv, unsetEfsSC) {
			hasUnsetEfsSC = true
		}
	}
	return
}

func (c *Checkup) getVolumePV(ctx context.Context, vol kvcorev1.Volume, namespace string) (*corev1.PersistentVolume, error) {
	pvcName := ""
	if pvc := vol.PersistentVolumeClaim; pvc != nil {
		pvcName = pvc.ClaimName
	} else if dv := vol.DataVolume; dv != nil {
		pvcName = dv.Name
	} else {
		return nil, nil
	}
	pvc, err := c.client.GetPersistentVolumeClaim(ctx, namespace, pvcName)
	if err != nil {
		return nil, fmt.Errorf("failed GetPersistentVolumeClaim: %s", err)
	}
	pv, err := c.client.GetPersistentVolume(ctx, pvc.Spec.VolumeName)
	if err != nil {
		return nil, fmt.Errorf("failed GetPersistentVolume: %s", err)
	}
	return pv, nil
}

func pvHasNonVirtRbdStorageClass(pv *corev1.PersistentVolume, virtSC *string) bool {
	return virtSC != nil && pv.Spec.CSI != nil &&
		strings.Contains(pv.Spec.CSI.Driver, "rbd.csi.ceph.com") &&
		pv.Spec.StorageClassName != *virtSC
}

func pvHasUnsetEfsStorageClass(pv *corev1.PersistentVolume, unsetEfsSC *string) bool {
	return unsetEfsSC != nil && pv.Spec.CSI != nil &&
		pv.Spec.CSI.Driver == "efs.csi.aws.com" &&
		pv.Spec.StorageClassName == *unsetEfsSC
}

func (c *Checkup) Teardown(ctx context.Context) error {
	var errs []error
	var remaining []*execution
	for _, e := range c.executions {
		if err := e.teardown(ctx); err != nil {
			errs = append(errs, err)
			remaining = append(remaining, e)
		}
	}
	c.executions = remaining

	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("teardown: %w", err)
	}
	return nil
}

func (e *execution) teardown(ctx context.Context) error {
	var errs []error
	appendTeardownErr := func(action, name string, err error) {
		if err = ignoreNotFound(err); err != nil {
			errs = append(errs, fmt.Errorf("%s %q: %w", action, name, err))
		}
	}

	if e.testPVC != "" {
		appendTeardownErr("delete DataVolume", e.testPVC, e.client.DeleteDataVolume(ctx, e.namespace, e.testPVC))
		appendTeardownErr("delete PVC", e.testPVC, e.client.DeletePersistentVolumeClaim(ctx, e.namespace, e.testPVC))
	}

	if e.vmUnderTest != nil {
		appendTeardownErr("delete restore", e.restoreName(),
			e.client.DeleteVirtualMachineRestore(ctx, e.namespace, e.restoreName()))
		appendTeardownErr("delete snapshot", e.snapshotName(),
			e.client.DeleteVirtualMachineSnapshot(ctx, e.namespace, e.snapshotName()))
		appendTeardownErr("delete VM", e.vmUnderTest.Name,
			e.client.DeleteVirtualMachine(ctx, e.namespace, e.vmUnderTest.Name))
		appendTeardownErr("delete DataVolume", e.hotplugVolumeName(),
			e.client.DeleteDataVolume(ctx, e.namespace, e.hotplugVolumeName()))
		appendTeardownErr("delete PVC", e.hotplugVolumeName(),
			e.client.DeletePersistentVolumeClaim(ctx, e.namespace, e.hotplugVolumeName()))
	}

	if e.goldenImageCopy != "" {
		appendTeardownErr("delete DataVolume", e.goldenImageCopy,
			e.client.DeleteDataVolume(ctx, e.namespace, e.goldenImageCopy))
		appendTeardownErr("delete PVC", e.goldenImageCopy,
			e.client.DeletePersistentVolumeClaim(ctx, e.namespace, e.goldenImageCopy))
	}

	return errors.Join(errs...)
}

func (c *Checkup) Config() config.Config {
	return c.checkupConfig
}

func (e *execution) checkVMIBoot(ctx context.Context) (status.Outcome, error) {
	log.Print("checkVMIBoot")

	if outcome := e.goldenImageSkipped(); outcome != nil {
		return *outcome, nil
	}

	vmName := e.vmName()
	e.vmUnderTest = newVMUnderTest(vmName, e.target.Name(), e.goldenImagePvc, e.goldenImageSnap,
		e.checkupConfig, e.checkupConfig.NumOfDataVolumes)
	log.Printf("Creating VM %q", vmName)
	if _, err := e.client.CreateVirtualMachine(ctx, e.namespace, e.vmUnderTest); err != nil {
		err = fmt.Errorf("failed to create VM: %w", err)
		return status.APIError(err), err
	}

	outcome := e.waitForVMIBoot(ctx, vmName)
	e.vmBooted = outcome.Status == status.CheckPassed
	return outcome, nil
}

func (e *execution) checkVMVolumeClone(ctx context.Context) (status.CloneResult, error) {
	log.Print("checkVMVolumeClone")

	if e.vmUnderTest == nil {
		return status.CloneResult{Outcome: status.Skipped(status.ReasonNoVM, "")}, nil
	}

	pvc, err := e.client.GetPersistentVolumeClaim(ctx, e.namespace, getVMDvName(e.vmUnderTest.Name))
	if k8serrors.IsNotFound(err) && !e.vmBooted {
		return status.CloneResult{Outcome: *skipped(status.ReasonVMNotBooted, MessageSkipVMNotBooted)}, nil
	}
	if err != nil {
		return status.CloneResult{Outcome: status.APIError(err)}, err
	}

	result := newCloneResult(pvc)
	if result.FallbackReason != "" && result.Type != "snapshot" && result.Type != "csi-clone" {
		result.Outcome = failed(fmt.Sprintf("DV cloneType: %q\nDV clone fallback reason: %s", result.Type, result.FallbackReason))
		return result, nil
	}
	if !e.vmBooted && pvc.Status.Phase != corev1.ClaimBound {
		result.Outcome = *skipped(status.ReasonVMNotBooted, MessageSkipVMNotBooted)
		return result, nil
	}
	result.Outcome = passed(fmt.Sprintf("DV cloneType: %q", result.Type))
	return result, nil
}

func newCloneResult(pvc *corev1.PersistentVolumeClaim) status.CloneResult {
	return status.CloneResult{
		Type:           pvc.Annotations["cdi.kubevirt.io/cloneType"],
		FallbackReason: pvc.Annotations["cdi.kubevirt.io/cloneFallbackReason"],
	}
}

func (e *execution) goldenImageSkipped() *status.Outcome {
	if e.goldenImageCopyFailed {
		return skipped(status.ReasonGoldenImageCopyFailed, MessageSkipGoldenImageCopyFailed)
	}
	if e.goldenImagePvc == nil && e.goldenImageSnap == nil {
		return skipped(status.ReasonNoGoldenImage, MessageSkipNoGoldenImage)
	}
	return nil
}

func (e *execution) startGoldenImageCopy(ctx context.Context) error {
	storageClass := e.target.Name()
	if (e.goldenImagePvc == nil && e.goldenImageSnap == nil) || e.goldenImageStorageClass == storageClass {
		return nil
	}

	source := &cdiv1.DataVolumeSource{}
	if pvc := e.goldenImagePvc; pvc != nil {
		source.PVC = &cdiv1.DataVolumeSourcePVC{Namespace: pvc.Namespace, Name: pvc.Name}
	} else {
		source.Snapshot = &cdiv1.DataVolumeSourceSnapshot{Namespace: e.goldenImageSnap.Namespace, Name: e.goldenImageSnap.Name}
	}

	dv := &cdiv1.DataVolume{
		ObjectMeta: metav1.ObjectMeta{
			Name: e.goldenImageCopyName(),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "v1",
				Kind:       "Pod",
				Name:       e.checkupConfig.PodName,
				UID:        types.UID(e.checkupConfig.PodUID),
			}},
			Annotations: map[string]string{
				"cdi.kubevirt.io/storage.bind.immediate.requested": StrTrue,
			},
		},
		Spec: cdiv1.DataVolumeSpec{
			Source:  source,
			Storage: &cdiv1.StorageSpec{StorageClassName: &storageClass},
		},
	}

	log.Printf("Copying golden image to StorageClass %q as DataVolume %q", storageClass, dv.Name)
	if _, err := e.client.CreateDataVolume(ctx, e.namespace, dv); err != nil {
		return fmt.Errorf("failed to create golden image copy: %w", err)
	}
	e.goldenImageCopy = dv.Name
	return nil
}

func (e *execution) checkGoldenImageCopy(ctx context.Context) (status.GoldenImageCopyResult, error) {
	log.Print("checkGoldenImageCopy")

	var result status.GoldenImageCopyResult
	if e.goldenImagePvc == nil && e.goldenImageSnap == nil {
		result.Outcome = *skipped(status.ReasonNoGoldenImage, MessageSkipNoGoldenImage)
		return result, nil
	}
	if e.goldenImageCopy == "" {
		result.Outcome = *skipped(status.ReasonGoldenImageOnTarget, MessageSkipGoldenImageOnTarget)
		return result, nil
	}

	result.DataVolume, result.SourceStorageClass = e.goldenImageCopy, e.goldenImageStorageClass
	err := wait.PollImmediateWithContext(ctx, pollInterval, e.checkupConfig.VMITimeout, e.goldenImageCopyDone)
	if errors.Is(err, errDataVolumeFailed) || errors.Is(err, wait.ErrWaitTimeout) {
		e.goldenImageCopyFailed = true
		result.Outcome = failed(fmt.Sprintf("Golden image copy %q from StorageClass %q failed: %v",
			e.goldenImageCopy, e.goldenImageStorageClass, err))
		return result, nil
	}
	if err != nil {
		err = fmt.Errorf("failed to get golden image copy %q: %w", e.goldenImageCopy, err)
		result.Outcome = status.APIError(err)
		return result, err
	}

	pvc, err := e.client.GetPersistentVolumeClaim(ctx, e.namespace, e.goldenImageCopy)
	if err != nil {
		result.Outcome = status.APIError(err)
		return result, err
	}

	result.CloneResult = newCloneResult(pvc)
	if result.FallbackReason == "" {
		result.Outcome = passed(fmt.Sprintf("Golden image copied from StorageClass %q to DataVolume %q, cloneType: %q",
			e.goldenImageStorageClass, e.goldenImageCopy, result.Type))
	} else {
		result.Outcome = status.Warning(fmt.Sprintf("Golden image copied from StorageClass %q using a host-assisted fallback: %s",
			e.goldenImageStorageClass, result.FallbackReason))
		log.Print(result.Message)
	}

	storageClass := e.target.Name()
	e.goldenImagePvc = &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: e.goldenImageCopy, Namespace: e.namespace},
		Spec:       corev1.PersistentVolumeClaimSpec{StorageClassName: &storageClass},
	}
	e.goldenImageSnap = nil
	return result, nil
}

// goldenImageCopyDone reports whether the copy is populated. A garbage-collected DataVolume leaves
// its PVC, which also means done.
func (e *execution) goldenImageCopyDone(ctx context.Context) (bool, error) {
	dv, err := e.client.GetDataVolume(ctx, e.namespace, e.goldenImageCopy)
	if k8serrors.IsNotFound(err) {
		_, err = e.client.GetPersistentVolumeClaim(ctx, e.namespace, e.goldenImageCopy)
		return err == nil, ignoreNotFound(err)
	}
	if err != nil {
		return false, err
	}
	if dv.Status.Phase == cdiv1.Failed {
		return false, fmt.Errorf("%w: %s", errDataVolumeFailed, dataVolumeConditionMessages(dv))
	}
	return dv.Status.Phase == cdiv1.Succeeded, nil
}

func dataVolumeConditionMessages(dv *cdiv1.DataVolume) string {
	var messages []string
	for i := range dv.Status.Conditions {
		if message := dv.Status.Conditions[i].Message; message != "" {
			messages = append(messages, message)
		}
	}
	if len(messages) == 0 {
		return "no reason reported"
	}
	return strings.Join(messages, "; ")
}

func (e *execution) checkVMILiveMigration(ctx context.Context) (status.Outcome, error) {
	log.Print("checkVMILiveMigration")

	if outcome := e.vmCheckSkipped(vmLiveMigrationCheck); outcome != nil {
		return *outcome, nil
	}
	outcome, err := e.migrationSkipped(ctx)
	if err != nil {
		return status.APIError(err), err
	}
	if outcome != nil {
		return *outcome, nil
	}

	vmName := e.vmUnderTest.Name
	vmim := &kvcorev1.VirtualMachineInstanceMigration{
		TypeMeta: metav1.TypeMeta{
			Kind:       kvcorev1.VirtualMachineInstanceGroupVersionKind.Kind,
			APIVersion: kvcorev1.GroupVersion.String(),
		},
		ObjectMeta: metav1.ObjectMeta{
			Name: e.migrationName(),
		},
		Spec: kvcorev1.VirtualMachineInstanceMigrationSpec{
			VMIName: vmName,
		},
	}

	if _, err := e.client.CreateVirtualMachineInstanceMigration(ctx, e.namespace, vmim); err != nil {
		err = fmt.Errorf("failed to create VMI LiveMigration: %w", err)
		return status.APIError(err), err
	}

	return e.waitForVMIStatus(ctx, vmName, "migration completed",
		func(vmi *kvcorev1.VirtualMachineInstance) (done bool, err error) {
			ms := vmi.Status.MigrationState
			if ms == nil {
				return false, nil
			}
			if ms.Failed {
				return false, e.migrationFailure(vmim.Name)
			}
			return ms.Completed && ms.EndTimestamp != nil, nil
		}), nil
}

func (e *execution) migrationSkipped(ctx context.Context) (*status.Outcome, error) {
	nodes, err := e.client.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	if len(nodes.Items) == 1 {
		return skipped(status.ReasonSingleNode, MessageSkipSingleNode), nil
	}

	vmi, err := e.client.GetVirtualMachineInstance(ctx, e.namespace, e.vmUnderTest.Name)
	if err != nil {
		return nil, err
	}
	for i := range vmi.Status.Conditions {
		cond := vmi.Status.Conditions[i]
		if cond.Type == kvcorev1.VirtualMachineInstanceIsMigratable && cond.Status == corev1.ConditionFalse {
			return skipped(status.ReasonNotMigratable, cond.Message), nil
		}
	}

	return nil, nil
}

// migrationFailure returns an error explaining why the migration failed.
func (e *execution) migrationFailure(name string) error {
	vmim, err := e.client.GetVirtualMachineInstanceMigration(e.namespace, name)
	if err != nil {
		return fmt.Errorf("migration failed (could not read reason: %w)", err)
	}

	var reasons []string
	for i := range vmim.Status.Conditions {
		cond := vmim.Status.Conditions[i]
		if cond.Status == corev1.ConditionTrue && cond.Message != "" {
			reasons = append(reasons, cond.Message)
		}
	}
	if len(reasons) > 0 {
		return fmt.Errorf("migration failed: %s", strings.Join(reasons, "\n"))
	}

	return errors.New("migration failed")
}

func (e *execution) checkVMHotplugVolume(ctx context.Context) (status.HotplugResult, error) {
	log.Print("checkVMHotplugVolume")

	result := status.HotplugResult{Attach: status.NotRun(), Detach: status.NotRun()}
	if outcome := e.vmCheckSkipped(vmHotplugVolumeCheck); outcome != nil {
		result.Outcome = *outcome
		return result, nil
	}

	result.VolumeName = e.hotplugVolumeName()
	var err error
	if result.Attach, err = e.attachVolume(ctx, result.VolumeName); err == nil {
		result.Detach, err = e.detachVolume(ctx, result.VolumeName)
	}
	result.Outcome = status.Combine(result.Attach, result.Detach)
	return result, err
}

func (e *execution) attachVolume(ctx context.Context, volumeName string) (status.Outcome, error) {
	dv := &cdiv1.DataVolume{
		ObjectMeta: metav1.ObjectMeta{
			Name: volumeName,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "v1",
				Kind:       "Pod",
				Name:       e.checkupConfig.PodName,
				UID:        types.UID(e.checkupConfig.PodUID),
			}},
		},
		Spec: e.vmUnderTest.Spec.DataVolumeTemplates[0].Spec,
	}
	if _, err := e.client.CreateDataVolume(ctx, e.namespace, dv); err != nil {
		return status.APIError(err), err
	}

	vmName := e.vmUnderTest.Name
	if err := e.hotplugVolume(ctx, vmName, volumeName); err != nil {
		return status.APIError(err), err
	}

	return e.waitForVMIStatus(ctx, vmName, "hotplug volume ready",
		func(vmi *kvcorev1.VirtualMachineInstance) (done bool, err error) {
			for i := range vmi.Status.VolumeStatus {
				vs := vmi.Status.VolumeStatus[i]
				// Assuming single HotplugVolume
				if vs.HotplugVolume != nil {
					return vs.Phase == kvcorev1.VolumeReady, nil
				}
			}
			return false, nil
		}), nil
}

func (e *execution) detachVolume(ctx context.Context, volumeName string) (status.Outcome, error) {
	vmName := e.vmUnderTest.Name
	if err := e.unplugVolume(ctx, vmName, volumeName); err != nil {
		return status.APIError(err), err
	}

	return e.waitForVMIStatus(ctx, vmName, "hotplug volume removed",
		func(vmi *kvcorev1.VirtualMachineInstance) (done bool, err error) {
			for i := range vmi.Status.VolumeStatus {
				vs := vmi.Status.VolumeStatus[i]
				if vs.HotplugVolume != nil {
					return false, nil
				}
			}
			return true, nil
		}), nil
}

func (e *execution) hotplugVolume(ctx context.Context, vmName, volumeName string) error {
	vm, err := e.client.GetVirtualMachine(ctx, e.namespace, vmName)
	if err != nil {
		return err
	}
	original := vm.DeepCopy()

	volume := kvcorev1.Volume{
		Name: volumeName,
		VolumeSource: kvcorev1.VolumeSource{
			DataVolume: &kvcorev1.DataVolumeSource{
				Name:         volumeName,
				Hotpluggable: true,
			},
		},
	}
	disk := kvcorev1.Disk{
		Name: volumeName,
		DiskDevice: kvcorev1.DiskDevice{
			Disk: &kvcorev1.DiskTarget{
				Bus: kvcorev1.DiskBusSCSI,
			},
		},
	}

	vm.Spec.Template.Spec.Volumes = append(vm.Spec.Template.Spec.Volumes, volume)
	vm.Spec.Template.Spec.Domain.Devices.Disks = append(vm.Spec.Template.Spec.Domain.Devices.Disks, disk)

	_, err = e.client.PatchVirtualMachine(ctx, e.namespace, original, vm)
	return err
}

func (e *execution) unplugVolume(ctx context.Context, vmName, volumeName string) error {
	vm, err := e.client.GetVirtualMachine(ctx, e.namespace, vmName)
	if err != nil {
		return err
	}
	original := vm.DeepCopy()

	filteredVolumes := make([]kvcorev1.Volume, 0, len(vm.Spec.Template.Spec.Volumes))
	for _, vol := range vm.Spec.Template.Spec.Volumes {
		if vol.Name != volumeName {
			filteredVolumes = append(filteredVolumes, vol)
		}
	}
	vm.Spec.Template.Spec.Volumes = filteredVolumes

	filteredDisks := make([]kvcorev1.Disk, 0, len(vm.Spec.Template.Spec.Domain.Devices.Disks))
	for _, disk := range vm.Spec.Template.Spec.Domain.Devices.Disks {
		if disk.Name != volumeName {
			filteredDisks = append(filteredDisks, disk)
		}
	}
	vm.Spec.Template.Spec.Domain.Devices.Disks = filteredDisks

	_, err = e.client.PatchVirtualMachine(ctx, e.namespace, original, vm)
	return err
}

func (e *execution) checkConcurrentVMIBoot(ctx context.Context) status.BootResult {
	numOfVMs := e.checkupConfig.NumOfVMs
	log.Printf("checkConcurrentVMIBoot numOfVMs:%d", numOfVMs)

	if outcome := e.concurrentVMBootSkipped(); outcome != nil {
		return status.BootResult{Outcome: *outcome}
	}
	if err := ctx.Err(); err != nil {
		return status.BootResult{Outcome: failed(fmt.Sprintf("Concurrent VMs not started: %v", err))}
	}

	var wg sync.WaitGroup
	problems := make([]string, numOfVMs)
	for i := range numOfVMs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			problems[i] = e.bootConcurrentVM(ctx, e.concurrentVMName(i))
		}()
	}
	wg.Wait()

	result := status.BootResult{VMCount: numOfVMs}
	var details []string
	for i, problem := range problems {
		if problem != "" {
			result.FailedVMs = append(result.FailedVMs, e.concurrentVMName(i))
			details = append(details, fmt.Sprintf("%s: %s", e.concurrentVMName(i), problem))
		}
	}
	if len(details) > 0 {
		result.Outcome = failed(fmt.Sprintf("%s: %s", ErrBootFailedOnSomeVMs, strings.Join(details, ", ")))
	} else {
		result.Outcome = passed(MessageBootCompletedOnAllVMs)
	}
	return result
}

func (e *execution) concurrentVMBootSkipped() *status.Outcome {
	if outcome := e.skippedByConfig(concurrentVMBootCheck); outcome != nil {
		return outcome
	}
	if outcome := e.goldenImageSkipped(); outcome != nil {
		return outcome
	}
	if !e.vmBooted {
		return skipped(status.ReasonVMNotBooted, MessageSkipVMNotBooted)
	}
	return nil
}

func (e *execution) concurrentVMName(index int) string {
	return fmt.Sprintf("%s-%d", e.vmName(), index+1)
}

func (e *execution) bootConcurrentVM(ctx context.Context, vmName string) string {
	log.Printf("Creating VM %q", vmName)
	vm := newVMUnderTest(vmName, e.target.Name(), e.goldenImagePvc, e.goldenImageSnap,
		e.checkupConfig, max(e.checkupConfig.NumOfDataVolumes, 1))
	if _, err := e.client.CreateVirtualMachine(ctx, e.namespace, vm); err != nil {
		log.Printf("failed to create VM %q: %s", vmName, err)
		return err.Error()
	}

	defer func() {
		deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteTimeout)
		defer cancel()
		if err := e.client.DeleteVirtualMachine(deleteCtx, e.namespace, vmName); err != nil {
			log.Printf("failed to delete VM %q: %s", vmName, err)
		}
	}()

	if outcome := e.waitForVMIBoot(ctx, vmName); outcome.Status == status.CheckFailed {
		return outcome.Message
	}
	return ""
}

func (e *execution) waitForVMIBoot(ctx context.Context, vmName string) status.Outcome {
	return e.waitForVMIStatus(ctx, vmName, "successfully booted",
		func(vmi *kvcorev1.VirtualMachineInstance) (done bool, err error) {
			for i := range vmi.Status.Conditions {
				condition := vmi.Status.Conditions[i]
				if condition.Type == kvcorev1.VirtualMachineInstanceAgentConnected && condition.Status == corev1.ConditionTrue {
					return true, nil
				}
			}
			return false, nil
		})
}

type checkVMIStatusFn func(*kvcorev1.VirtualMachineInstance) (done bool, err error)

func (e *execution) waitForVMIStatus(ctx context.Context, vmName, checkMsg string, checkVMIStatus checkVMIStatusFn) status.Outcome {
	conditionFn := func(ctx context.Context) (bool, error) {
		vmi, err := e.client.GetVirtualMachineInstance(ctx, e.namespace, vmName)
		if err != nil {
			return false, ignoreNotFound(err)
		}
		return checkVMIStatus(vmi)
	}

	log.Printf("Waiting for VMI %q to reach: %s", vmName, checkMsg)
	if err := wait.PollImmediateWithContext(ctx, pollInterval, e.checkupConfig.VMITimeout, conditionFn); err != nil {
		return failed(fmt.Sprintf("failed waiting for VMI %q %s: %v", vmName, checkMsg, err))
	}
	return passed(fmt.Sprintf("VMI %q %s", vmName, checkMsg))
}

func (e *execution) waitForVMSnapshotReady(ctx context.Context) (time.Duration, error) {
	waitStart := time.Now()
	log.Printf("Waiting for VMSnapshot %q ready (started at %s)", e.snapshotName(), waitStart.Format(time.RFC3339))
	err := wait.PollImmediateWithContext(ctx, pollInterval, e.checkupConfig.VMITimeout, func(ctx context.Context) (bool, error) {
		snapshot, err := e.client.GetVirtualMachineSnapshot(ctx, e.namespace, e.snapshotName())
		if err != nil {
			return false, ignoreNotFound(err)
		}
		if snapshot.Status != nil && snapshot.Status.ReadyToUse != nil && *snapshot.Status.ReadyToUse {
			return true, nil
		}
		if snapshot.Status != nil && snapshot.Status.Phase == snapshotv1alpha1.Failed {
			if snapshot.Status.Error != nil && snapshot.Status.Error.Message != nil {
				return false, fmt.Errorf("snapshot failed: %s", *snapshot.Status.Error.Message)
			}
			return false, errors.New("snapshot failed")
		}
		return false, nil
	})
	elapsed := time.Since(waitStart).Round(time.Millisecond)
	if err != nil {
		return elapsed, fmt.Errorf("failed waiting for VMSnapshot %q after %s: %w", e.snapshotName(), elapsed, err)
	}
	log.Printf("VMSnapshot %q ReadyToUse after %s", e.snapshotName(), elapsed)
	return elapsed, nil
}

func (e *execution) validateVMSnapshot(snapshot *snapshotv1alpha1.VirtualMachineSnapshot) string {
	if snapshot.Status == nil || snapshot.Status.Phase != snapshotv1alpha1.Succeeded {
		phase := "has no status"
		if snapshot.Status != nil {
			phase = string(snapshot.Status.Phase)
		}
		return fmt.Sprintf("VMSnapshot %q phase is %s, expected Succeeded", e.snapshotName(), phase)
	}

	actual := sets.New[snapshotv1alpha1.Indication](snapshot.Status.Indications...)
	indicationsWithGA := sets.New(
		snapshotv1alpha1.VMSnapshotOnlineSnapshotIndication,
		snapshotv1alpha1.VMSnapshotGuestAgentIndication,
	)
	indicationsWithoutGA := sets.New(
		snapshotv1alpha1.VMSnapshotOnlineSnapshotIndication,
		snapshotv1alpha1.VMSnapshotNoGuestAgentIndication,
	)
	if !actual.Equal(indicationsWithGA) && !actual.Equal(indicationsWithoutGA) {
		return fmt.Sprintf("VMSnapshot %q indications %v do not equal expected %v or %v",
			e.snapshotName(), sets.List(actual), sets.List(indicationsWithGA), sets.List(indicationsWithoutGA))
	}

	if snapshot.Status.SnapshotVolumes == nil {
		return fmt.Sprintf("VMSnapshot %q has no SnapshotVolumes", e.snapshotName())
	}
	return ""
}

func addSnapshotData(result *status.SnapshotResult, snapshot *snapshotv1alpha1.VirtualMachineSnapshot) {
	if snapshot.Status == nil {
		return
	}
	result.ReadyToUse = snapshot.Status.ReadyToUse
	if created := snapshot.Status.CreationTime; created != nil {
		result.CreationTime = created
		result.CreationDurationMs = milliseconds(created.Sub(snapshot.CreationTimestamp.Time))
	}
	for _, indication := range snapshot.Status.Indications {
		result.Indications = append(result.Indications, string(indication))
	}
	if volumes := snapshot.Status.SnapshotVolumes; volumes != nil {
		result.IncludedVolumes, result.ExcludedVolumes = volumes.IncludedVolumes, volumes.ExcludedVolumes
	}
}

func milliseconds(d time.Duration) *int64 {
	return new(d.Round(time.Millisecond).Milliseconds())
}

func (e *execution) checkVMSnapshot(ctx context.Context) (status.SnapshotResult, error) {
	log.Print("checkVMSnapshot")

	if outcome := e.vmCheckSkipped(vmSnapshotCheck); outcome != nil {
		return status.SnapshotResult{Outcome: *outcome}, nil
	}

	result := status.SnapshotResult{Name: e.snapshotName()}
	vmSnapshot := &snapshotv1alpha1.VirtualMachineSnapshot{
		ObjectMeta: metav1.ObjectMeta{
			Name: result.Name,
		},
		Spec: snapshotv1alpha1.VirtualMachineSnapshotSpec{
			Source: corev1.TypedLocalObjectReference{
				APIGroup: new("kubevirt.io"),
				Kind:     "VirtualMachine",
				Name:     e.vmUnderTest.Name,
			},
		},
	}

	log.Printf("Creating VMSnapshot %q at %s", result.Name, time.Now().Format(time.RFC3339))
	if _, err := e.client.CreateVirtualMachineSnapshot(ctx, e.namespace, vmSnapshot); err != nil {
		err = fmt.Errorf("failed to create VMSnapshot: %w", err)
		result.Outcome = status.APIError(err)
		return result, err
	}
	log.Printf("VMSnapshot %q created", result.Name)

	elapsed, waitErr := e.waitForVMSnapshotReady(ctx)
	if waitErr != nil {
		result.Outcome = failed(waitErr.Error())
		return result, nil
	}
	result.ReadyDurationMs = milliseconds(elapsed)

	snapshot, err := e.client.GetVirtualMachineSnapshot(ctx, e.namespace, result.Name)
	if err != nil {
		err = fmt.Errorf("failed to get VMSnapshot %q: %w", result.Name, err)
		result.Outcome = status.APIError(err)
		return result, err
	}
	addSnapshotData(&result, snapshot)
	if problem := e.validateVMSnapshot(snapshot); problem != "" {
		result.Outcome = failed(problem)
		return result, nil
	}

	result.Outcome = passed(fmt.Sprintf("VMSnapshot for VM %q succeeded", e.vmUnderTest.Name))
	e.vmSnapshotReady = true
	return result, nil
}

// stopVMUnderTest stops the VM via the KubeVirt Stop subresource and waits until the VMI is gone.
// Required before VirtualMachineRestore (v1alpha1 has no StopTarget policy).
func (e *execution) stopVMUnderTest(ctx context.Context) error {
	if e.vmUnderTest == nil {
		return nil
	}
	vmName := e.vmUnderTest.Name
	log.Printf("Stopping VM %q", vmName)

	e.vmStopRequested = true
	if err := e.client.StopVirtualMachine(ctx, e.namespace, vmName, &kvcorev1.StopOptions{}); err != nil {
		return fmt.Errorf("failed to stop VM %q: %w", vmName, err)
	}

	log.Printf("Waiting for VMI %q to disappear", vmName)
	if err := wait.PollImmediateWithContext(ctx, pollInterval, e.checkupConfig.VMITimeout, func(ctx context.Context) (bool, error) {
		_, err := e.client.GetVirtualMachineInstance(ctx, e.namespace, vmName)
		if err != nil {
			if k8serrors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		}
		return false, nil
	}); err != nil {
		return fmt.Errorf("failed waiting for VMI %q to stop: %w", vmName, err)
	}

	log.Printf("VM %q stopped", vmName)
	return nil
}

func (e *execution) stopVMUnderTestIfRunning(ctx context.Context) error {
	skipTeardown := e.checkupConfig.SkipTeardown
	if e.vmUnderTest == nil || e.vmStopRequested ||
		skipTeardown == config.SkipTeardownOnFailure || skipTeardown == config.SkipTeardownAlways {
		return nil
	}

	return ignoreNotFound(e.stopVMUnderTest(ctx))
}

func (e *execution) checkVMRestore(ctx context.Context) (status.RestoreResult, error) {
	log.Print("checkVMRestore")

	if outcome := e.vmCheckSkipped(vmRestoreCheck); outcome != nil {
		return status.RestoreResult{Outcome: *outcome}, nil
	}
	if !e.vmSnapshotReady {
		return status.RestoreResult{Outcome: *skipped(status.ReasonNoVMSnapshot, MessageSkipNoSnapshot)}, nil
	}

	result := status.RestoreResult{Name: e.restoreName()}
	if err := e.stopVMUnderTest(ctx); err != nil {
		err = fmt.Errorf("failed to stop VM before restore: %w", err)
		result.Outcome = status.APIError(err)
		return result, err
	}

	vmRestore := &snapshotv1alpha1.VirtualMachineRestore{
		ObjectMeta: metav1.ObjectMeta{
			Name: result.Name,
		},
		Spec: snapshotv1alpha1.VirtualMachineRestoreSpec{
			Target: corev1.TypedLocalObjectReference{
				APIGroup: new("kubevirt.io"),
				Kind:     "VirtualMachine",
				Name:     e.vmUnderTest.Name,
			},
			VirtualMachineSnapshotName: e.snapshotName(),
		},
	}

	log.Printf("Creating VMRestore %q at %s", result.Name, time.Now().Format(time.RFC3339))
	if _, err := e.client.CreateVirtualMachineRestore(ctx, e.namespace, vmRestore); err != nil {
		err = fmt.Errorf("failed to create VMRestore: %w", err)
		result.Outcome = status.APIError(err)
		return result, err
	}
	log.Printf("VMRestore %q created", result.Name)

	elapsed, waitErr := e.waitForVMRestoreComplete(ctx)
	if waitErr != nil {
		result.Outcome = failed(waitErr.Error())
		return result, nil
	}
	result.CompleteDurationMs = milliseconds(elapsed)

	restore, err := e.client.GetVirtualMachineRestore(ctx, e.namespace, result.Name)
	if err != nil {
		err = fmt.Errorf("failed to get VMRestore %q: %w", result.Name, err)
		result.Outcome = status.APIError(err)
		return result, err
	}
	addRestoreData(&result, restore)
	if problem := e.validateVMRestore(restore); problem != "" {
		result.Outcome = failed(problem)
		return result, nil
	}

	result.Outcome = passed(fmt.Sprintf("VMRestore for VM %q succeeded", e.vmUnderTest.Name))
	return result, nil
}

func addRestoreData(result *status.RestoreResult, restore *snapshotv1alpha1.VirtualMachineRestore) {
	if restore.Status == nil {
		return
	}
	result.Complete, result.RestoreTime = restore.Status.Complete, restore.Status.RestoreTime
	for i := range restore.Status.Restores {
		result.RestoredVolumes = append(result.RestoredVolumes, restore.Status.Restores[i].VolumeName)
	}
}

func (e *execution) waitForVMRestoreComplete(ctx context.Context) (time.Duration, error) {
	waitStart := time.Now()
	log.Printf("Waiting for VMRestore %q complete (started at %s)", e.restoreName(), waitStart.Format(time.RFC3339))
	err := wait.PollImmediateWithContext(ctx, pollInterval, e.checkupConfig.VMITimeout, func(ctx context.Context) (bool, error) {
		restore, err := e.client.GetVirtualMachineRestore(ctx, e.namespace, e.restoreName())
		if err != nil {
			return false, ignoreNotFound(err)
		}
		return restore.Status != nil && restore.Status.Complete != nil && *restore.Status.Complete, nil
	})
	elapsed := time.Since(waitStart).Round(time.Millisecond)
	if err != nil {
		return elapsed, fmt.Errorf("failed waiting for VMRestore %q after %s: %w", e.restoreName(), elapsed, err)
	}
	log.Printf("VMRestore %q complete after %s", e.restoreName(), elapsed)
	return elapsed, nil
}

func (e *execution) validateVMRestore(restore *snapshotv1alpha1.VirtualMachineRestore) string {
	if restore.Status == nil {
		return fmt.Sprintf("VMRestore %q has no status", e.restoreName())
	}
	if restore.Status.Complete == nil || !*restore.Status.Complete {
		return fmt.Sprintf("VMRestore %q is not complete", e.restoreName())
	}
	if len(restore.Status.Restores) == 0 {
		return fmt.Sprintf("VMRestore %q has no volume restores", e.restoreName())
	}

	expectedVolumes := sets.New[string]()
	for _, vol := range e.vmUnderTest.Spec.Template.Spec.Volumes {
		expectedVolumes.Insert(vol.Name)
	}
	restoredVolumes := sets.New[string]()
	for _, vr := range restore.Status.Restores {
		restoredVolumes.Insert(vr.VolumeName)
	}
	if !restoredVolumes.IsSuperset(expectedVolumes) {
		return fmt.Sprintf("VMRestore %q restored volumes %v do not contain all expected %v",
			e.restoreName(), sets.List(restoredVolumes), sets.List(expectedVolumes))
	}
	return ""
}

func (e *execution) snapshotName() string {
	return fmt.Sprintf("snapshot-%s", e.vmUnderTest.Name)
}

func (e *execution) restoreName() string {
	return fmt.Sprintf("restore-%s", e.vmUnderTest.Name)
}

// FIXME: use slices.contains instead
func contains(s []string, str string) bool {
	for _, v := range s {
		if v == str {
			return true
		}
	}

	return false
}

func ignoreNotFound(err error) error {
	if k8serrors.IsNotFound(err) {
		return nil
	}
	return err
}
