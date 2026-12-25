# Disk layout "data-disk", written by accrete. Guest devices: sda, sdb.
# The installer's answer file (kickstart, preseed or autoinstall) partitions these disks.
# Paste inside resource "vsphere_virtual_machine" (hashicorp/vsphere).
  firmware  = "efi"
  scsi_type = "pvscsi"

  # os (sda)
  disk {
    label            = "disk0"
    size             = 30
    unit_number      = 0
    thin_provisioned = true
  }

  # data (sdb)
  disk {
    label            = "disk1"
    size             = 100
    unit_number      = 1
    thin_provisioned = true
  }
