ignoredisk --only-use=sda,sdb
zerombr
clearpart --all --initlabel --disklabel=gpt --drives=sda,sdb
part /boot/efi --fstype=efi --size=600 --ondisk=sda
part /boot --fstype=xfs --size=1024 --ondisk=sda
part / --fstype=xfs --size=1 --grow --ondisk=sda
part pv.vg_data.1 --fstype=lvmpv --size=1 --grow --ondisk=sdb
volgroup vg_data pv.vg_data.1
logvol /data --vgname=vg_data --name=data --fstype=xfs --size=1 --grow
bootloader --boot-drive=sda
