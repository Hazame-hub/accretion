# Disk layout "lvm-cis", written by accrete. Guest devices: sda.
# The installer's answer file (kickstart, preseed or autoinstall) partitions these disks.
# Paste inside resource "proxmox_virtual_environment_vm" (bpg/proxmox).
  bios          = "seabios"
  scsi_hardware = "virtio-scsi-single"

  # os (sda)
  disk {
    datastore_id = var.datastore_id
    interface    = "scsi0"
    size         = 40
    discard      = "on"
    iothread     = true
  }
