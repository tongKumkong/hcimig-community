#!/bin/bash
# A STAND-IN for the Linux installer on HCI's tools image (the real one is
# not available to the emulator runs). It does what such an installer does
# to a system, so the first-start path hcimig places can be checked with
# SELinux enforcing: it runs once from the one-time service, unpacks its
# archive, installs a program and a service, and starts that service.
# Everything it did is in /var/log/hcimig-faketools.log.
set -u
log=/var/log/hcimig-faketools.log
{
  echo "fake installer: started with: $*"
  echo "context: $(id -Z 2>/dev/null)   SELinux: $(getenforce 2>/dev/null)"
  cd "$(dirname "$0")" || exit 1
  tar -xzf VMOptimizationToolsLinux.tar.gz -C /tmp || exit 2
  install -m 0755 /tmp/fakevmtools/fake-vmtools /usr/sbin/fake-vmtools || exit 3
  install -m 0644 /tmp/fakevmtools/SangforVMSTool.service /etc/systemd/system/SangforVMSTool.service || exit 4
  restorecon /usr/sbin/fake-vmtools /etc/systemd/system/SangforVMSTool.service 2>/dev/null
  systemctl daemon-reload && systemctl enable --now SangforVMSTool.service || exit 5
  echo "fake installer: done"
} >> "$log" 2>&1
