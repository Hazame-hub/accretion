ignoredisk --only-use=sda
zerombr
clearpart --all --initlabel --disklabel=gpt --drives=sda
reqpart
part /boot --fstype=xfs --size=1024 --ondisk=sda
part pv.vg_root.1 --fstype=lvmpv --size=1 --grow --ondisk=sda
volgroup vg_root pv.vg_root.1
logvol / --vgname=vg_root --name=root --fstype=xfs --size=12288
logvol swap --vgname=vg_root --name=swap --fstype=swap --size=2048
logvol /tmp --vgname=vg_root --name=tmp --fstype=xfs --size=2048
logvol /var/log --vgname=vg_root --name=log --fstype=xfs --size=4096
logvol /home --vgname=vg_root --name=home --fstype=xfs --size=4096
logvol /var --vgname=vg_root --name=var --fstype=xfs --size=1 --grow
bootloader --boot-drive=sda
