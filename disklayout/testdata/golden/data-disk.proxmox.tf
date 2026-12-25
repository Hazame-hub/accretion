# Disk layout "data-disk", written by accrete. Guest devices: sda, sdb.
# The installer's answer file (kickstart, preseed or autoinstall) partitions these disks.
# Paste inside resource "proxmox_virtual_environment_vm" (bpg/proxmox).
  bios          = "ovmf"
  scsi_hardware = "virtio-scsi-single"

  efi_disk {
    datastore_id = var.datastore_id
    type         = "4m"
  }

  # os (sda)
  disk {
    datastore_id = var.datastore_id
    interface    = "scsi0"
    size         = 30
    discard      = "on"
    iothread     = true
  }

  # data (sdb)
  disk {
    datastore_id = var.datastore_id
    interface    = "scsi1"
    size         = 100
    discard      = "on"
    iothread     = true
  }
