#!/usr/bin/env python3
"""Start a QEMU VM, wait for a line on its serial console, then (optionally)
run shell commands at the root prompt it reached and print their output.

  vmrun.py --log run.log --expect 'REGEX' [--fail 'REGEX'] [--timeout S]
           [--cmd 'shell command' ...] [--cmds FILE] -- <qemu-system-x86_64 arguments>

The serial console is the VM's ttyS0 (stdio). Prints one JSON line at the
end: {"result": "ok"|"failed"|"timeout"|"qemu exited", "seconds": N,
"outputs": [...]}; exit status 0 only for "ok". --fail ends the wait early
when its pattern shows up first (a known way of failing). Each --cmd gets
up to --cmd-timeout seconds. The VM is killed at the end.
"""
import argparse, json, re, subprocess, sys, threading, time


def main():
    a = argparse.ArgumentParser()
    a.add_argument("--log", required=True)
    a.add_argument("--expect", required=True)
    a.add_argument("--fail", default="")
    a.add_argument("--timeout", type=int, default=900)
    a.add_argument("--cmd", action="append", default=[])
    a.add_argument("--cmds", help="file with one more command per line")
    a.add_argument("--cmd-timeout", type=int, default=300)
    a.add_argument("qemu", nargs=argparse.REMAINDER)
    o = a.parse_args()
    if o.cmds:
        o.cmd += [l.strip() for l in open(o.cmds) if l.strip() and not l.startswith("#")]
    args = o.qemu[1:] if o.qemu and o.qemu[0] == "--" else o.qemu
    cmd = ["qemu-system-x86_64", "-display", "none", "-monitor", "none",
           "-chardev", "stdio,id=s0,signal=off", "-serial", "chardev:s0"] + args

    log = open(o.log, "wb")
    t0 = time.monotonic()
    p = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    buf = bytearray(); lock = threading.Lock()

    def reader():
        while True:
            b = p.stdout.read1(4096)
            if not b:
                return
            with lock:
                buf.extend(b)
            log.write(b); log.flush()
    threading.Thread(target=reader, daemon=True).start()

    def text(start=0):
        with lock:
            return buf[start:].decode("latin-1").replace("\r", "")

    def send(s):
        p.stdin.write(s.encode()); p.stdin.flush()

    result, outputs, seconds = "timeout", [], 0
    try:
        exp = re.compile(o.expect, re.M)
        bad = re.compile(o.fail, re.M) if o.fail else None
        while time.monotonic() - t0 < o.timeout:
            time.sleep(0.5)
            t = text()
            if exp.search(t):
                result = "ok"; break
            if bad and bad.search(t):
                result = "failed"; break
            if p.poll() is not None:
                result = "qemu exited"; break
        seconds = round(time.monotonic() - t0, 1)
        if result == "ok" and o.cmd:
            time.sleep(2)
            send("export TERM=dumb PS1='# '; stty -echo cols 250; dmesg -n 1\n")
            time.sleep(1)
            for n, c in enumerate(o.cmd):
                start = len(buf)
                mark = "__HCIMIG_END_%d__" % n
                send("( %s ) 2>&1; echo %s rc=$?\n" % (c, mark))
                end = time.monotonic() + o.cmd_timeout
                out = None
                while time.monotonic() < end:
                    time.sleep(0.5)
                    m = re.search(re.escape(mark) + r" rc=(\d+)", text(start))
                    if m:
                        out = text(start)[:m.start()]
                        out = "\n".join(l for l in out.split("\n") if mark not in l).strip()
                        outputs.append({"cmd": c, "rc": int(m.group(1)), "out": out})
                        break
                if out is None:
                    outputs.append({"cmd": c, "rc": None, "out": "TIMEOUT " + text(start)[-500:]})
    finally:
        p.kill(); p.wait(); log.close()
    print(json.dumps({"result": result, "seconds": seconds, "outputs": outputs}))
    sys.exit(0 if result == "ok" else 1)


if __name__ == "__main__":
    main()
