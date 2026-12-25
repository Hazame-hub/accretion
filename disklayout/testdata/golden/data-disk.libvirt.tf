# Disk layout "data-disk", written by accrete. Guest devices: vda, vdb.
# The installer's answer file (kickstart, preseed or autoinstall) partitions these disks.
# For the dmacvicar/libvirt provider, 0.7 and 0.8 schema.

resource "libvirt_volume" "data_disk_os" {
  name   = "data-disk-os.qcow2"
  pool   = var.pool
  format = "qcow2"
  size   = 32212254720 # 30 GiB
}

resource "libvirt_volume" "data_disk_data" {
  name   = "data-disk-data.qcow2"
  pool   = var.pool
  format = "qcow2"
  size   = 107374182400 # 100 GiB
}

# Paste inside resource "libvirt_domain".
  firmware = var.ovmf_code # /usr/share/OVMF/OVMF_CODE.fd on most hosts

  # os (vda)
  disk {
    volume_id = libvirt_volume.data_disk_os.id
  }

  # data (vdb)
  disk {
    volume_id = libvirt_volume.data_disk_data.id
  }
