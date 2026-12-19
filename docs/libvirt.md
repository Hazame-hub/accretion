# The libvirt provider

`type: libvirt` builds and manages KVM/QEMU machines on a libvirt host. It is
Accretion's second provider, after Proxmox VE, and exists to show the engine
is not tied to one hypervisor: the planner, manifest, state and apply loop
are the same code for both.

## Connecting

```yaml
spec:
  provider:
    type: libvirt
    endpoint: qemu:///system                  # this machine
    # endpoint: qemu+ssh://ops@kvm-01/system  # another host, over SSH
```

- accrete drives libvirt through `virsh`, so it speaks every URI `virsh -c`
  does. Install `libvirt-clients` (Debian, Ubuntu) or `libvirt-client`
  (Fedora, RHEL) where accrete runs.
- There is no token. The credential is the local socket's permissions, or
  your SSH key for `qemu+ssh://` (the SSH user must be in the host's
  `libvirt` group). A manifest that sets `token_env` or `token_file` for a
  libvirt endpoint is refused, and so is a password in the URI.
- `qemu+tcp://` and `qemu+tls://` are not accepted yet.

Check the connection with `virsh -c <endpoint> list --all` first: when that
works, accrete works.

## What a machine is

`blueprint: provision-libvirt-vm`

| Input | Default | Meaning |
| --- | --- | --- |
| `template` | required | A cloud image in a storage pool, `POOL/VOLUME`. Never changed. |
| `hostname` | required | The domain's name and the guest's hostname. |
| `cores` | 2 | vCPUs. Changed in place. |
| `memory_mb` | 2048 | Memory in MiB. Changed in place. |
| `disk_gb` | 0 | Grows the boot disk to at least this; 0 keeps the image's size. Grown in place, never shrunk. |
| `storage_pool` | the image's pool | Where the boot disk is made. |
| `seed_pool` | the disk pool | Where the cloud-init seed ISO is kept. |
| `linked_clone` | false | Back the disk with the image (qcow2 overlay) instead of copying it. Fast, but the image must never change or go. |
| `cpu` | host-model under KVM | A libvirt CPU model name. |
| `net0` .. `net3` | `network=default` | `network=NAME`, `bridge=NAME` or `direct=DEV`, then optional `,model=e1000` or `,mac=52:54:00:…`. |
| `bootstrap` | none | Users, SSH keys, packages, files and commands for the first boot (the same profile as on Proxmox). |

`apply` builds each machine in four steps, recording the state after each so
an interrupted run resumes where it stopped:

1. **Disk.** The image is copied into `<hostname>-<uuid>.qcow2` (or an overlay
   is made), and grown to `disk_gb`.
2. **Define.** One request defines the domain with the minted UUID as its
   domain UUID (QEMU gives the guest this as its SMBIOS UUID) and accrete's
   owner mark in `<metadata>`. There is no moment when the machine exists
   under another identity.
3. **Seed.** A NoCloud ISO (`accrete-<uuid>.iso`) is uploaded to the pool and
   put in the domain's CD-ROM drive. Uploads go through virsh, so a remote
   host needs no shared filesystem.
4. **Start**, then **confirm**: the machine runs, carries the minted UUID and
   has the declared cores and memory.

The domain is q35, with a virtio disk and cards, a serial console
(`virsh console <name>`), the QEMU guest agent channel and a virtio RNG. No
graphics. Where the host has no KVM it falls back to plain QEMU emulation,
which works but is slow.

## Day two

- **Drift.** `plan` compares cores, memory and boot disk with the manifest. A
  change made with `virsh setmaxmem --config` on a running machine shows as
  pending until its next restart.
- **Resize.** A change to `cores`, `memory_mb` or `disk_gb` plans as
  `reconfigure`; `apply` sets it and restarts the machine (ACPI shutdown,
  forced off after two minutes). The disk grows live.
- **Power.** `power: "off"` shuts the machine down the same way; removing it
  starts the machine again.
- **Delete.** A machine the manifest drops is forced off, its disk volumes and
  seed are deleted, then its definition (with NVRAM, managed save and snapshot
  metadata). CD-ROM media, shareable or read-only disks are never deleted. A
  disk that is in no storage pool is refused rather than left behind
  silently: add its directory as a pool first.
- **Replace.** `apply --replace web/0` rebuilds one machine.

Every one of these checks the UUID at the domain first and refuses, sending
nothing, if another machine is there.

## Bringing in what already runs

```sh
accrete init --from-cluster --provider libvirt --endpoint qemu:///system --name lab [--select '^web-']
```

Writes `env.yaml` and `accrete.state.json` for the domains on the host and
plans them: they plan as unchanged. A linked clone names its image (the
volume its disk is backed by); a full copy does not, so `template` is left as
a variable unless you pass `--template POOL/VOLUME`. A domain with several
disks is declared by its boot disk only, and init says so.

From Terraform (the `dmacvicar/libvirt` provider's `libvirt_domain`):

```sh
accrete verify --terraform-state terraform.tfstate --provider libvirt --endpoint qemu:///system
accrete import --from-terraform terraform.tfstate --provider libvirt --endpoint qemu:///system
```

`verify` compares name, UUID, vCPUs, memory and cards with what libvirt
reports. `import` adopts the domains the state records and writes
`terraform-handover.tf` with `removed` blocks, so Terraform forgets them
without destroying them. accrete never edits a Terraform state. The other
way round, `accrete export --terraform` writes `import` blocks keyed by
domain UUID.

## Limits

- Cloud images only: no installer ISOs, no template builds, no PXE.
- No network creation: name an existing libvirt network or host bridge.
- No storage capacity or host memory check before a create.
- No guest addresses in `plan` yet (the guest agent channel is there for it).
- `accrete permissions` has nothing to say: an SSH key or a socket grants
  everything or nothing.

## Tests

```sh
ACCRETE_LIBVIRT_URI=qemu:///system go test ./provider/libvirt/
```

runs the same contract suites the Proxmox provider passes (reads, and
create, retry, interrupted and lost clones, refusals under the wrong
identity, delete twice) against a real libvirtd. It makes a pool
`accrete-test`, a blank template volume and a running foreign domain, and
removes them afterwards. No guest OS is needed.
