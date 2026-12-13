# kubevirt-storage-checkup

This checkup performs storage checks, validating storage is working correctly for virtual machines. The checkup is using the Kiagnose engine.

## What It Checks

The checks run in this order:

1. Kubernetes checks: there is a default storage class, and each checked storage class exists and has a CSIDriver.
2. KubeVirt checks of the cluster: StorageProfiles, golden images and existing VMs.
3. KubeVirt checks of each storage class: PVC binding, VM boot from a golden image, clone type, volume hotplug, live migration, snapshot, restore and concurrent VM boot.

By default, only the default storage class is checked. See [Multiple Storage Classes](#multiple-storage-classes) to check more.

If a storage class fails the Kubernetes checks, its KubeVirt checks do not run. If KubeVirt is not installed, only the Kubernetes checks run. KubeVirt without CDI is reported as a failure. Checks that need the VM are skipped if there is no golden image or if the VM does not boot.

## Permissions

The [following](manifests/storage_checkup_permissions.yaml) ServiceAccount, Role and RoleBinding should be applied on the test namespace.

The Role grants `create`/`delete`/`get`/`patch` on VirtualMachines. `get` and `patch` are used for declarative volume hotplug.

It also grants `get` on DataVolumes, used when a golden image is copied to another storage class. When upgrading, apply the manifest again.

```bash
kubectl apply -n <target-namespace> -f manifests/storage_checkup_permissions.yaml
```

Cluster admin should create the following cluster-reader permissions for dedicated `storage-checkup-sa` ServiceAccount and namespace:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: kubevirt-storage-checkup-clustereader
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: cluster-reader
subjects:
- kind: ServiceAccount
  name: storage-checkup-sa
  namespace: <target-namespace>
```

## Non-OpenShift / Vanilla Kubernetes

If you are running this checkup on vanilla Kubernetes (kubeadm, kOps, etc.) rather than OpenShift, additional setup is required for RBAC, KubeVirt feature gates, networking, and golden images. See [docs/vanilla-k8s-guide.md](docs/vanilla-k8s-guide.md) for the full guide.

## Configuration

|Key|Description|Is Mandatory|Remarks|
|---------------------------------------------|-------------------------------------------------------------------------------------------------------------------|--------------|-------------------------------------------------------------------------------------|
|spec.timeout|How much time before the checkup will try to close itself|False|Default is 10m|
|spec.param.storageClass|Optional storage class to be used instead of the default one|False||
|spec.param.storageClasses|Optional comma-separated list of storage classes to check in one run|False|If `storageClass` is also set, it is checked first. See [Multiple Storage Classes](#multiple-storage-classes)|
|spec.param.vmiTimeout|Optional timeout for VMI operations|False|Default is 3m|
|spec.param.numOfVMs|Optional number of concurrent VMs to boot|False|Default is 10|
|spec.param.numOfDataVolumes|Optional number of additional data volumes to attach to the VM|False|Default is 0, max is 10|
|spec.param.skipTeardown|Controls whether the teardown steps should be skipped after checkup completion|False|Available modes: `always`, `onfailure`, `never`. Default is `never`|
|spec.param.skipChecks|Comma-separated list of checks to skip|False|Available checks: `vmHotplugVolume`, `vmLiveMigration`, `vmSnapshot`, `vmRestore`, `concurrentVMBoot`. Default is to run all checks|


### Running the Checkup

In order to execute the checkup, the [following](manifests/storage_checkup.yaml) ConfigMap and Job should be applied on the test namespace. The parameters above are set in the `data` of the ConfigMap.

You can create the ConfigMap and Job with:
```bash
export CHECKUP_NAMESPACE=<target-namespace>

envsubst < manifests/storage_checkup.yaml|kubectl apply -f -
```

follow the checkup log with:
```bash
kubectl logs -f job/storage-checkup -n <target-namespace>
```

and cleanup them with:
```bash
envsubst < manifests/storage_checkup.yaml|kubectl delete -f -
```

The cleanup also deletes the results. It is needed before running the checkup again.

### Multiple Storage Classes

To check several storage classes in one run, list them in `storageClasses`:

```yaml
spec.timeout: 30m
spec.param.storageClasses: "sc-a,sc-b"
```

They are checked one after the other, and if one fails the others are still checked. `spec.timeout` is for the whole run, so raise it when checking several storage classes. The ones that were not reached in time are `notRun`.

If the golden image is on another storage class, it is first copied to the checked one. The copy is reported as `goldenImageCopy` in the JSON report.

### SkipTeardown Modes

The `skipTeardown` field provides more flexibility for debugging by allowing control over when teardown steps are skipped. The available modes are:

- **`always`/`true`**: Skips the teardown process in all cases. This is useful when you want to keep resources for further inspection.
- **`onfailure`**: Skips teardown only if a failure occurs. This is particularly helpful when debugging issues after a failure.
- **`never`/`false`**: Always performs the teardown steps, ensuring that all resources are cleaned up after the checkup run. This is the default behavior.

### SkipChecks

For debugging purposes, the `skipChecks` field skips checks, for example when the feature they exercise is not enabled. It takes the names of the checks as they appear under `status.result`:

```yaml
spec.param.skipChecks: "vmSnapshot,vmRestore"
```

A skipped check reports `Skipped - listed in spec.param.skipChecks` and is not counted as a failure. Skipping `vmSnapshot` also skips `vmRestore`, which needs the snapshot. The other checks cannot be skipped, as later checks build on them.

## Checkup Results Retrieval

After the checkup Job had completed, the results are made available at the user-supplied ConfigMap object:

```bash
kubectl get configmap storage-checkup-config -n <target-namespace> -o yaml
```

If a check fails, the Job fails too and the reason is in `status.failureReason`.

|Key|Description|Remarks|
|--------------------------------------------------|-------------------------------------------------------------------|----------|
|status.succeeded|Has the checkup succeeded||
|status.failureReason|Failure reason in case of a failure|If several storage classes were checked, it shows which one failed, like `[sc-b]`|
|status.startTimestamp|Checkup start timestamp|RFC 3339|
|status.completionTimestamp|Checkup completion timestamp|RFC 3339|
|status.result.cnvVersion|OpenShift Virtualization version||
|status.result.ocpVersion|OpenShift Container Platform cluster version||
|status.result.defaultStorageClass|Name of the default storage class, or the problem with it||
|status.result.storageProfilesWithEmptyClaimPropertySets|StorageProfiles with empty claimPropertySets (unknown provisioners)||
|status.result.storageProfilesWithSpecClaimPropertySets|StorageProfiles with spec-overridden claimPropertySets||
|status.result.storageProfilesWithSmartClone|StorageProfiles with smart clone support (CSI/snapshot)||
|status.result.storageProfilesWithRWX|StorageProfiles with ReadWriteMany access mode||
|status.result.storageProfileMissingVolumeSnapshotClass|StorageProfiles using snapshot-based clone but missing VolumeSnapshotClass||
|status.result.goldenImagesNotUpToDate|Golden images whose DataImportCron is not up to date or DataSource is not ready||
|status.result.goldenImagesNoDataSource|Golden images whose DataSource has no PVC or VolumeSnapshot||
|status.result.vmsWithNonVirtRbdStorageClass|VMs using the plain RBD storageclass when the virtualization storageclass exists||
|status.result.vmsWithUnsetEfsStorageClass|VMs using an EFS storageclass where the gid and uid are not set in the storageclass||
|status.result.selectedStorageClass|Storage class that the keys below are for|The first one, if several were checked|
|status.result.k8s.status|Status of the Kubernetes checks|`passed`, `warning`, `failed` or `notRun`|
|status.result.k8s.provisioner|Provisioner of the storage class||
|status.result.k8s.storageClassDiscovery|Whether the storage class was found||
|status.result.k8s.csiDriverDiscovery|Whether a CSIDriver was found for the provisioner||
|status.result.kubevirt.status|Status of the KubeVirt checks|`passed`, `warning`, `failed` or `notRun`|
|status.result.kubevirt.message|Why the KubeVirt checks did not run||
|status.result.pvcBound|PVC of 10Mi created and bound by the provisioner||
|status.result.vmBootFromGoldenImage|VM created and started from a golden image||
|status.result.vmVolumeClone|VM volume clone type used (efficient or host-assisted) and fallback reason||
|status.result.vmLiveMigration|VM live-migration||
|status.result.vmHotplugVolume|VM volume hotplug and unplug||
|status.result.vmSnapshot|VM snapshot creation and validation|Details are in the JSON report|
|status.result.vmRestore|VM restore from snapshot|Details are in the JSON report|
|status.result.concurrentVMBoot|Concurrent VM boot from a golden image||
|status.result.report|Results of all the storage classes, in JSON|See [JSON Report](#json-report)|

### JSON Report

When several storage classes are checked, the keys above show only the first one. The results of all of them are in JSON, under `status.result.report`. To get the JSON:

```bash
kubectl get configmap storage-checkup-config -n <target-namespace> -o jsonpath='{.data.status\.result\.report}' | jq .
```

For example, if `sc-a` passed and `sc-b` failed:

```json
{
  "version": "v1",
  "summary": {"status": "failed", "passedStorageClasses": ["sc-a"], "failedStorageClasses": ["sc-b"]},
  "cluster": {"defaultStorageClass": {"status": "passed", "message": "sc-a"}},
  "storageClasses": {
    "sc-a": {"status": "passed", "k8s": {"status": "passed"}, "kubevirt": {"status": "passed"}},
    "sc-b": {"status": "failed", "k8s": {"status": "passed"}, "kubevirt": {"status": "failed"}}
  }
}
```

The example is shortened. The full report also lists every check, under `cluster.checks` and, for each storage class, under `k8s.checks` and `kubevirt.checks`. Each check has a `status`: `passed`, `warning`, `failed`, `skipped` or `notRun`. Its `message` and `reason` explain it.
