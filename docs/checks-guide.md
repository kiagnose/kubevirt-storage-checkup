# Checks guide

What the checkup tests, and what it means when something fails. Names like `pvcBound` are the `status.result` keys in the [results ConfigMap](../README.md#checkup-results-retrieval).

`Skipped` means that the check didn't run. It is not a failure.

An empty result means that nothing was found, or that the checkup didn't get to this check.

## Cluster setup

These checks look at the whole cluster, not only at the storage class you are testing.

### Default storage class (`defaultStorageClass`)

Looks for the default storage class. If there is also a default one for VMs, that one is used.

If it fails, there is no default storage class, or there is more than one. Setting `spec.param.storageClass` doesn't fix this check.

### Storage profiles

CDI creates the disks of your VMs. For each storage class it has a StorageProfile, which says which access mode and volume mode to use.

Only the first one here fails the checkup:

- `storageProfilesWithEmptyClaimPropertySets`: CDI doesn't know which modes to use. Set `claimPropertySets` in the spec of the StorageProfile. Until then, you have to set the access mode yourself on every disk.
- `storageProfileMissingVolumeSnapshotClass`: there is no VolumeSnapshotClass, so cloning is slow and VM snapshots don't include these disks
- `storageProfilesWithSpecClaimPropertySets`: someone set the modes by hand, and CDI uses them instead of its own
- `storageProfilesWithSmartClone`: disks can be cloned fast
- `storageProfilesWithRWX`: ReadWriteMany is supported, which live migration needs

### Golden images

Golden images are ready OS disks that new VMs are cloned from. The results show the name of the DataImportCron of each image.

Both of these fail the checkup:

- `goldenImagesNotUpToDate`: the image is old, not ready or has no disk. Sometimes it is just still being imported. The conditions of the DataImportCron and its DataSource say why.
- `goldenImagesNoDataSource`: the DataSource is ready, but it doesn't point directly to a PVC or a snapshot

### VMs that are already running

- `vmsWithUnsetEfsStorageClass`: VMs on an AWS EFS storage class without `uid` or `gid`. KubeVirt can get permission errors on their disks, so this fails the checkup.
- `vmsWithNonVirtRbdStorageClass`: VMs on a regular Ceph RBD storage class, when the cluster has one made for VMs (usually `*-ceph-rbd-virtualization`). Windows VMs can be slow there, but this does not fail the checkup.

## Volume and VM tests

Here the checkup creates a small volume and real VMs, and tries what you would do with your own VMs.

If `spec.param.storageClass` is not set, the VM disk may not be on the default storage class. It uses the storage class of the golden image, if that image is a PVC.

A failure doesn't always mean that the storage is broken. The nodes may not have enough memory for the VM, or the storage may just be slow. If a VM test is only too slow, raise `spec.param.vmiTimeout`, and `spec.timeout` with it.

### Create a volume (`pvcBound`)

Creates a small volume and waits up to a minute for it to be bound. If this fails, new volumes can't be created, or it takes too long.

### Boot a VM (`vmBootFromGoldenImage`)

Creates a VM from a golden image and waits for its guest agent to connect. An image without `qemu-guest-agent` always fails here.

Hotplug, live migration, snapshot and restore all use this VM. If they fail too, start here.

### Clone a disk (`vmVolumeClone`)

Shows how the disk of the VM was cloned from the golden image. With `snapshot` or `csi-clone` the storage does it, and it is fast.

If it fails, CDI had to copy the whole disk instead. VMs still work, but take longer to create. The result says why.

### Hotplug a disk (`vmHotplugVolume`)

Adds a disk to the VM while it is running, and then removes it.

If it fails, check the KubeVirt feature gates: `DeclarativeHotplugVolumes` has to be on, and `HotplugVolumes` off.

### Live migration (`vmLiveMigration`)

Moves the running VM to another node. If it fails, VMs may have to be shut down when you drain or upgrade a node.

It is skipped on a single node cluster. It also doesn't run when KubeVirt says that the VM can't be migrated, for example because its disk is not ReadWriteMany. The result then shows the reason from KubeVirt, without the word `Skipped`. This is not a failure either.

### Snapshot (`vmSnapshot`)

Takes a snapshot of the running VM. If it fails, you can't rely on snapshots to back up VMs on this storage.

If the result shows `Excluded volumes` (even when the check passed) or `PartialSnapshot`, some disks are not in the snapshot, so the VM can't be fully restored. Check that their storage class has a VolumeSnapshotClass.

### Restore (`vmRestore`)

Stops the VM and restores it from the snapshot. If it fails, the VM can't be fully restored. The VM is not started again, so a pass doesn't prove that it boots.

### Many VMs at once (`concurrentVMBoot`)

Boots a few VMs at the same time. `spec.param.numOfVMs` sets how many.

If one VM boots fine but this fails, the storage or the cluster probably can't handle that many together. Lower the number to find how many it can handle.
