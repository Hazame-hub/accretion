# Disk layout "lvm-cis", written by accrete. Guest devices: vda.
# The installer's answer file (kickstart, preseed or autoinstall) partitions these disks.
# For the dmacvicar/libvirt provider, 0.7 and 0.8 schema.

resource "libvirt_volume" "lvm_cis_os" {
  name   = "lvm-cis-os.qcow2"
  pool   = var.pool
  format = "qcow2"
  size   = 42949672960 # 40 GiB
}

# Paste inside resource "libvirt_domain".

  # os (vda)
  disk {
    volume_id = libvirt_volume.lvm_cis_os.id
  }
