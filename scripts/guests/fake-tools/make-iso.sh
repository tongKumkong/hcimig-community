#!/bin/sh
# Make a stand-in for HCI's tools image (VMOptimizationTools.iso) for the
# emulator runs:   scripts/guests/fake-tools/make-iso.sh <out.iso>
# It has what the adaptation looks for (viostor/, install.sh,
# VMOptimizationToolsLinux.tar.gz) and a fake installer (install.sh here).
set -e
here=$(cd "$(dirname "$0")" && pwd)
out=$(cd "$(dirname "$1")" && pwd); name=$(basename "$1")
docker run --rm --platform linux/amd64 -v "$here":/src:ro -v "$out":/o -e N="$name" hcimig-bootimg:build bash -c '
set -e
d=/tmp/t; mkdir -p $d/viostor/Win10/amd64 /tmp/fakevmtools
cp /src/install.sh $d/install.sh; chmod 0755 $d/install.sh
printf "#!/bin/sh\nwhile :; do date > /run/fake-vmtools.alive; sleep 60; done\n" > /tmp/fakevmtools/fake-vmtools
printf "[Unit]\nDescription=stand-in for the HCI guest tools service\n[Service]\nExecStart=/usr/sbin/fake-vmtools\n[Install]\nWantedBy=multi-user.target\n" > /tmp/fakevmtools/SangforVMSTool.service
tar -C /tmp -czf $d/VMOptimizationToolsLinux.tar.gz fakevmtools
xorriso -as mkisofs -quiet -V VMOptimizationTools -J -R -o /o/$N $d
echo "wrote $N"'
