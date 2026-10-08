# Troubleshooting and Recommendations

When the checkup finishes, look at the [results ConfigMap](../README.md#checkup-results-retrieval). If `status.succeeded` is `false`, find the message from `status.failureReason` in the table below.

Some rows mention a result field, such as `goldenImagesNotUpToDate`. You can find it in the same ConfigMap as `status.result.goldenImagesNotUpToDate`.

## Failures

| Failure | What to do |
|---|---|
| `No default storage class found` | Annotate one StorageClass with `storageclass.kubernetes.io/is-default-class: "true"`. To set a default only for VMs, use `storageclass.kubevirt.io/is-default-virt-class: "true"`. |
| `Multiple default storage classes found` | Keep each default annotation on one StorageClass only. One regular default and one VM default are fine together. |
| `PVC binding check failed` | A 10Mi test PVC was not bound within a minute. Check that the CSI driver is running, and look at the events in the namespace. |
| `Some StorageProfiles have empty ClaimPropertySets` | CDI does not know which access and volume modes to use. Set `spec.claimPropertySets` in the StorageProfiles listed in `storageProfilesWithEmptyClaimPropertySets`. |
| `Golden images are not up to date` | Check the conditions of the DataImportCrons listed in `goldenImagesNotUpToDate` and of their DataSources. The import may still be running, or the image registry cannot be reached. |
| `Golden image DataSource has no PVC or Snapshot source configured` | Check the DataSources of the DataImportCrons listed in `goldenImagesNoDataSource`. Their `spec.source` must point to a PVC or a VolumeSnapshot. |
| `VMs are using an EFS StorageClass where uid/gid are not set` | Recreate the StorageClass with `uid` and `gid`, as its parameters cannot be edited. Existing disks keep the old settings, so also move the disks of the VMs listed in `vmsWithUnsetEfsStorageClass`. |
| `failed waiting for VMI … successfully booted` | The guest agent did not connect within `vmiTimeout`. Check the VM's DataVolume, VMI and virt-launcher Pod. If the storage is just slow, increase `spec.param.vmiTimeout` and `spec.timeout`. |
| `DV clone fallback reason` | CDI copied the whole disk instead of using a fast clone, and the message says why. Check that the provisioner has a VolumeSnapshotClass, and that the golden image and the VM disk use the same provisioner and volume mode. |
| `failed waiting for VMI … hotplug volume ready` or `removed` | Check that the KubeVirt feature gate `DeclarativeHotplugVolumes` is on and `HotplugVolumes` is off. Then check the `hotplug-volume` DataVolume. |
| `failed waiting for VMI … migration completed` | Look at the events in the namespace for the reason. Check that another node has room for the test VM (2Gi memory). |
| `VMSnapshot` failures | Check that the provisioner has a VolumeSnapshotClass. Then check the status of the VirtualMachineSnapshot and its VolumeSnapshots. |
| `VMRestore` failures | Check if `vmSnapshot` lists excluded volumes. That usually means their provisioner has no VolumeSnapshotClass. Otherwise, check the status of the VirtualMachineRestore. |
| `Concurrent VM boot check failed` | Run again with a lower `numOfVMs`. If it passes, the cluster or the storage cannot handle the load. These VMs are deleted right after the check, so look at the events in the namespace. |

The checkup needs exactly one CDI in the cluster. Otherwise it stops with `no CDI deployed in cluster` or `expecting single CDI instance in cluster`.

Invalid parameters are reported only in the Pod logs. `numOfVMs` must be 1-100 and `numOfDataVolumes` 0-10.

## Recommendations

These do not fail the checkup:

- `vmsWithNonVirtRbdStorageClass`: these VMs use a regular Ceph RBD StorageClass, but the cluster has one made for VMs, usually named `*-ceph-rbd-virtualization`. Move their disks to it. Windows VMs can be slow on the regular one.
- `storageProfileMissingVolumeSnapshotClass`: these StorageProfiles have no matching VolumeSnapshotClass, so cloning is slow and VM snapshots leave out their disks. Create one for their provisioner.

## Skipped checks

A result that starts with `Skipped` is not a failure, and the message says why. `Skipped - no VMI` means the test VM was not created, because there is no StorageClass to use or no golden image.

`vmLiveMigration` can also show KubeVirt's reason why the test VM cannot be migrated. This is not a failure either.

## Running the checkup again

The test VM is deleted at the end, even after a failure. To keep it, set `spec.param.skipTeardown: onfailure`.

Delete the old Job and ConfigMap before each run. A used ConfigMap fails with `configMap is already in use`.
