#!/bin/sh
# Smoke run of the built CLI (scripts/check.sh): build hcimig for this
# computer, run "hcimig ctl help" and one real command against a small fake
# manager. A CLI that panics before doing anything (two flags with one name
# in a ctl command's flag set) fails here, not at a customer.
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root" || exit 2
os=$(uname -s | tr 'A-Z' 'a-z')
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) arch=$(uname -m) ;;
esac
out=_check
mkdir -p "$out" || exit 2
GOOS=$os GOARCH=$arch scripts/go.sh build -o "$out/hcimig" ./cmd/hcimig || exit 1
bin=$out/hcimig

"$bin" ctl help >"$out/help.txt" 2>&1 || { echo "ctl help failed:"; cat "$out/help.txt"; exit 1; }
grep -q "machines" "$out/help.txt" || { echo "ctl help does not list the commands"; exit 1; }

# A fake manager on 127.0.0.1 that answers /api/machines.
port_file=$out/port
rm -f "$port_file"
python3 - "$port_file" <<'EOF' &
import http.server, json, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = json.dumps({"machines": [{"id": "j1", "name": "web01", "status": "ready", "group": "to-start", "turn": "you"}], "total": 1, "all": 1}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *a):
        pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
open(sys.argv[1], "w").write(str(s.server_address[1]))
s.timeout = 20
s.handle_request()
EOF
fake=$!
i=0
while [ ! -s "$port_file" ] && [ $i -lt 50 ]; do
	python3 -c 'import time; time.sleep(0.1)'
	i=$((i + 1))
done
port=$(cat "$port_file" 2>/dev/null)
[ -n "$port" ] || { kill $fake 2>/dev/null; echo "the fake manager did not start"; exit 1; }
printf 'smoke-token\n' >"$out/token"
chmod 600 "$out/token"
"$bin" ctl --manager "http://127.0.0.1:$port" --token-file "$out/token" machines --group to-start >"$out/machines.txt" 2>&1
rc=$?
wait $fake 2>/dev/null
[ $rc = 0 ] && grep -q "web01" "$out/machines.txt" || { echo "ctl machines failed (exit $rc):"; cat "$out/machines.txt"; exit 1; }
echo "ctl help and ctl machines ran"
