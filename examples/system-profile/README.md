# One system profile, every installer

[base-hardened.yaml](base-hardened.yaml) is a `SystemProfile`: what an
installed machine is set up with besides its disks (a `DiskLayout`) and its
network. Write it once, then render it for the way the machine is installed:

```sh
accrete profile check  -f base-hardened.yaml
accrete profile render -f base-hardened.yaml --target kickstart   > ks.cfg      # RHEL, Rocky, Alma
accrete profile render -f base-hardened.yaml --target preseed     -o debian/    # preseed.cfg + accrete-post.sh
accrete profile render -f base-hardened.yaml --target autoinstall -o ubuntu/    # user-data, meta-data, accrete-post.sh
accrete profile render -f base-hardened.yaml --target cloud-init  --family ubuntu > user-data
accrete profile render -f base-hardened.yaml --target terraform   --family redhat > base.tf
```

The cloud-init user-data works for a cloud image on Proxmox, KVM (libvirt)
and vSphere; the Terraform file wraps it in a `cloudinit_config` and shows,
in comments, where each provider takes it. `--json` prints the whole render,
with every file the profile writes on the machine in clear (the installers
carry them base64-encoded).

What is written where:

| Setting | RHEL kickstart | Debian / Ubuntu installer | cloud-init |
| --- | --- | --- | --- |
| locale, keyboard, timezone | `lang`, `keyboard`, `timezone` | preseed / autoinstall keys | `locale`, `keyboard`, `timezone` |
| packages | `%packages` (groups allowed) | `pkgsel/include`, `packages:` | `packages` |
| users, keys, sudo | `user`, `sshkey`, sudoers | post-install script | `users` |
| groups, memberships, services | `%post` | post-install script | `runcmd` (units started) |
| SSH, sysctl, hardening files | `%post` | post-install script | `write_files` |

Each hardening control names one thing: `kernel` (sysctls),
`no_core_dumps`, `automatic_security_updates` (dnf-automatic or
unattended-upgrades), `audit` (auditd), `unused_filesystems`,
`mandatory_access_control` (SELinux enforcing, or AppArmor). Firewall rules
are not part of a profile: the SSH port it opens on RHEL is the only
exception, so a machine on another port stays reachable.
