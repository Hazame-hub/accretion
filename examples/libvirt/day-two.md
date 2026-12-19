# Day two on libvirt: resize, power, rebuild, remove

Start from [two-vms.yaml](two-vms.yaml), applied once. Each step is: edit the
manifest, `accrete plan` to see what would happen, `accrete apply` to do it.

```sh
accrete apply -f two-vms.yaml          # web-1 and web-2 exist and run
accrete plan  -f two-vms.yaml --detailed-exitcode   # 0: nothing to do
```

## Grow a machine

Change `cores: 2` to `cores: 4` and `disk_gb: 10` to `disk_gb: 20`:

```
change   web/0  ...
           cores: 2 -> 4
           disk_gb: 10 -> 20
           apply: reconfigure (reconfigure-libvirt-vm)
```

`apply` sets the vCPUs, grows the disk live and restarts the machine. A disk
is only ever grown: `disk_gb: 5` plans as blocked.

## Catch a change made by hand

```sh
virsh setmaxmem web-1 4G --config
accrete plan -f two-vms.yaml
#   change  web/0  changed outside ...: memory_mb was set to 4096 and takes
#                  effect at the machine's next restart, the manifest declares 1024
```

`apply` puts it back. `--detailed-exitcode` exits 2 on drift, for a cron job
or a CI check.

## Power a machine off

Add `power: "off"` under the resource. `apply` shuts the machines down over
ACPI (forced off after two minutes). Remove the line and they start again.

## Rebuild one machine

```sh
accrete apply -f two-vms.yaml --replace web/1
```

deletes web-2 (only if it still carries the UUID it was built with) and builds
it again from the manifest, under a new identity.

## Remove one, then all

Change `count: 2` to `count: 1`: `apply` removes web-2 with its disk and
seed. `accrete destroy -f two-vms.yaml` removes every machine the state
records. Neither touches a domain accrete did not build or adopt.
