#!/bin/sh
# Written by accrete from the disk layout: the disks after the first, which
# the Debian installer does not partition. Run once, as root, in the installed system.
set -eu
export DM_DISABLE_UDEV=1
waitdev() { i=0; while [ ! -b "$1" ]; do n=/sys/class/block/${1##*/}/dev; [ -r "$n" ] && mknod "$1" b $(tr : ' ' < "$n") 2>/dev/null && break; i=$((i+1)); [ $i -gt 30 ] && { echo "accrete: $1 did not appear" >&2; exit 1; }; sleep 1; done; }
addfstab() { u=$(blkid -p -s UUID -o value "$1"); echo "UUID=$u $2 $3 $4 0 $5" >> /etc/fstab; }
# disk data
waitdev /dev/sdb
wipefs -a /dev/sdb
sfdisk --wipe always --label gpt /dev/sdb <<'ACCRETE_PARTITIONS'
size=+, type=V
ACCRETE_PARTITIONS
partx -u /dev/sdb 2>/dev/null || true
waitdev /dev/sdb1
pvcreate -ff -y /dev/sdb1
# volume group vg_data
vgcreate vg_data /dev/sdb1
lvcreate -y -n data -l 100%FREE vg_data
mkfs.xfs -f /dev/vg_data/data
mkdir -p '/data'
addfstab /dev/vg_data/data '/data' xfs defaults 2
