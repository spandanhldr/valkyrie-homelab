# 06 · Disk management

[Home](../README.md) · [Previous: Operations](05-operations.md) · [Next: File manager](07-file-manager.md) · [Console](../alpine/console/README.md) · [Core services](../alpine/core/README.md)

The **Disks** page in the dashboard (`https://valkyrie.local/#disks`) does what GParted does: partition tables, partitions, filesystems, resizing, labels, checks, mounting and disk health. The [system agent](../system-agent/README.md) carries out each change with the standard Linux tools (`sfdisk`, `mkfs.*`, `resize2fs`, `ntfsresize`, `xfs_growfs`, `btrfs`, `wipefs`, `smartctl`); the page and the Backend API only ask for it.

It needs the **core** component from the same revision or newer, which installs these tools. On older servers, re-run the installer over SSH and tick the *update* line for **core** (with `--plain`: *Update its files*).

> [!CAUTION]
> Disk operations can destroy data permanently. Back up anything important first, and check the disk's model, size and name before you confirm.

## Safeguards

| Safeguard | What it means |
| --- | --- |
| Protected disks | The disk Valkyrie boots from (`/media/usb`), any disk holding `/`, `/boot` or active swap, any disk used by LVM, RAID or encryption, and read-only disks are shown with a lock. Nothing on them can be changed here. |
| Password every time | Every change asks for the administrator's Alpine password, checked by the agent. |
| Type the disk name | Anything that erases data (new partition table, wipe, delete, format, resize) also asks you to type the disk's name, for example `sdb`. A mismatch is refused. |
| Mounted means untouched | A mounted partition (or active swap) cannot be formatted, deleted, resized, checked or relabelled. A new partition table or a wipe needs every partition of the disk unmounted. |
| Safe shrinking | Shrinking always shrinks the filesystem first. If the data does not fit, the operation stops and nothing is changed. |
| Checked twice | The server re-reads the disks and re-checks every rule when you press Apply, whatever the page showed. One disk operation runs at a time. |

The page never moves partitions or copies them, and never changes alignment (always 1 MiB, right for every current disk); for that, use GParted from a live USB.

**MBR limits:** an MBR disk has at most 4 primary partitions. For more, make the fourth an **extended** partition and create **logical** partitions inside it (each needs 1 MiB before it, which the page leaves automatically). GPT has no such limits.

## Using the page

Each disk shows a map of its partitions and unallocated space (the coloured bar is the filesystem type, the shaded part the space used), and a table with filesystem, label and GPT name, size, usage, partition type, flags and mount point. On MBR disks the extended partition is listed with its logical partitions (↳) and the free space inside it. **Select** a partition or unallocated space in the map or table to see what you can do with it.

| Action | Where | Notes |
| --- | --- | --- |
| **Health** | Every disk | SMART status, temperature, hours powered on, NVMe wear, and the ATA attribute table (failing attributes in red). Many USB adapters hide SMART data. |
| **New partition table…** | Disk | GPT (recommended) or MBR (old computers; disks up to 2 TB). The dialog lists every partition that will be lost. Erases everything on the disk. |
| **Wipe…** | Disk | Erases the partition table and every filesystem signature (`wipefs`). The data blocks are not overwritten, but normal tools no longer find anything. |
| **New partition…** | Unallocated space | **Free space before**, **new size** and **free space after** in MiB (change one, the others follow), always aligned to 1 MiB. **Create as** primary, extended or logical (MBR only). **Partition type** (automatic from the filesystem, or Linux filesystem/swap/LVM/RAID/home/root, EFI System, BIOS boot, Microsoft basic data/reserved, Windows recovery, Apple, FreeBSD…), **partition name** (GPT), filesystem (or none) and filesystem label. |
| **Type and flags…** | Partition | Change the partition type and GPT name, and the flags: on GPT *Legacy BIOS bootable*, *Required*, *No block IO protocol*, and Windows' *Hidden*, *Read-only*, *No automount*; on MBR the *Bootable* (active) flag, which only one partition can have. The data is not changed. |
| **Format…** | Partition | ext4 (recommended for Linux, Docker and VMs), XFS, Btrfs, exFAT (Windows/macOS), NTFS (Windows), FAT32 (anything; max 4 GB per file), swap. Sets the matching partition type. |
| **Resize…** | Partition | Grow into the free space directly after it, or shrink. ext4, NTFS and Btrfs grow and shrink; XFS only grows; FAT32 and exFAT cannot be resized here. |
| **Delete…** | Partition | Deletes the partition and its filesystem signature. An extended partition can be deleted once its logical partitions are gone. |
| **Label…** | Partition | The filesystem label (FAT32 labels are uppercase, at most 11 characters). |
| **Check…** | Partition | Read-only check, or check and repair (`e2fsck`, `fsck.vfat`, `fsck.exfat`, `xfs_repair`, `ntfsfix`). Btrfs is checked read-only; repair it over SSH only after a backup. The command output is shown. |
| **Mount…** | Partition | Mounts at `/mnt/<folder>`. **Mount it again at every boot** adds a line to `/etc/fstab` (marked `# valkyrie-disks`) and saves it to the boot USB. NTFS uses the kernel's `ntfs3` driver. |
| **Unmount…** | Mounted partition | Fails if containers, VMs or shells still use it. **Also stop mounting it at boot** removes the line again. Only `/mnt` folders are unmounted here. |

While a change runs, the dialog lists each step; open **Command output** to see exactly what ran. If a step fails, the dialog shows why and the page shows the disk as it is now.

## Example: prepare a new SSD for Docker and VMs

1. Connect the SSD and open **Disks**. Find it by model and size; note its name (for example `sdb`).
2. If it has old partitions you do not need: unmount them, then **New partition table…** → GPT, type `sdb`, password.
3. Select the unallocated space → **New partition…** → full size, ext4, label `ssd`.
4. Select the new partition → **Mount…** → any folder name (for example `ssd`), **Mount it again at every boot** on.

Docker install and Virtual machines list every disk mounted directly under `/mnt` with ext4, XFS or Btrfs, by device, model and free space; pick it there. Disks with exFAT, NTFS or FAT, or mounted read-only, are listed as not usable with the reason. Verify on the server (with your folder name):

```sh
mount | grep ' /mnt/ssd '
grep valkyrie-disks /etc/fstab
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep etc/fstab
```

Expected: the mount line, an fstab line like `UUID=… /mnt/ssd ext4 defaults,nofail 0 2 # valkyrie-disks`, and `etc/fstab` in the boot archive. Then reboot once and check that `/mnt/ssd` is mounted again: the system agent re-creates the folder and mounts it before it restores Compose projects and starts VMs (Alpine keeps no empty folders across reboots).

## Example: grow a partition after deleting the one behind it

1. Back up both partitions' data.
2. Unmount both. Select the second → **Delete…** (type the disk name).
3. Select the first → **Resize…** → enter the larger size (the dialog shows the maximum) → type the disk name.
4. Mount it again.

## Move everything to another disk

Use this when you add a new SSD or HDD and want everything from an old data disk on it. **Move to another disk…** (top right of the Disks page) copies every file and folder, checks the copy, and points everything that used the old disk at the new one:

| What | What changes |
| --- | --- |
| Docker projects saved on the old disk | Their folder moves to `/mnt/<new>/valkyrie-stacks/`; paths to the old disk in `compose.yaml` and `.env` are changed; running ones are removed (`docker compose down`, named volumes kept) and started again from the new folder |
| Docker projects saved elsewhere (USB, another disk) that name paths on the old disk | Those paths in `compose.yaml` and `.env` are changed; running ones are recreated |
| VMs on the old disk | Folder, disk images, snapshot overlays (their base image path inside the qcow2 file too), UEFI variables, TPM state and saved snapshots move; libvirt's definition is replaced; running VMs are shut down (turned off after 2 minutes) and started again |
| VMs elsewhere using an ISO or disk image on the old disk | Their paths are changed |
| ISOs | Move with the rest of `valkyrie-vms` |
| SMB shares on the old disk | Their folder is changed; Samba is stopped during the copy and started again |
| Your other files and folders | Copied as they are (owners, permissions, links, sparse files) |

Changed files keep their previous version next to them as `<file>.before-migration`.

**Containers Valkyrie cannot change:** a container started with `docker run`, or from a project whose files do not name the path (a variable set somewhere else), keeps pointing at the old disk. The window lists each one with its paths; you tick that you will recreate it yourself, it is stopped and not started again.

### How it runs

1. **Check** (when you choose the disks; nothing changes): what moves, what uses the disk, free space (the used space of the old disk plus 1 GiB must be free on the new one), and names that already exist on the new disk. Two disks can both have Valkyrie folders: `valkyrie-stacks`, `valkyrie-vms` and `valkyrie-vms/iso` are merged as long as no project, VM or ISO has the same name on both.
2. **Stop** what uses the old disk.
3. **Copy** with `rsync -aHAXS --numeric-ids` (progress and speed shown).
4. **Check the copy**: sizes and times, or every byte with *Compare every byte* (default, slower).
5. **Switch**: change the paths, put the old data aside in `/mnt/<old>/valkyrie-old-<date>-<time>/`, define the VMs again, update the shares, `lbu commit`.
6. **Start** everything again from the new disk.

If anything fails before or during the switch, the copy is removed from the new disk, changed files are put back and everything starts again from the old disk; the history says *Cancelled, nothing changed* with the reason. If the agent restarts in the middle of the copy (an update, a power cut), the partial copy is removed when it starts again. Docker installs, VM creation, ISO uploads, disk changes, share changes, updates and reboots wait while a move runs. Do not change files on either disk meanwhile (Files page, SMB, SSH).

### Afterwards

Both disks stay mounted (at boot too). Check your apps, VMs and shares, then delete the old copy under **Disk moves → Delete old copy…** (type the folder name and your password). Until then you can still find every old file in `valkyrie-old-…`.

Check on the server:

```sh
ls /mnt/<new>/valkyrie-stacks /mnt/<new>/valkyrie-vms
ls -d /mnt/<old>/valkyrie-old-*            # the old data, until you delete it
doas virsh domblklist <vm>                 # disk paths now under /mnt/<new>
grep path /etc/valkyrie-shares/shares.json
doas grep Migration /var/log/valkyrie-agent.log | tail -40
```

## Troubleshooting

| Problem | Check |
| --- | --- |
| A disk is missing | `ls /sys/block`; USB disks need a moment after connecting; press **Refresh**. Optical drives, RAM disks and LVM/RAID devices are not listed. |
| A button is greyed out | Hover over it for the reason, usually *Unmount it first*. |
| *is not installed; re-run the core installer* | The disk tools come with core: re-run the installer over SSH and update **core**. |
| Unmount fails: *target is busy* | Stop the containers or VMs using it, close terminals in that folder. `doas fuser -vm /mnt/NAME` lists the processes. |
| New partition does not appear | Some USB adapters do not report changes: disconnect and reconnect the disk, or reboot. |
| No SMART data | Many USB enclosures hide it; virtual disks have none. Try `doas smartctl -d sat -a /dev/sdX` over SSH. |
| *Move to another disk* is greyed out or refused | The reason is shown in the window: another job running, not enough space, names already on the new disk, or *rsync is not installed* (re-run the installer with **core**). |
| A VM did not start after a move | The finished move lists it as a warning with libvirt's reason; start it on the VMs page. `doas qemu-img info -U --backing-chain /mnt/<new>/valkyrie-vms/<vm>/*.qcow2` shows the image chain. |
| Mount at boot did not happen | `doas grep 'disks:' /var/log/valkyrie-agent.log` shows the agent's attempt; check the UUID with `doas blkid`. |

Logs: `/var/log/valkyrie-agent.log`. The previous `/etc/fstab` is kept as `/etc/fstab.valkyrie-backup` after each change.

## What was tested

Every operation (GPT and MBR tables, all seven filesystems, create with partition types and names, primary/extended/logical partitions including gaps in the numbering, boot and GPT flags, delete, grow and shrink for ext4/NTFS/Btrfs, XFS grow, a shrink that does not fit, labels, checks and repairs, mount at boot, unmount, wipe) runs automatically on throw-away loop devices in the [System Agent workflow](../.github/workflows/system-agent.yml), and was tested through the dashboard on loop devices. Moving a disk is tested automatically on throw-away folders (including failures that must undo everything) and on a real diskless Alpine server in the [Alpine workflow](../.github/workflows/alpine.yml): two virtual disks, a Compose project, a running VM, a share and an ISO moved, checked, rebooted and checked again, then the old copy deleted. It was also tested through the dashboard with real libvirt VMs with snapshot overlays and a TPM. Real USB/SATA/NVMe hardware, SMART on real disks and a reboot with a kept mount still need a check on your server.
