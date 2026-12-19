# Bring VMs that already run under accrete

`accrete init --from-cluster` reads the provider (reads only), writes a
manifest and a state for the VMs it finds, and plans them. They plan as
unchanged: nothing is rebuilt. From then on they are drift-checked, resized,
powered and destroyed like machines accrete built.

## libvirt

```sh
mkdir lab && cd lab
accrete init --from-cluster --provider libvirt --endpoint qemu:///system \
  --name lab --select '^(web|db)-'
```

- A linked clone (a qcow2 overlay) names its image, so `template` is filled in
  and `linked_clone: true` is set.
- A full copy keeps no link to its image. Its `template` becomes a variable
  (`template_<resource>`) that you fill in, or pass
  `--template default/debian-12-genericcloud-amd64.qcow2`. It only matters
  if the machine is ever rebuilt.

## Proxmox

```sh
export ACCRETE_PROXMOX_TOKEN='accrete@pve!init=…'
accrete init --from-cluster --provider proxmox --endpoint https://pve.lan:8006 \
  --token-env ACCRETE_PROXMOX_TOKEN --verify-tls=false --name lab --template 9000
```

## What it writes

Machines named alike with the same size (`web-1`, `web-2`, `web-3`) become one
resource with `count: 3`; the others are resources of their own. A stopped
VM is declared `power: "off"`. A VM that carries no usable UUID, or whose
name the blueprint cannot take, is left out with the reason printed. init
never overwrites a file.

Then work as usual:

```sh
accrete plan -f env.yaml
```

To leave out VMs another tool owns, pass that tool's Terraform state with
`--terraform-state`; to take them over from it, see
[from-terraform.md](from-terraform.md).
