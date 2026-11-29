# Written by accrete for the installer image rhel-9-web (recipe 9b8059b1f2f5).
text
cdrom
lang en_US.UTF-8
keyboard us
timezone Europe/Rome --utc
network --bootproto=dhcp --device=link --activate
rootpw --lock
selinux --enforcing
firewall --enabled --service=ssh
skipx
firstboot --disable
ignoredisk --only-use=vda
zerombr
clearpart --all --initlabel --drives=vda
autopart
bootloader --boot-drive=vda
services --enabled=qemu-guest-agent,sshd
user --name=ops
sshkey --username=ops "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample ops@lab"

%packages
@^minimal-environment
qemu-guest-agent
nginx
@container-tools
%end

%post --erroronfail
set -eu
echo 'ops ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/90-accrete-ops
chmod 0440 /etc/sudoers.d/90-accrete-ops
mkdir -p "$(dirname '/etc/motd')"
base64 -d > '/etc/motd' <<'ACCRETE_FILE'
QnVpbHQgYnkgYWNjcmV0ZQo=
ACCRETE_FILE
chmod 0644 '/etc/motd'
restorecon '/etc/motd' 2>/dev/null || true
restorecon -R /etc/sudoers.d 2>/dev/null || true
%end

reboot
