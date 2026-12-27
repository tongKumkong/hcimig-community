#!/bin/bash
# live-databases.sh: real database servers in containers, alone, with a follower, as a
# node of a cluster and with a subscription, and what hcimig's look at a running Linux
# says of each, and with which others it works (internal/source/roles_linux.go: open
# files, control group, names of processes, connections). It asks the servers nothing. Needs Docker or podman, root, the images from
# Docker Hub, and about two minutes. Not part of the test run: for a look at another
# version of a server, name it: MYSQL="5.7 8.4" MARIADB=11.4 POSTGRES=17 MONGO=8 (" " for none).
set -u
cd "$(dirname "$0")/.." || exit 2
D=${DOCKER:-docker} P=hcimig-db PW=hcimig-test
MYSQL=${MYSQL:-5.7 8.0 8.4} MARIADB=${MARIADB:-10.11 11.4} POSTGRES=${POSTGRES:-13 17} MONGO=${MONGO:-7}
T=$(mktemp -d); n=0; bad=0
gone() { $D rm -f -v $($D ps -aq --filter "name=^$P-") >/dev/null 2>&1; $D network rm $P >/dev/null 2>&1; }
trap 'gone; rm -rf "$T"' EXIT
gone; $D network create $P >/dev/null || exit 2
for i in $(printf 'docker.io/library/mysql:%s ' $MYSQL) $(printf 'docker.io/library/mariadb:%s ' $MARIADB) $(printf 'docker.io/library/postgres:%s ' $POSTGRES) $(printf 'docker.io/library/mongo:%s ' $MONGO); do [ "${i%:}" = "$i" ] || continue; $D pull -q "$i" >/dev/null 2>"$T/pull.$((n += 1))" || echo "not pulled: $i" >&2 & done; wait
# run NAME IMAGE ARGS...: a server; sql NAME COMMAND...: a statement from standard input, as soon as it answers.
run() { local c=$1 i=$2; shift 2; $D run -d --name "$P-$c" --hostname "$P-$c" --network $P -e MYSQL_ROOT_PASSWORD=$PW -e MARIADB_ROOT_PASSWORD=$PW -e POSTGRES_PASSWORD=$PW "docker.io/library/$i" "$@" >/dev/null; }
up() { local c=$1 k; shift; for k in $(seq 90); do $D exec "$P-$c" "$@" >/dev/null 2>&1 && return 0; sleep 1; done; echo "$c does not answer" >&2; $D logs "$P-$c" 2>&1 | tail -5 >&2; return 1; }
sql() { local c=$1; shift; $D exec -i "$P-$c" "$@"; }
mysqls() { # VERSION: one alone with MyISAM, a main server and its standby
  local v=$1 my=(mysql -h127.0.0.1 -uroot -p$PW) change="CHANGE REPLICATION SOURCE TO SOURCE_HOST='$P-my$1-main', SOURCE_USER='root', SOURCE_PASSWORD='$PW', SOURCE_AUTO_POSITION=1, GET_SOURCE_PUBLIC_KEY=1; START REPLICA;"
  [ "$v" = 5.7 ] && change="CHANGE MASTER TO MASTER_HOST='$P-my$1-main', MASTER_USER='root', MASTER_PASSWORD='$PW', MASTER_AUTO_POSITION=1; START SLAVE;"
  run "my$v-alone" "mysql:$v" --server-id=1 --log-bin=own; run "my$v-main" "mysql:$v" --server-id=1 --log-bin=own --gtid-mode=ON --enforce-gtid-consistency=ON; run "my$v-standby" "mysql:$v" --server-id=2 --log-bin=own --gtid-mode=ON --enforce-gtid-consistency=ON
  for c in alone main standby; do up "my$v-$c" "${my[@]}" -e 'select 1'; done
  echo "create database his; create table his.patient (id int) engine=MyISAM; insert into his.patient values (1); create table his.drug (id int) engine=InnoDB;" | sql "my$v-alone" "${my[@]}" 2>/dev/null
  echo "$change" | sql "my$v-standby" "${my[@]}" 2>/dev/null
}
marias() { # VERSION: a main server and its standby, one node of a Galera cluster
  local v=$1 my=(mariadb -h127.0.0.1 -uroot -p$PW)
  run "ma$v-main" "mariadb:$v" --server-id=1 --log-bin; run "ma$v-standby" "mariadb:$v" --server-id=2
  run "ma$v-node" "mariadb:$v" --wsrep-on=ON --wsrep-provider=/usr/lib/galera/libgalera_smm.so --wsrep-cluster-address=gcomm:// --wsrep-new-cluster --binlog-format=ROW
  for c in main standby node; do up "ma$v-$c" "${my[@]}" -e 'select 1'; done
  echo "CHANGE MASTER TO MASTER_HOST='$P-ma$v-main', MASTER_USER='root', MASTER_PASSWORD='$PW', MASTER_USE_GTID=slave_pos; START SLAVE;" | sql "ma$v-standby" "${my[@]}"
}
postgres() { # VERSION: a main server, its standby, one with a subscription
  local v=$1 q=(psql -U postgres -v ON_ERROR_STOP=1 -q)
  run "pg$v-main" "postgres:$v" -c wal_level=logical; run "pg$v-sub" "postgres:$v"
  up "pg$v-main" psql -h 127.0.0.1 -U postgres -c 'select 1'; up "pg$v-sub" psql -h 127.0.0.1 -U postgres -c 'select 1'
  $D exec "$P-pg$v-main" bash -c 'echo "host replication all all trust" >> "$PGDATA/pg_hba.conf"'; echo 'select pg_reload_conf(); create table shop (id int primary key); create publication p for table shop;' | sql "pg$v-main" "${q[@]}" >/dev/null
  $D run -d --name "$P-pg$v-standby" --network $P --user postgres "docker.io/library/postgres:$v" bash -c "pg_basebackup -h $P-pg$v-main -U postgres -D /tmp/data -R && chmod 700 /tmp/data && exec postgres -D /tmp/data" >/dev/null
  up "pg$v-standby" bash -c 'psql -h 127.0.0.1 -U postgres -Atc "select 1 from pg_stat_wal_receiver" | grep -q 1'
  echo "create table shop (id int primary key); create subscription s connection 'host=$P-pg$v-main user=postgres password=$PW' publication p;" | sql "pg$v-sub" "${q[@]}"
}
mongos() { # VERSION: the two members of a replica set
  local v=$1 c
  for c in one two; do run "mg$v-$c" "mongo:$v" --replSet live --bind_ip_all; done
  for c in one two; do up "mg$v-$c" mongosh --quiet --eval 1; done
  echo "rs.initiate({_id: 'live', members: [{_id: 0, host: '$P-mg$v-one:27017'}, {_id: 1, host: '$P-mg$v-two:27017'}]})" | sql "mg$v-one" mongosh --quiet >/dev/null
}
for v in $MONGO; do mongos "$v" & done; for v in $MYSQL; do mysqls "$v" & done; for v in $MARIADB; do marias "$v" & done; for v in $POSTGRES; do postgres "$v" & done
scripts/go.sh test -c -o "build-facts.test" ./internal/source >"$T/build" 2>&1 || { cat "$T/build"; bad=1; } &
wait; sleep 4
# What each one is, by the part of its name behind the version.
want() { case "$1" in *-main) echo "sends" ;; *-standby) echo "follows" ;; *-node) echo "node" ;; *-sub) echo "subscribes" ;; *-one | *-two) echo "member" ;; *) echo "alone" ;; esac; }
# With which others it works, by address. A MySQL does not know who follows it; the one that does knows.
ip() { $D inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${1%-*}-$2"; }
with() { case "$1" in $P-pg*-main) (ip "$1" standby; ip "$1" sub) | LC_ALL=C sort | paste -sd, - ;; *-standby | *-sub) ip "$1" main ;; *-one) ip "$1" two ;; *-two) ip "$1" one ;; esac; }
for c in $($D ps -a --filter "name=^$P-" --format '{{.Names}}' | sort); do
  pid=$($D inspect -f '{{.State.Pid}}' "$c"); [ "$pid" != 0 ] || { echo "FAIL $c does not run: $($D logs "$c" 2>&1 | tail -2)"; bad=1; continue; }
  is=$(HCIMIG_FACTS_PID=$pid ./build-facts.test -test.run '^TestLiveDatabase$' -test.v 2>&1 | sed -n 's/^FACTS //p')
  case "$is" in "$(want "$c") with=$(with "$c") "*) echo "ok   $c: $is" ;; *) echo "FAIL $c: wanted $(want "$c") with=$(with "$c"), got: $is"; bad=1 ;; esac
done
rm -f build-facts.test
exit $bad
