#!/bin/sh
# Test the part of bootimg/rootfs/usr/lib/hcimig/finalize.sh that reads the
# IPv4 addresses out of a copied system's own network settings (the block
# between "# BEGIN guestaddrs" and "# END guestaddrs") in a container:
#   scripts/test-finalize-addrs.sh
# Directories stand in for the mounted root of a Linux system, and a SYSTEM
# hive made on the spot for a Windows system. The block only reads: what is
# checked is the one line it prints ("RESULT addrs=..."), which the boot
# image then looks for on the new VM's network (internal/addrlook), and
# that no file of the system is changed. Nothing outside the container is
# written; the repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-addrs.sh --inside
fi
need="hivexget hivexsh hivexregedit python3 iconv"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq libhivex-bin libwin-hivex-perl python3-minimal >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/addrs.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }
log()  { echo "[finalize] $*"; }
fact() { local s=$1 k=$2; shift 2; echo "##hcimig step=$s status=fact key=$k msg=$*"; }
for b in winwrite guestaddrs; do eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"; done
type ga_linux >/dev/null 2>&1 && type ga_windows >/dev/null 2>&1 && type ga_result >/dev/null 2>&1 && ok "the guestaddrs block loads on its own" || { fail "block not found"; exit 1; }
sum() { (cd "$1" && find . -type f -exec sha256sum {} + | sort -k2 | sha256sum); }

# ---- what counts as an address
GUEST_ADDRS=""; ga_add 192.0.2.10 192.0.2.10/24 127.0.0.1 0.0.0.0 169.254.7.7 255.255.255.0 224.0.0.5 240.1.1.1 fe80::1 text 192.0.2.300x 198.51.100.7
is "$GUEST_ADDRS" "192.0.2.10 198.51.100.7" "only addresses a machine can hold are taken, each once"

# ---- Linux, one family at a time
R=$T/rhel; mkdir -p "$R/etc/sysconfig/network-scripts"
printf 'DEVICE=eth0\nBOOTPROTO=none\nIPADDR=192.0.2.10\nNETMASK=255.255.255.0\nGATEWAY=192.0.2.1\nDNS1=192.0.2.53\nIPADDR1="192.0.2.11"\n' > "$R/etc/sysconfig/network-scripts/ifcfg-eth0"
printf 'DEVICE=lo\nIPADDR=127.0.0.1\n' > "$R/etc/sysconfig/network-scripts/ifcfg-lo"
printf 'DEVICE=eth9\nIPADDR=203.0.113.99\n' > "$R/etc/sysconfig/network-scripts/ifcfg-eth9.bak"
printf 'DEVICE=eth1\nBOOTPROTO=dhcp\n' > "$R/etc/sysconfig/network-scripts/ifcfg-eth1"
before=$(sum "$R"); GUEST_ADDRS=""; ga_linux "$R"
is "$GUEST_ADDRS" "192.0.2.10 192.0.2.11" "Red Hat ifcfg: the fixed addresses, not the mask, gateway, DNS, loopback or a backup file"
is "$(sum "$R")" "$before" "Red Hat ifcfg: no file was changed"

R=$T/suse; mkdir -p "$R/etc/sysconfig/network"
printf "BOOTPROTO='static'\nIPADDR='198.51.100.7/24'\nIPADDR_1='198.51.100.8/24'\nSTARTMODE='auto'\n" > "$R/etc/sysconfig/network/ifcfg-eth0"
GUEST_ADDRS=""; ga_linux "$R"
is "$GUEST_ADDRS" "198.51.100.7 198.51.100.8" "SUSE ifcfg: addresses written with their prefix"

R=$T/debian; mkdir -p "$R/etc/network/interfaces.d"
printf 'auto lo\niface lo inet loopback\nauto eth0\niface eth0 inet static\n    address 192.0.2.20/24\n    gateway 192.0.2.1\n    dns-nameservers 192.0.2.53\n' > "$R/etc/network/interfaces"
printf 'iface eth1 inet static\n\taddress 192.0.2.21\n\tnetmask 255.255.255.0\n' > "$R/etc/network/interfaces.d/eth1"
GUEST_ADDRS=""; ga_linux "$R"
is "$GUEST_ADDRS" "192.0.2.20 192.0.2.21" "Debian interfaces: address lines, also from interfaces.d"

R=$T/netplan; mkdir -p "$R/etc/netplan"
cat > "$R/etc/netplan/01.yaml" <<'EOF'
network:
  version: 2
  ethernets:
    ens160:
      addresses: [192.0.2.30/24, "192.0.2.31/24"]
      nameservers:
        addresses: [192.0.2.53, 192.0.2.54]
      routes:
        - to: 10.0.0.0/8
          via: 192.0.2.1
    ens192:
      addresses:
        - 198.51.100.30/24
        - "2001:db8::30/64"
      nameservers:
        addresses:
          - 198.51.100.53
    ens224:
      dhcp4: true
EOF
GUEST_ADDRS=""; ga_linux "$R"
is "$GUEST_ADDRS" "192.0.2.30 192.0.2.31 198.51.100.30" "netplan: the cards' addresses in both forms, not name servers, routes or IPv6"

R=$T/nm; mkdir -p "$R/etc/NetworkManager/system-connections"
printf '[connection]\nid=ens160\n[ipv4]\naddress1=192.0.2.40/24,192.0.2.1\naddress2=192.0.2.41/24\ndns=192.0.2.53;\nmethod=manual\n[ipv6]\naddress1=2001:db8::40/64\n' > "$R/etc/NetworkManager/system-connections/ens160.nmconnection"
printf '[ipv4]\nmethod=manual\naddresses1=192.0.2.42;24;192.0.2.1;\n' > "$R/etc/NetworkManager/system-connections/old-form"
GUEST_ADDRS=""; ga_linux "$R"
is "$GUEST_ADDRS" "192.0.2.40 192.0.2.41 192.0.2.42" "NetworkManager: address lines of both forms, not the gateway, DNS or IPv6"

R=$T/networkd; mkdir -p "$R/etc/systemd/network"
printf '[Match]\nName=eth0\n[Network]\nAddress=192.0.2.50/24\nGateway=192.0.2.1\nDNS=192.0.2.53\n[Address]\nAddress=192.0.2.51/24\n' > "$R/etc/systemd/network/10-eth0.network"
GUEST_ADDRS=""; ga_linux "$R"
is "$GUEST_ADDRS" "192.0.2.50 192.0.2.51" "systemd-networkd: Address lines, not Gateway or DNS"

R=$T/dhcp; mkdir -p "$R/etc/netplan" "$R/etc/sysconfig/network-scripts"
printf 'network:\n  ethernets:\n    ens160:\n      dhcp4: true\n' > "$R/etc/netplan/50-cloud-init.yaml"
GUEST_ADDRS=""; ga_linux "$R"; out=$(ga_result)
is "$GUEST_ADDRS" "" "a Linux that takes its address from DHCP: nothing found"
is "$out" "" "and then no line is printed"
GUEST_ADDRS=""; ga_linux "$T/nothing-here"
is "$GUEST_ADDRS" "" "a root without any settings: nothing, and no error"

# ---- Windows: a SYSTEM hive with three interfaces
sed -n '/^cat > "\$T\/mkhive.py"/,/^PY$/p' /src/scripts/test-finalize-winvirtio.sh | sed '1d;$d' > "$T/mkhive.py"
python3 "$T/mkhive.py" "$T/probe.hive" && hivexsh "$T/probe.hive" <<<'ls' >/dev/null 2>&1 && ok "an empty hive can be made and read" || { fail "cannot make a registry hive"; exit 1; }
S='HKEY_LOCAL_MACHINE\SYSTEM'
REGF=$T/seed.reg
declare -A KEYS
seed() { printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$REGF"; KEYS=(); v Select "$(dw Current "${1:-1}")"; }
k() { local p=$1 acc="" part IFS='\'; for part in $p; do acc="${acc:+$acc\\}$part"; [ -n "${KEYS[$acc]:-}" ] || { KEYS[$acc]=1; printf '[%s\\%s]\r\n\r\n' "$S" "$acc" >> "$REGF"; }; done; }
v() { local p=$1; shift; k "$p"; { printf '[%s\\%s]\r\n' "$S" "$p"; printf '%s\r\n' "$@"; printf '\r\n'; } >> "$REGF"; }
ms() { local n=$1; shift; printf '"%s"=hex(7):%s,00,00' "$n" "$(printf '%s\000' "$@" | iconv -f UTF-8 -t UTF-16LE | od -An -v -tx1 | tr -s ' \n' ',' | sed 's/^,//; s/,$//')"; }
dw() { printf '"%s"=dword:%08x' "$1" "$2"; }
sz() { printf '"%s"="%s"' "$1" "$2"; }
G1='{11111111-1111-1111-1111-111111111111}'; G2='{22222222-2222-2222-2222-222222222222}'; G3='{33333333-3333-3333-3333-333333333333}'; G4='{44444444-4444-4444-4444-444444444444}'
NOW=$(date +%s)
mk() { # CONTROLSET-NUMBER: the hive, with the interfaces under that set
  local cs; cs=$(printf 'ControlSet%03d' "$1")
  local tcpip="$cs\\Services\\Tcpip\\Parameters\\Interfaces"
  seed "$1"
  v "$tcpip\\$G1" "$(dw EnableDHCP 0)" "$(ms IPAddress 192.0.2.60 192.0.2.61)" "$(ms SubnetMask 255.255.255.0 255.255.255.0)" "$(ms DefaultGateway 192.0.2.1)" "$(sz NameServer '192.0.2.53,192.0.2.54')"
  v "$tcpip\\$G2" "$(dw EnableDHCP 1)" "$(sz DhcpIPAddress 198.51.100.60)" "$(sz DhcpServer 198.51.100.1)" "$(dw LeaseTerminatesTime $((NOW+3600)))" "$(ms IPAddress 0.0.0.0)"
  v "$tcpip\\$G3" "$(dw EnableDHCP 1)" "$(sz DhcpIPAddress 203.0.113.60)" "$(dw LeaseTerminatesTime $((NOW-86400)))"
  v "$tcpip\\$G4" "$(dw EnableDHCP 1)" "$(sz DhcpIPAddress 203.0.113.61)"
  H=$T/SYSTEM.$1; rm -f "$H"
  python3 "$T/mkhive.py" "$H" && hivexregedit --merge --prefix "$S" "$H" "$REGF" 2>"$T/seed.err" || fail "hive $1 not made: $(cat "$T/seed.err")"
}
mk 1
before=$(sha256sum < "$H"); GUEST_ADDRS=""; ga_windows "$H"
is "$GUEST_ADDRS" "192.0.2.60 192.0.2.61 198.51.100.60" "Windows: fixed addresses, and a DHCP lease that has not run out; not masks, gateways, DNS, a lease that ran out or one without an end"
is "$(sha256sum < "$H")" "$before" "Windows: the hive was not changed"
mk 2
GUEST_ADDRS=""; ga_windows "$H"
is "$GUEST_ADDRS" "192.0.2.60 192.0.2.61 198.51.100.60" "Windows: the control set the system starts from is the one read"
out=$(ga_result)
printf '%s\n' "$out" | grep -qx '\[finalize\] RESULT addrs=192.0.2.60 192.0.2.61 198.51.100.60' && ok "the line the boot image reads" || fail "result line: $out"
python3 "$T/mkhive.py" "$T/empty.hive"; GUEST_ADDRS=""; ga_windows "$T/empty.hive"
is "$GUEST_ADDRS" "" "a hive without interfaces: nothing, and no error"

# ---- the script calls the block where the systems are open, and prints once
[ "$(grep -c '^  ga_linux "\$R"' "$FIN")" = 1 ] && [ "$(grep -c '^  ga_windows "\$hive"' "$FIN")" = 1 ] && ok "the Linux and the Windows part each read the settings once" || fail "calls in finalize.sh"
[ "$(grep -c '^ga_result$' "$FIN")" = 1 ] && [ "$(grep -n '^ga_result$' "$FIN" | cut -d: -f1)" -lt "$(grep -n '^log "RESULT warnings=\$WARNINGS"' "$FIN" | cut -d: -f1)" ] && ok "the line is printed once, before the last result line" || fail "ga_result call in finalize.sh"
bash -n "$FIN" && ok "finalize.sh parses" || fail "finalize.sh has a syntax error"

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS FAILED"; exit 1; }
