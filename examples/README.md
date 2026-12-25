# Five examples

Each one is meant to be copied and run as it is, after changing the lines its
comments point at. They go from your first machines to taking over machines
another tool built.

| # | Example | Provider | What it shows |
| --- | --- | --- | --- |
| 1 | [libvirt/two-vms.yaml](libvirt/two-vms.yaml) | libvirt | Two VMs on your own Linux machine or a KVM host, no token. |
| 2 | [two-vms.yaml](two-vms.yaml) | Proxmox | The same two VMs on a Proxmox cluster. |
| 3 | [libvirt/day-two.md](libvirt/day-two.md) | libvirt | Resize, power off, rebuild one, remove one, destroy. |
| 4 | [import-existing.md](import-existing.md) | both | Declare and adopt VMs that already run, without rebuilding them. |
| 5 | [from-terraform.md](from-terraform.md) | both | Check a Terraform state against reality, then hand its VMs over to accrete. |

More, once these work: [cloud-template.yaml](cloud-template.yaml) builds a
Proxmox template from a cloud image, [fedora-coreos.yaml](fedora-coreos.yaml)
runs any OS from a disk image, [images/](images/) builds custom ISOs, qcow2
and OCI images (`accrete build`), [network-install/](network-install/)
installs physical machines over the network, and
[system-profile/](system-profile/) writes one system profile (users, SSH,
packages, hardening) as a kickstart, a preseed, an autoinstall, a cloud-init
user-data or a Terraform cloudinit_config (`accrete profile render`).

Examples 1 and 2 differ only in `spec.provider` and the blueprint's inputs:
the plan, the state, `apply` and `destroy` are the same.
