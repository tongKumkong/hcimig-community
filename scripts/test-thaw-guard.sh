#!/bin/sh
# What ends a pause of the writes when the agent cannot, under a real
# systemd:   scripts/test-thaw-guard.sh [rounds]
# In a container of its own, a service that stands for the agent starts
# `hcimig thaw-guard` as the agent does and freezes eight loop disks of the
# container (nothing else is frozen, on this computer or its Docker host).
#   kill   the agent is killed; systemd ends the rest of its service
#   stop   the service is stopped
#   both   the agent and its guard are killed; the program is started again
# After each round no file system may be frozen. Until 2026-12-24 "kill"
# left up to 7 of the 8 frozen, "both" all of them.
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "$HOME/.cache/hcimig-thaw-guard.XXXXXX")
trap 'rm -rf "$work"' EXIT
rounds=${1:-6}

docker build -q -t hcimig-test-systemd - >/dev/null <<'EOF'
FROM ubuntu:24.04
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends systemd util-linux e2fsprogs >/dev/null
STOPSIGNAL SIGRTMIN+3
CMD ["/lib/systemd/systemd"]
EOF
docker run --rm -v "$root":/src:ro -v hcimig-gocache:/root/.cache -v "$work":/out -w /src \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false "${HCIMIG_GO_IMAGE:-golang:alpine}" go build -o /out/hcimig ./cmd/hcimig

cat >"$work/agent" <<'EOF'
#!/bin/bash
rm -f /run/g; mkfifo /run/g
setsid /t/hcimig thaw-guard 60 /mnt/t/* < /run/g &
exec 3>/run/g
sleep 0.3
for m in /mnt/t/*; do fsfreeze -f $m; done
touch /run/frozen
exec sleep 100000
EOF
cat >"$work/rounds" <<'EOF'
#!/bin/bash
for i in $(seq 0 63); do [ -e /dev/loop$i ] || mknod -m 660 /dev/loop$i b 7 $i; done
mkdir -p /img
for i in 1 2 3 4 5 6 7 8; do
  truncate -s 48M /img/$i; mkfs.ext4 -q /img/$i; mkdir -p /mnt/t/$i; mount -o loop /img/$i /mnt/t/$i || exit 9
done
printf '[Service]\nExecStart=/t/agent\n' >/etc/systemd/system/agent.service; systemctl daemon-reload
bad=0
for r in $(seq $1); do
  for m in /mnt/t/*; do echo $r >$m/x; done
  rm -f /run/frozen; systemctl reset-failed agent 2>/dev/null; systemctl start agent
  for k in $(seq 100); do [ -f /run/frozen ] && break; sleep 0.1; done
  case $2 in
  kill) kill -9 $(systemctl show -p MainPID --value agent) ;;
  stop) timeout 60 systemctl stop agent ;;
  both) for m in /mnt/t/*; do echo "\"$m\""; done >/run/hcimig-paused # as the agent writes it
    systemctl kill -s KILL agent 2>/dev/null; sleep 0.5; /t/hcimig agent --list --log-spool /run/spool >/dev/null 2>&1 ;;
  esac
  sleep 2; left=
  for m in /mnt/t/*; do if fsfreeze -u $m 2>/dev/null; then left="$left ${m##*/}"; fi; done
  if [ -n "$left" ]; then bad=$((bad+1)); echo "  round $r: still frozen:$left"; fi
done
pkill -9 -f 'hcimig thaw-guard'; for m in /mnt/t/*; do umount $m; done
echo "$2: $bad of $1 rounds left something frozen"; [ $bad = 0 ]
EOF
chmod +x "$work"/*

one() {
	n=hcimig-thaw-guard-$$-$1
	docker run -d --rm --name "$n" --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock -v "$work":/t:ro hcimig-test-systemd >/dev/null
	for i in 1 2 3 4 5 6 7 8 9 10; do docker exec "$n" systemctl is-system-running 2>/dev/null | grep -q 'running\|degraded' && break; sleep 1; done
	r=0; docker exec "$n" /t/rounds "$rounds" "$1" || r=1
	docker stop -t 5 "$n" >/dev/null
	echo $r >"$work/exit.$1"
}
one kill & one stop & one both & wait
[ "$(cat "$work"/exit.kill "$work"/exit.stop "$work"/exit.both | tr -d '\n')" = 000 ] && echo "all writes went on"
