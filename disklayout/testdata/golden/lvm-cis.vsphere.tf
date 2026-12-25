# Disk layout "lvm-cis", written by accrete. Guest devices: sda.
# The installer's answer file (kickstart, preseed or autoinstall) partitions these disks.
# Paste inside resource "vsphere_virtual_machine" (hashicorp/vsphere).
  firmware  = "bios"
  scsi_type = "pvscsi"

  # os (sda)
  disk {
    label            = "disk0"
    size             = 40
    unit_number      = 0
    thin_provisioned = true
  }
