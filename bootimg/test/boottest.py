#!/usr/bin/env python3
"""Boot the hcimig boot image in QEMU and time it from the serial console.

Measures what decides the start time on a slow hypervisor: the bytes the
firmware and boot loader read from the boot medium before the kernel runs
(QEMU's block statistics at the kernel's first console line), and the seconds
from power-on to a line on the serial console (by default the hcimig console
menu). Every VM gets its own scratch disk and is killed at the end.

  boottest.py --iso hcimig-boot.iso --bus ide --expect 'NEW VM' --log out.log
  boottest.py --iso ... --expect 'NEW VM' --after 'ls /hcimig-stage1' --after-expect 'No such file'
  boottest.py --kernel vmlinuz --initrd stage1.img --append '...' --expect 'NOT FOUND'

Bus: ide (i440fx IDE CD), sata (q35 AHCI CD), virtio-scsi (CD), usb-xhci and
usb-ehci (the ISO as a USB stick). --entry N picks the Nth GRUB entry (0 is
the default) by sending arrow keys over the serial line; --submenu M then
picks entry M inside it.

--disk-bus and --nic give the VM the kind of disk controller and network card
a physical server has, as far as QEMU has them: megasas and megasas-gen2
(driver megaraid_sas), mptsas (LSI SAS 1068, driver mptsas), nvme, ahci;
igb, e1000e, vmxnet3. The default is a VirtIO disk and a VirtIO card.
--usb-disk gives it a second disk in a USB case (4 GB): storage, or uas, the
faster protocol of a USB 3 case.
--cpu max,hypervisor=off makes the processor look like a physical machine's
(no hypervisor flag), which is how the image tells one from a VM.
"""
import argparse, json, os, re, shutil, socket, subprocess, sys, tempfile, threading, time

QEMU_SHARE = "/opt/homebrew/share/qemu"


def qmp(path, cmd):
    s = socket.socket(socket.AF_UNIX)
    s.connect(path)
    f = s.makefile("rw")
    f.readline()
    for c in ({"execute": "qmp_capabilities"}, {"execute": cmd}):
        f.write(json.dumps(c) + "\n"); f.flush()
        while True:
            r = json.loads(f.readline())
            if "return" in r or "error" in r:
                break
    s.close()
    return r.get("return")


def medium_bytes(path):
    try:
        for d in qmp(path, "query-blockstats"):
            if d.get("device") == "medium" or d.get("qdev", "").endswith("medium"):
                return d["stats"]["rd_bytes"]
    except Exception as e:
        return "error: %s" % e
    return None


def main():
    a = argparse.ArgumentParser()
    a.add_argument("--iso"); a.add_argument("--bus", default="ide")
    a.add_argument("--kernel"); a.add_argument("--initrd"); a.add_argument("--append", default="")
    a.add_argument("--uefi", action="store_true"); a.add_argument("--mem", type=int, default=2048)
    a.add_argument("--entry", type=int, default=0); a.add_argument("--submenu", type=int, default=-1)
    a.add_argument("--expect", required=True); a.add_argument("--timeout", type=int, default=600)
    a.add_argument("--log", required=True); a.add_argument("--disk-gb", type=int, default=8)
    a.add_argument("--smp", type=int, default=2)
    a.add_argument("--disk-bus", default="virtio"); a.add_argument("--nic", default="virtio-net-pci")
    a.add_argument("--usb-disk", choices=("storage", "uas"))
    a.add_argument("--cpu", default="max")
    a.add_argument("--nics", type=int, default=1, help="how many network cards")
    a.add_argument("--after", help="once --expect is seen: open a shell from the menu (key s), run this")
    a.add_argument("--after-expect", default="", help="regex the output of --after must match")
    a.add_argument("--after-timeout", type=int, default=60)
    o = a.parse_args()

    work = tempfile.mkdtemp(prefix="vm-", dir=os.path.dirname(os.path.abspath(o.log)))
    sock = os.path.join(work, "qmp.sock")
    disk = os.path.join(work, "disk.qcow2")
    subprocess.run(["qemu-img", "create", "-q", "-f", "qcow2", disk, "%dG" % o.disk_gb], check=True)
    machine = "q35" if o.bus == "sata" or o.uefi or o.disk_bus == "ahci" else "pc"
    drive = ["-drive", "if=none,id=disk0,format=qcow2,file=" + disk]
    if o.disk_bus == "virtio":
        drive += ["-device", "virtio-blk-pci,drive=disk0,bootindex=5"]
    elif o.disk_bus in ("megasas", "megasas-gen2"):
        drive += ["-device", o.disk_bus + ",id=hba", "-device", "scsi-hd,drive=disk0,bus=hba.0,bootindex=5"]
    elif o.disk_bus == "mptsas":
        # A SAS disk has an address (WWN); the kernel's driver passes over one without.
        drive += ["-device", "mptsas1068,id=hba", "-device", "scsi-hd,drive=disk0,bus=hba.0,bootindex=5,wwn=0x5000c500a1b2c3d4"]
    elif o.disk_bus == "nvme":
        drive += ["-device", "nvme,drive=disk0,serial=hcimigtest,bootindex=5"]
    elif o.disk_bus == "ahci":
        drive += ["-device", "ide-hd,drive=disk0,bus=ide.3,bootindex=5"]
    else:
        sys.exit("unknown disk bus " + o.disk_bus)
    if o.usb_disk:
        usb = os.path.join(work, "usb.qcow2")
        subprocess.run(["qemu-img", "create", "-q", "-f", "qcow2", usb, "4G"], check=True)
        drive += ["-device", "qemu-xhci,id=case", "-drive", "if=none,id=disk1,format=qcow2,file=" + usb]
        if o.usb_disk == "uas":
            drive += ["-device", "usb-uas,id=uas,bus=case.0", "-device", "scsi-hd,bus=uas.0,drive=disk1"]
        else:
            drive += ["-device", "usb-storage,bus=case.0,drive=disk1"]
    cmd = ["qemu-system-x86_64", "-machine", machine, "-accel", "tcg,thread=multi", "-cpu", o.cpu,
           "-smp", str(o.smp), "-m", str(o.mem), "-display", "none", "-monitor", "none",
           "-chardev", "stdio,id=s0,signal=off", "-serial", "chardev:s0",
           "-qmp", "unix:%s,server=on,wait=off" % sock,
           ] + ["-nic", "user,model=" + o.nic] * o.nics + drive
    if o.uefi:
        vars_ = os.path.join(work, "vars.fd")
        shutil.copy(os.path.join(QEMU_SHARE, "edk2-i386-vars.fd"), vars_)
        cmd += ["-drive", "if=pflash,format=raw,readonly=on,file=" + os.path.join(QEMU_SHARE, "edk2-x86_64-code.fd"),
                "-drive", "if=pflash,format=raw,file=" + vars_]
    if o.iso:
        cd = "if=none,id=medium,format=raw,readonly=on,file=" + o.iso
        if o.bus == "ide":
            cmd += ["-drive", cd + ",media=cdrom", "-device", "ide-cd,drive=medium,bus=ide.1,bootindex=0"]
        elif o.bus == "sata":
            cmd += ["-drive", cd + ",media=cdrom", "-device", "ide-cd,drive=medium,bus=ide.2,bootindex=0"]
        elif o.bus == "virtio-scsi":
            cmd += ["-device", "virtio-scsi-pci,id=scsi", "-drive", cd + ",media=cdrom",
                    "-device", "scsi-cd,drive=medium,bus=scsi.0,bootindex=0"]
        elif o.bus in ("usb-xhci", "usb-ehci"):
            hc = "qemu-xhci" if o.bus == "usb-xhci" else "usb-ehci"
            cmd += ["-device", hc + ",id=hc", "-drive", cd,
                    "-device", "usb-storage,bus=hc.0,drive=medium,removable=on,bootindex=0"]
        else:
            sys.exit("unknown bus " + o.bus)
    if o.kernel:
        cmd += ["-kernel", o.kernel, "-initrd", o.initrd, "-append", o.append]

    log = open(o.log, "wb")
    t0 = time.monotonic()
    p = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    buf = bytearray(); marks = {}; lock = threading.Lock()

    def reader():
        while True:
            b = p.stdout.read1(4096)
            if not b:
                return
            with lock:
                buf.extend(b)
            log.write(b); log.flush()
    threading.Thread(target=reader, daemon=True).start()

    def seen(pat, start=0):
        with lock:
            txt = buf[start:].decode("latin-1")
        return re.search(pat, txt)

    expect = re.compile(o.expect)
    navigated = o.entry == 0 and o.submenu < 0
    result = "timeout"
    try:
        while time.monotonic() - t0 < o.timeout:
            time.sleep(0.2)
            el = time.monotonic() - t0
            if not navigated and seen(r"Use the .* keys to select"):
                time.sleep(0.5)
                p.stdin.write(b"\x1b[B" * o.entry); p.stdin.flush(); time.sleep(0.3)
                p.stdin.write(b"\r"); p.stdin.flush()
                if o.submenu >= 0:
                    time.sleep(2)
                    p.stdin.write(b"\x1b[B" * o.submenu); p.stdin.flush(); time.sleep(0.3)
                    p.stdin.write(b"\r"); p.stdin.flush()
                navigated = True
            if "kernel" not in marks and seen(r"Linux version"):
                marks["kernel"] = round(el, 1)
                marks["grub_bytes"] = medium_bytes(sock)
            for name, pat in (("found", r"found the boot medium"), ("system", r"starting the system"),
                              ("systemd", r"systemd\[1\]: |Welcome to")):
                if name not in marks and seen(pat):
                    marks[name] = round(el, 1)
            if seen(expect):
                result = "ok"; marks["expect"] = round(el, 1)
                if o.after:
                    with lock:
                        start = len(buf)
                    p.stdin.write(b"s"); p.stdin.flush(); time.sleep(3)
                    p.stdin.write(o.after.encode() + b"\n"); p.stdin.flush()
                    end = time.monotonic() + o.after_timeout
                    while time.monotonic() < end and not seen(o.after_expect, start):
                        time.sleep(0.5)
                    result = "ok" if seen(o.after_expect, start) else "after-check failed"
                break
            if p.poll() is not None:
                result = "qemu exited"; break
    finally:
        marks["total_medium_bytes"] = medium_bytes(sock)
        p.kill(); p.wait()
        log.close()
        shutil.rmtree(work, ignore_errors=True)
    print(json.dumps({"result": result, **marks}))
    sys.exit(0 if result == "ok" else 1)


if __name__ == "__main__":
    main()
