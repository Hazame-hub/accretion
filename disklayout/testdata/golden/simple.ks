ignoredisk --only-use=sda
zerombr
clearpart --all --initlabel --disklabel=gpt --drives=sda
reqpart
part /boot --fstype=ext4 --size=1024 --ondisk=sda
part swap --fstype=swap --size=2048 --ondisk=sda
part / --fstype=ext4 --size=1 --grow --ondisk=sda
bootloader --boot-drive=sda
