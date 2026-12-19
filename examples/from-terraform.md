# From Terraform to accrete

Three steps, each safe to stop after. accrete reads Terraform's state and
never edits it.

## 1. Check the state against reality

```sh
terraform show -json > tf.json      # or point at terraform.tfstate
accrete verify --terraform-state tf.json --provider libvirt --endpoint qemu:///system
# Proxmox: --provider proxmox --endpoint https://pve.lan:8006 --token-env ACCRETE_PROXMOX_TOKEN
```

```
  differs  libvirt_domain.app  (cbb398d7-…)
             cores: the state records 2, the provider reports 1
  matches  libvirt_domain.db   (6583032d-…)
not in the Terraform state:
  vm       web-1  (b9f4c368-…)
```

Each resource is `matches`, `differs` (with what), `unknown` or gone, and
every VM the state does not record is listed. Mapped types:
`libvirt_domain` (dmacvicar/libvirt) and `proxmox_virtual_environment_vm`,
`proxmox_sdn_vnet` (bpg/proxmox). Power is compared only with
`--terraform-power`.

## 2. Keep both tools off each other's machines

Pass the state to `plan`, `apply` and `destroy`:

```sh
accrete apply -f env.yaml --terraform-state tf.json
```

A line that would act on a machine Terraform records, or create one with the
same name, is an error. Each machine has one owner.

## 3. Hand machines over

```sh
accrete import --from-terraform tf.json --provider libvirt --endpoint qemu:///system \
  --name from-tf --template default/debian-12-genericcloud-amd64.qcow2
```

adopts the VMs the state records (`--select` narrows by name or Terraform
address) and writes `terraform-handover.tf`:

```hcl
removed {
  from = libvirt_domain.db
  lifecycle {
    destroy = false
  }
}
```

Remove those resources from your Terraform configuration, put the file
beside it, and `terraform plan` must say each "will no longer be managed by
Terraform" with nothing to destroy. Then `terraform apply`. Until then, run
neither tool's apply on them.

Going back is the same in reverse: `accrete export --terraform -f env.yaml`
writes `import` blocks, and `accrete export --retire --terraform-state …`
drops accrete's records once Terraform has them.
