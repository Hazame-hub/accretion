# Disk layout "simple", written by accrete. Guest devices: vda.
# The installer's answer file (kickstart, preseed or autoinstall) partitions these disks.
# For the dmacvicar/libvirt provider, 0.7 and 0.8 schema.

resource "libvirt_volume" "simple_os" {
  name   = "simple-os.qcow2"
  pool   = var.pool
  format = "qcow2"
  size   = 5368709120 # 5 GiB
}

# Paste inside resource "libvirt_domain".

  # os (vda)
  disk {
    volume_id = libvirt_volume.simple_os.id
  }
