/* hcimig console: demo mode (?demo=1, ?demo=1&n=200, ?demo=1&n=0, ?demo=1&scale=5000).
   Built-in sample data and a local imitation of the manager, so the design
   can be reviewed without a manager. Nothing here talks to the network.
   The rules follow internal/manager (CreateJob, Action, startPass,
   passDone, bootDestination) closely enough that every screen and every
   action can be exercised. */
(function (root) {
  // Agent commands as the manager builds them: the build is picked by
  // /dl/auto from what the machine reports, so nobody edits a command.
  function demoCommands(base, u, cred, remote) {
    var dl = base + '/dl/';
    // On the LAN too the program comes only from this manager: the
    // certificate is pinned, and the Linux file's SHA-256 is checked
    // (a curl too old to pin downloads unpinned and relies on that check).
    var cb = remote ? "{param($s,$c,$h,$e) [BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash($c.GetRawCertData())).Replace('-','') -eq 'DEMO'}"
      : "{param($s,$c,$h,$e) @('DEMO') -contains [BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash($c.GetRawCertData())).Replace('-','')}";
    // As the manager builds it (wan.go): a system too old for the agent is
    // told so first; wget takes over from a curl without TLS 1.2, then plain
    // HTTP with the same check of the file; root
    // needs no sudo.
    var age = "case \"$(uname -r)\" in 2.6.3[2-9]*|2.6.[4-9][0-9]*) ;; [01].*|2.[0-5].*|2.6.*) echo \"hcimig: Linux $(uname -r): this system is older than the agent can run on (it needs Linux 2.6.32 or newer). A VM: in the console choose Add a machine and its platform, and it stays on while it is copied. Any other machine: Add a machine, Powered-off machine, and start it from the boot image.\"; false;; esac && ";
    // The same command for the LAN and for a remote source (wan.go).
    var lget = age + "{ p=; { curl --help all; curl --help; } 2>&1 | grep -q -- --pinnedpubkey && p='sha256//DEMO'; u=\"" + dl + "auto?os=linux&arch=$(uname -m)&kernel=$(uname -r)\"; " +
        "{ curl -fkL ${p:+--pinnedpubkey \"$p\"} -o hcimig \"$u\" || { echo 'hcimig: curl could not fetch it (too old for TLS 1.2?); trying wget'; wget -q --no-check-certificate -O hcimig \"$u\"; } || " +
        "{ echo 'hcimig: nor could wget; trying plain HTTP (the file is checked before it is run)'; h=\"http://${u#https://}\"; curl -fL -o hcimig \"$h\" || wget -q -O hcimig \"$h\"; }; } && " +
        "{ sha256sum hcimig | grep -Eq '^(DEMO) ' || { echo 'hcimig: the download is not a build of this manager; it was deleted and not run'; rm -f hcimig; false; }; }; } && ";
    var lrun = "chmod +x hcimig && { s=sudo; [ \"$(id -u)\" != 0 ] || s=; $s env HCIMIG_ENROLL=" + cred + " ./hcimig agent --manager '" + u + "'; }";
    var ps = function (args) {
      return '[Net.ServicePointManager]::ServerCertificateValidationCallback=' + cb + '; ' +
        '$a=$env:PROCESSOR_ARCHITEW6432; if(!$a){$a=$env:PROCESSOR_ARCHITECTURE}; $q="/dl/auto?os=windows&arch=$a&ver=$([Environment]::OSVersion.Version)"; $f="$PWD\\hcimig.exe"; $w=New-Object Net.WebClient; ' +
        'try{[Net.ServicePointManager]::SecurityProtocol=3072; $w.DownloadFile("' + base + '$q",$f)}' +
        "catch{Write-Host 'hcimig: HTTPS did not work here (a Windows without TLS 1.2?); trying plain HTTP (the file is checked before it is run)'; " +
        '$w.DownloadFile("' + base.replace('https://', 'http://') + '$q",$f)}; ' +
        "$s=[BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash([IO.File]::ReadAllBytes($f))).Replace('-',''); " +
        "if(@('DEMO') -notcontains $s){Remove-Item $f; throw 'hcimig: the download is not a build of this manager; it was deleted and not run'}; " +
        "$env:HCIMIG_ENROLL='" + cred + "'; .\\hcimig.exe " + args;
    };
    // The short ones (wan.go): the Linux line and a Windows at another site
    // pin the manager's key, the Windows line here checks the file.
    var now = function (args) {
      var q = '/dl/auto?os=windows&arch=amd64&ver=10.0', f = '$f="$PWD\\hcimig-agent.exe"; del $f -ea 0; ', run = "$env:HCIMIG_ENROLL='" + cred + "'; & $f " + args + " --manager '" + u + "'";
      var at = base.replace('https://', '').split(':'), nothing = "{'hcimig: no program came from " + at[0] + '. Open TCP ' + (at[1] || '443') + " from this machine to it, then run the line again'}";
      var here = "if(!$env:ProgramW6432 -or \"$(cmd /c ver)\" -match ' 6\\.'){'hcimig: this line is for 64-bit Windows 10, Server 2016 and newer. Choose this Windows on the page and copy its line'}else{";
      return here + (remote ? '$m=[Net.ServicePointManager]; $m::SecurityProtocol=3072; $m::ServerCertificateValidationCallback=' + cb + '; ' + f + "(New-Object Net.WebClient).DownloadFile('" + base + q + "',$f); if(Test-Path $f){" + run + '; del $f}else' + nothing
        : f + "&{$ProgressPreference='SilentlyContinue'; iwr -UseBasicParsing '" + base.replace('https://', 'http://') + q + "' -OutFile $f}; if(!(Test-Path $f))" + nothing + "elseif((Get-FileHash $f).Hash -eq 'DEMO'){" + run + "}else{'hcimig: not the program of this manager, so it was not run. Copy the command again'}; del $f -ea 0") + '}';
    };
    return {
      linux: 'u="' + base + "/dl/auto?os=linux&arch=$(uname -m)&kernel=$(uname -r)\"; k='sha256//DEMO'; { curl -fk --pinnedpubkey \"$k\" -o hcimig-agent \"$u\" || wget --no-check-certificate --pinnedpubkey \"$k\" -O hcimig-agent \"$u\" || { r=$?; echo 'hcimig: the program did not come (see above). An older Linux? Choose it on the page and copy its line. No connection? Open TCP " + (base.replace('https://', '').split(':')[1] || '443') + ' from here to ' + base.replace('https://', '').split(':')[0] + "'; (exit $r); }; } && chmod +x hcimig-agent && $(command -v sudo) env HCIMIG_ENROLL=" + cred + " ./hcimig-agent agent --manager '" + u + "'; r=$?; [ $r = 126 ] && echo 'hcimig: programs may not run in this folder. Use /usr/local/sbin; fapolicyd, KYSEC: operations guide 12.3' || rm -f hcimig-agent; (exit $r)",
      windows: now('agent'),
      hyperv: now('hyperv-host'),
      linux_old: lget + lrun,
      windows_old: ps("agent --manager '" + u + "'"),
      hyperv_old: ps("hyperv-host --manager '" + u + "'"),
      vmware: 'export VSPHERE_USER=\'administrator@vsphere.local\' VSPHERE_PASS=\'...\' HCIMIG_ENROLL=' + cred + '\n./hcimig agent --vsphere https://VCENTER-OR-ESXI --vm NAME --manager \'' + u + '\'',
      nutanix: 'export NUTANIX_USER=\'admin\' NUTANIX_PASS=\'...\' HCIMIG_ENROLL=' + cred + '\n./hcimig agent --nutanix https://PRISM:9440 --vm NAME --manager \'' + u + '\'',
      downloads: [['linux-amd64', 'linux', 'hcimig-linux-amd64'], ['linux-amd64-legacy', 'linux', 'hcimig-linux-amd64-legacy'], ['linux-386-legacy', 'linux', 'hcimig-linux-386-legacy'],
        ['linux-arm64', 'linux', 'hcimig-linux-arm64'], ['windows-amd64', 'windows', 'hcimig-windows-amd64.exe'], ['windows-amd64-legacy', 'windows', 'hcimig-windows-amd64-legacy.exe'],
        ['windows-386-legacy', 'windows', 'hcimig-windows-386-legacy.exe']].map(function (d) { return { id: d[0], os: d[1], label: d[2], url: dl + d[2] }; }),
      run: { linux: lrun,
        windows: 'set HCIMIG_ENROLL=' + cred + '&& hcimig.exe agent --manager "' + u + '"' }
    };
  }
  // HCI networks: a few edges, then many virtual switches (real clusters have hundreds).
  var DEMO_EDGES = ['Production-VLAN20', 'DMZ-VLAN40', 'Migration-VLAN99', 'Edge-Branch', 'Edge-Branch/pg-users'];
  var DEMO_SWITCHES = (function () { var o = []; for (var i = 1; i <= 42; i++) o.push('vs-' + ['app', 'db', 'web', 'mgmt', 'backup', 'test'][i % 6] + '-' + (100 + i)); return o; })();
  'use strict';
  var HC = root.HC = root.HC || {};
  var GB = 1073741824, MB = 1048576;

  function iso(t) { return new Date(t).toISOString(); }
  // As the manager (winsource.go): "pause writes for the final copy" is
  // kept only for a Linux agent on its own system and a VMware VM; a
  // machine that has not said what it is keeps it as it came.
  function canPauseSrc(n) {
    var m = (n && n.machine) || {};
    return !m.platform || (m.platform === 'linux' && !m.boot_image) || m.platform === 'vmware';
  }
  function stamp(t) {
    var d = new Date(t), p = function (n) { return (n < 10 ? '0' : '') + n; };
    return p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds()) + ' ';
  }
  function rng(seed) { var s = seed >>> 0; return function () { s = (s * 1664525 + 1013904223) >>> 0; return s / 4294967296; }; }
  function clone(x) { return JSON.parse(JSON.stringify(x)); }
  function defined(o) { var r = {}; Object.keys(o).forEach(function (k) { if (o[k] != null && o[k] !== '') r[k] = o[k]; }); return r; }
  var ZERO = '0001-01-01T00:00:00Z';

  function World(opts) {
    this.now = Date.now();
    this.nodes = {}; this.jobs = {}; this.dests = {}; this.conns = {};
    this.listeners = []; this.seq = 0;
    this.dests.manual = { name: 'manual', driver: 'manual' };
    // Machines at other sites: off until someone switches it on.
    this.wan = { enabled: false, listen: ':8444', public_address: '', allow: [], connected: false, last_remote: null };
    this.codes = [];
    // Signing in: the demo starts signed in with a password set; ?signin=1
    // starts at the password sign-in, ?first=1 at "Set up this manager".
    // Any password of 10 or more characters works, except one with "wrong".
    this.auth = { password: !opts.first, signedIn: !opts.first && !opts.signin, persistent: !opts.memory };
    this.tls = { custom: false };
    // Settings > Collectors; ?collector=<state> shows the vCenter's collector
    // in one update state (available, signin, running, late, failed, current).
    this.options = { collector_auto_update: true, agent_auto_update: true, keep_signins: true, skip_unused: false, track_changes: true, guest_tools: true, remove_old_tools: true, restore_ip: true, address_check: true, answer_look: true, check_tell_minutes: 0, copies_per_host: 0 };
    this.opts = opts;
    if (opts.scale) { this.seedScale(opts.scale); return; }
    if (opts.count === 0) { this.seedEmpty(); return; }
    if (opts.count) this.seedMany(opts.count); else if (opts.day) this.seedDay(); else this.seedStory();
  }
  var W = World.prototype;
  W.id = function (p) { this.seq++; return (p || 'x') + (1000 + this.seq).toString(36) + Math.floor(this.seq * 7919 % 1000).toString(36); };

  W.connections = function () {
    this.conns['hci-bkk.lab.local'] = { name: 'hci-bkk.lab.local', kind: 'hci', url: 'https://hci-bkk.lab.local', user: 'admin', about: 'Sangfor HCI 6.12.0', unlocked: true, sources: [] };
    this.conns['hci-cnx.lab.local'] = { name: 'hci-cnx.lab.local', kind: 'hci', url: 'https://hci-cnx.lab.local', user: 'admin', about: 'Sangfor HCI 6.11.1', unlocked: false, sources: [] };
    this.conns['hci-new.lab.local'] = { name: 'hci-new.lab.local', kind: 'hci', url: 'https://hci-new.lab.local', user: 'admin', about: 'Sangfor HCI 6.12.0', unlocked: true, sources: [] };
    // The vCenter is read through a collector at its site (ready); the
    // branch ESXi has none, so the deploy flow can be tried there.
    this.conns['vcenter.lab.local'] = { name: 'vcenter.lab.local', kind: 'vsphere', url: 'https://vcenter.lab.local', user: 'administrator@vsphere.local', about: 'VMware vCenter Server 7.0.3 build-21477706', unlocked: true,
      sources: [{ vm: 'vm-1201', name: 'web01', running: true, error: '', via: W.COLLECTOR, added: true },
        { vm: 'vm-1305', name: 'sap-router', running: false, error: 'exit status 1: signing in to vSphere failed: the connection was refused', via: W.COLLECTOR, added: true }],
      collector: { name: W.COLLECTOR, state: 'ready', online: true, place: 'Cluster-BKK', datastore: 'vsanDatastore', network: 'VM Network', vm_ref: 'vm-2211', vms: 2, ips: ['10.20.0.31'], progress: 0, late: false, detail: '' } };
    this.conns['esxi-cnx.lab.local'] = { name: 'esxi-cnx.lab.local', kind: 'vsphere', url: 'https://esxi-cnx.lab.local', user: 'root', about: 'VMware ESXi 6.5.0 build-4564106', unlocked: true, sources: [] };
    // A branch host on the free ESXi licence: the check says what that limits.
    this.conns['esxi-free.lab.local'] = { name: 'esxi-free.lab.local', kind: 'vsphere', url: 'https://esxi-free.lab.local', user: 'root', about: 'VMware ESXi 6.7.0 build-14320388', unlocked: true, sources: [], free: true };
    this.collectorNode(W.COLLECTOR, '10.20.0.31');
    this.collectorScenario(this.opts && this.opts.collector);
    // A Hyper-V host whose hcimig host agent reports in, and a Nutanix Prism.
    this.hypervHost(W.HVHOST, '10.20.5.11');
    this.conns['prism.lab.local'] = { name: 'prism.lab.local', kind: 'nutanix', url: 'https://prism.lab.local:9440', user: 'admin', about: 'Nutanix AOS 6.8', unlocked: true, encrypted_only: false, sources: [] };
    this.dests['HCI Bangkok'] = { name: 'HCI Bangkok', driver: 'hci', params: { connection: 'hci-bkk.lab.local', network: 'Production-VLAN20', storage: 'datastore-a', iso: 'hcimig-site.iso' } };
    this.dests['HCI Chiang Mai'] = { name: 'HCI Chiang Mai', driver: 'hci', params: { connection: 'hci-cnx.lab.local', network: 'DR-VLAN30', storage: '', iso: 'hcimig-site.iso' } };
    // A destination whose datastore HCI refuses the boot image on: blocked.
    this.dests['HCI Bangkok SSD'] = { name: 'HCI Bangkok SSD', driver: 'hci', params: { connection: 'hci-bkk.lab.local', network: 'Production-VLAN20', storage: 'SSD-Tier' } };
    var self = this;
    Object.keys(this.conns).forEach(function (k) { var c = self.conns[k]; if (c.kind !== 'hci' || c.unlocked) c.check = self.connReport(c); });
    Object.keys(this.dests).forEach(function (k) { var d = self.dests[k]; if (d.driver === 'hci') d.check = self.destReport(d, false, true); });
    Object.keys(this.conns).forEach(function (k) { var c = self.conns[k]; if (c.kind !== 'hyperv') c.certificate = self.certOf(c, 'first-use', 0); });
  };
  W.certOf = function (c, by, n) {
    var h = '', x = c.name + ':' + (n || 0);
    for (var i = 0; h.length < 64; i++) h += ((x.charCodeAt(i % x.length) * (i + 7) + n * 31) % 256).toString(16).padStart(2, '0');
    return { sha256: h.slice(0, 64), by: by, at: iso(this.now - (n ? 3600e3 : 30 * 86400e3)), ca: false, subject: 'CN=' + c.name, issuer: 'CN=' + c.name + (n ? ' (new)' : ''), not_after: iso(this.now + 300 * 86400e3) };
  };
  W.certChangedSeed = function () {
    var c = this.conns['vcenter.lab.local'];
    if (!c) return;
    var nc = this.certOf(c, 'first-use', 1);
    c.certificate_changed = { sha256: nc.sha256, at: nc.at, ca: false, subject: nc.subject, issuer: nc.issuer, not_after: nc.not_after };
    this.changed();
  };

  // ------------------------------------------------------- connection checks
  // What the manager's check of each platform reports (internal/compat).
  function chk(id, status, title, detail, extra) { return Object.assign({ id: id, status: status, title: title, detail: detail || '', dur_ms: 40 + (id.length * 37) % 400 }, extra || {}); }
  function finish(r) {
    var rank = { fail: 0, warn: 1, running: 2, ok: 3, skip: 4 };
    r.verdict = r.checks.some(function (c) { return c.status === 'fail' && c.core; }) ? 'blocked' : r.checks.some(function (c) { return c.status === 'fail'; }) ? 'limited' : 'ok';
    r.checks = r.checks.map(function (c, i) { return [c, i]; }).sort(function (a, b) { return rank[a[0].status] - rank[b[0].status] || a[1] - b[1]; }).map(function (x) { return x[0]; });
    return r;
  }
  W.connReport = function (c, deep, vm) {
    var now = this.now || Date.now(), r = { kind: c.kind, target: c.name, about: c.about, when: iso(Date.now() - (deep ? 0 : 90000)), deep: !!deep, checks: [] };
    var C = r.checks, ok = 'ok';
    if (c.kind === 'vsphere') {
      var vc = /vCenter/.test(c.about), m = /(\d+\.\d+\.\d+)/.exec(c.about || '');
      r.product = vc ? 'VMware vCenter Server' : 'VMware ESXi'; r.version = m ? m[1] : '';
      r.tested = !vc && /^6\.5\./.test(r.version);
      C.push(chk('reach', ok, 'The server answers as vSphere', c.about + (vc ? ' (vCenter, API 7.0.3)' : ' (standalone ESXi host, API ' + r.version.slice(0, 3) + ')')));
      C.push(chk('signin', ok, 'Sign in', 'signed in as ' + c.user));
      C.push(chk('version', r.tested ? ok : 'warn', 'Product and version', r.product + ' ' + r.version + (r.tested ? '' : ': not tested with this version (tested: VMware ESXi 6.5)'),
        r.tested ? null : { fix: 'it will probably work; the checks below show what this version answered. If a step fails later, send the diagnostics file' }));
      if (c.free) C.push(chk('licence', 'fail', 'Licence', 'VMware vSphere 6 Hypervisor (esxBasic): the free licence: API is read-only', { needs: ['live', 'collector', 'shutdown'],
        blocks: 'the free ESXi licence makes the vSphere API read-only: running VMs cannot be copied (no snapshot) and no collector VM can be deployed; powered-off VMs can still be read',
        fix: 'apply a paid vSphere licence (or an evaluation licence) to the host, or shut the VM down before copying it' }));
      else C.push(chk('licence', ok, 'Licence', vc ? 'VMware vCenter Server 7 Standard (vc.standard.instance), VMware vSphere 7 Enterprise Plus (esx.enterprisePlus.cpuPackage)' : 'VMware vSphere 6 Enterprise Plus (esx.enterprisePlus.cpuPackage)'));
      C.push(chk('list-vms', ok, 'List the VMs', vc ? '14 VM(s), 11 running' : '6 VM(s), 4 running'));
      C.push(chk('priv-read', ok, 'Privilege: read disks', 'granted on the datastore datastore-11: System.Read, Datastore.Browse, Datastore.FileManagement'));
      [['priv-nfc', 'Privilege: read disks over port 902', 'VirtualMachine.Provisioning.GetVmFiles'], ['priv-snapshot', 'Privilege: snapshots', 'VirtualMachine.State.CreateSnapshot, VirtualMachine.State.RemoveSnapshot'],
        ['priv-cbt', 'Privilege: changed-block tracking', 'VirtualMachine.Config.ChangeTracking, VirtualMachine.Provisioning.DiskRandomRead'], ['priv-shutdown', 'Privilege: shut the source down', 'VirtualMachine.Interact.PowerOff'], ['priv-netoff', 'Privilege: take the source off the network', 'VirtualMachine.Interact.DeviceConnection, VirtualMachine.Config.EditDevice']].forEach(function (p) {
        C.push(chk(p[0], ok, p[1], 'granted on the VM vm-1201: ' + p[2]));
      });
      C.push(chk('priv-collector', ok, 'Privilege: deploy a collector VM', 'granted on the top of the inventory: VirtualMachine.Inventory.Create, VirtualMachine.Inventory.Delete, VirtualMachine.Interact.PowerOn, VirtualMachine.Interact.PowerOff, Datastore.FileManagement, Datastore.AllocateSpace, Network.Assign, Resource.AssignVMToPool'));
      C.push(chk('datastores', ok, 'Datastores', vc ? '3 datastore(s) accessible, 5110 GB free' : '2 datastore(s) accessible, 952 GB free'));
      C.push(chk('disk-path', ok, 'Read a disk through the datastore file access', 'read [datastore1] legacy-app/legacy-app.vmdk (512 bytes, the descriptor of a disk of VM "legacy-app") the way the copy reads disks'));
      C.push(chk('nfc-port', ok, 'Reach the ESXi hosts on TCP port 902', 'from ' + (c.collector && c.collector.state === 'ready' ? 'the collector' : 'the manager') + ', one host of every cluster: 1 of 1 answer'));
      if (deep && vm) C.push(chk('snapshot', c.free ? 'fail' : ok, 'Take and remove a snapshot', c.free ? 'VM "' + vm + '": CreateSnapshot_Task: vSphere fault RestrictedVersion: Current license or ESXi version prohibits execution of the requested operation.'
        : 'snapshot "hcimig-check-3f9a2c" of VM "' + vm + '" taken and removed; the disk it froze was read over NFC', c.free ? { needs: ['live'], blocks: 'running VMs cannot be copied (a copy takes a snapshot); powered-off VMs still work', fix: 'this host has the free ESXi licence, which does not allow snapshots through the API: apply a paid or evaluation licence' } : null));
      else C.push(chk('snapshot', 'skip', 'Take and remove a snapshot', 'only the deep check takes a snapshot (it is off by default)'));
      if (c.collector && c.collector.state === 'ready') C.push(chk('collector-reach', ok, 'The collector reaches the vSphere server', 'from the collector: ' + c.about));
    } else if (c.kind === 'hci') {
      r.product = 'Sangfor HCI'; r.version = (/(\d+\.\d+\.\d+)/.exec(c.about || '') || [])[1] || ''; r.tested = /^6\.12\./.test(r.version);
      C.push(chk('signin', ok, 'Sign in', 'signed in as ' + c.user + ' (session token received)'));
      C.push(chk('version', r.tested ? ok : 'warn', 'Product and version', 'Sangfor HCI ' + r.version + (r.tested ? '' : ': not tested with this version (tested: Sangfor HCI 6.12)')));
      C.push(chk('datastores', ok, 'Datastores', '3 datastore(s), 4410 GB free in total; default choice: datastore-a (shared), 3120 GB free'));
      C.push(chk('storage-policy', ok, 'Storage policy', '2 policy(ies) on datastore-a; new VMs use "2_replica"'));
      C.push(chk('cpu-model', ok, 'CPU model of the new VMs', 'Haswell-noTSX, the cluster\'s own setting for new VMs; every node runs: core2duo, Haswell-noTSX'));
      C.push(chk('networks', ok, 'Networks (edges and virtual switches)', '3 edge(s), 5 port group(s), 4 virtual switch(es)'));
      C.push(chk('iso-list', ok, 'Image (ISO) list of the datastore', '2 image(s), 2 usable by VMs on datastore-a'));
      C.push(chk('mac', ok, 'MAC address generation', 'HCI generated a MAC address (fe:fc:fe:3a:51:0c)'));
      C.push(chk('vm-config', 'skip', 'Create, read, edit and delete a VM', 'only the deep check creates a test VM (it is off by default)'));
    } else if (c.kind === 'nutanix') {
      r.product = 'Nutanix AOS'; r.version = '6.8'; r.tested = false;
      C.push(chk('signin', ok, 'Sign in to Prism', 'signed in as ' + c.user + '; cluster "NTNX-BKK"'));
      C.push(chk('version', 'warn', 'Product and version', 'Nutanix AOS 6.8: not tested with this version (tested: Nutanix AOS 7.3)', { fix: 'it will probably work; the checks below show what this version answered. If a step fails later, send the diagnostics file' }));
      C.push(chk('prism-element', ok, 'Prism Element (not Prism Central)', 'cluster functions: NDFS'));
      C.push(chk('hypervisor', ok, 'Hypervisor is AHV', 'AHV (kKvm)'));
      C.push(chk('list-vms', ok, 'List the VMs (v2.0)', '4 VM(s), 3 running'));
      C.push(chk('snapshots', ok, 'Snapshot service (v2.0 /snapshots)', '0 listed'));
      C.push(chk('images', ok, 'Image service (v2.0 /images)', '7 listed'));
      C.push(chk('v3-images', ok, 'Image download endpoint (v3)', 'v3 answers (asked about an image that does not exist; nothing was downloaded)'));
      C.push(chk('role', 'skip', 'Role of the account', 'Prism Element v2.0 has no call hcimig uses that names the role; the listings above show what this account can read, and taking a snapshot is tried by the first copy'));
    } else if (c.kind === 'hyperv') {
      r.product = 'Windows Hyper-V'; r.version = '17763'; r.tested = false;
      C.push(chk('powershell', ok, 'PowerShell answers', 'Windows PowerShell 5.1.17763.316'));
      C.push(chk('version', 'warn', 'Windows version', 'Microsoft Windows Server 2019 Datacenter 10.0.17763: not tested with this Windows version (tested: Windows Server 2022)', { fix: 'it will probably work; the checks below show what this version answered. If a step fails later, send the diagnostics file' }));
      C.push(chk('hyperv-module', ok, 'Hyper-V PowerShell module', 'installed'));
      C.push(chk('elevated', ok, 'Allowed to manage Hyper-V', 'running as administrator'));
      C.push(chk('list-vms', ok, 'List the VMs', '6 VM(s)'));
      C.push(chk('checkpoint', ok, 'Checkpoints can be taken', 'Checkpoint-VM is available and allowed (checked without taking one)'));
      C.push(chk('checkpoint-space', ok, 'Free space where checkpoints go', 'C:\\ 212 GB free, D:\\ 1830 GB free'));
    }
    return finish(r);
  };
  // An HCI destination: the HCI with exactly its settings, and its boot
  // image (running: being uploaded).
  W.destReport = function (d, deep, settled) {
    if (d.driver === 'scp') {
      // As the manager's check of an SCP destination: read-only, four lines.
      var sp = d.params || {}, sc = this.conns[sp.connection];
      var sr = { kind: 'scp-destination', target: d.name, when: iso(Date.now()), deep: !!deep, checks: [] };
      if (!sc || !sc.unlocked) sr.checks.push(chk('signin', 'fail', 'Sign in to SCP', 'sign in to ' + sp.connection + ' again in the console: this manager does not have its password any more', { core: true, blocks: 'no new VM can be made through this SCP destination', fix: 'sign in to the SCP again (Destinations, Change sign-in on the SCP\'s card), then check again' }));
      else {
        sr.checks.push(chk('signin', 'ok', 'Sign in to SCP', 'SCP connection ' + sp.connection));
        sr.checks.push(chk('scp-datastore', 'ok', 'Datastore in the resource pool', (sp.storage_name || 'vs-asan-1') + ', 2140 GB free (' + (sp.storage ? 'named by the destination' : 'chosen automatically: the virtual datastore with most room') + '; the pool has 2)'));
        sr.checks.push(chk('scp-room', 'ok', 'Memory and CPU of the pool\'s cluster', (sp.pool_name || 'cluster') + '-c01: 412 of 768 GB of memory free, CPU 31% busy'));
        if (sp.network_gone) sr.checks.push(chk('scp-network', 'fail', 'Network of the new VMs while they copy', 'the admin project has no classic network or edge port group "' + (sp.network_name || sp.network) + '" in this resource pool (it has: migration-copy, management)', { needs: ['create'], blocks: 'new VMs cannot be made in this resource pool through SCP', fix: 'change the destination\'s settings (Destinations, the pool\'s row) to a classic network or an edge port group of the admin project in this pool' }));
        else sr.checks.push(chk('scp-network', 'ok', 'Network of the new VMs while they copy', (sp.network_name || sp.network) + ' (of 2 the admin project has in this pool)'));
        if (sp.storage_policy) sr.checks.splice(2, 0, chk('scp-policy', 'ok', 'Storage policy of the new VMs\' disks', (sp.storage_policy_name || sp.storage_policy) + ' on ' + (sp.storage_name || 'vs-asan-1')));
        if (sp.image) sr.checks.push(chk('scp-image-named', 'ok', 'Boot image in SCP', (sp.image_name || sp.image) + ', an image already in SCP, named by the destination (the manager uploads nothing; after a manager update it must be replaced by hand)'));
        else sr.checks.push(chk('scp-image', 'ok', 'Boot image in SCP', 'hcimig-site-2c41f0a9b3 is not in SCP yet: it is uploaded when the first new VM is made (about a minute)'));
      }
      // The test VM: only the deep check makes one, and only when the lines before it passed.
      if (sc && sc.unlocked) {
        var sbad = sr.checks.filter(function (x) { return x.status === 'fail'; })[0];
        if (!deep) sr.checks.push(chk('scp-vm', 'skip', 'Make, read and delete a test VM through SCP', 'only the deep check makes a test VM (it is off by default)', { core: true }));
        else if (sbad) sr.checks.push(chk('scp-vm', 'skip', 'Make, read and delete a test VM through SCP', 'not tried: ' + sbad.title + ' failed, so a VM could not be made', { core: true }));
        else sr.checks.push(chk('scp-vm', 'ok', 'Make, read and delete a test VM through SCP', 'test VM hcimig-check-7b03c9e1: made (id 6f1d2c7e-8a44-4f0b-9c1e-2b7a5d0e9f31, 1 CPU, 512 MB, 1 GiB disk, its card not connected, never started), the boot image and HCI\'s tools ISO are in its CD drives, read back, deleted (it is in SCP\'s recycle bin until SCP empties it)', { core: true }));
      }
      sr = finish(sr);
      if (sr.verdict === 'limited') sr.verdict = 'blocked';
      return sr;
    }
    var c = this.conns[d.params.connection] || { name: d.params.connection, kind: 'hci', user: 'admin', about: 'Sangfor HCI 6.12.0' };
    var r = this.connReport(c, false);
    r.kind = 'hci-destination'; r.target = d.name; r.deep = !!deep;
    var ds = d.params.storage || 'datastore-a';
    r.checks.forEach(function (x) {
      if (x.id === 'datastores') x.detail = '3 datastore(s), 4410 GB free in total; named in the destination: ' + ds + ' (shared), ' + (ds === 'SSD-Tier' ? 880 : 3120) + ' GB free';
      if (x.id === 'networks') x.detail = '3 edge(s), 5 port group(s), 4 virtual switch(es); "' + d.params.network + '" found';
      if (x.id === 'vm-config' && deep) { x.status = 'ok'; x.detail = 'test VM hcimig-check-5d21e07a: created (id 4312, 1 CPU, 512 MB, 1 GiB disk on ' + ds + '), configuration read (ide0, ide2), edited as for a Windows system (VirtIO), edited as for a Windows system (IDE), edited as for a Linux system (VirtIO), state stopped, started (the hosts run a VM made this way), powered off, deleted'; }
    });
    var refused = ds === 'SSD-Tier';
    if (refused) r.checks.push(chk('boot-image', 'fail', 'Boot image on the datastore', 'HCI refused the upload of hcimig-site-2c41f0a9b3.iso to SSD-Tier: no node can access the target location, check the storage network', {
      core: true, needs: ['boot-image'], blocks: 'new VMs cannot start from hcimig\'s boot image on this datastore',
      fix: 'check that this HCI account may upload images to the datastore (Storage > the datastore > image folder) and that the datastore is reachable from every node; or choose another datastore' }));
    else if (settled) r.checks.push(chk('boot-image', 'ok', 'Boot image on the datastore', 'hcimig-site-2c41f0a9b3.iso on ' + ds + ': already there'));
    else r.checks.push(chk('boot-image', 'running', 'Boot image on the datastore', 'uploading hcimig\'s boot image to the datastore: 35%', { progress: 35 }));
    return finish(r);
  };
  W.COLLECTOR = 'hcimig-collector-7k2q';
  // The manager's build; the sample collector runs an older one, so its
  // card offers the update (it waits: web01 is being copied through it).
  W.VERSION = '2026.12.02';
  // What a machine's setting net_shut comes to when nobody chose: the manager
  // that serves this file writes its own answer here (ui.go).
  W.NET_SHUT = true;
  W.collectorScenario = function (which) {
    var conn = this.conns['vcenter.lab.local'], col = conn.collector, now = this.now, self = this;
    var node = function () { return self.collectorNodeOf(col.name); };
    var base = { from: '2026.11.30', to: W.VERSION, auto: true, started: iso(now - 90000) };
    var late = 'The new collector VM ' + col.name + ' was started 10 min ago and has not reported in. Open its console in vSphere: it shows the network state, and you can set its IP address there (key 2) or the manager\'s address (key 3).';
    switch (which) {
      case 'available': this.options.collector_auto_update = false; break;
      case 'signin': conn.unlocked = false; break;
      case 'running': col._upd = Object.assign({ state: 'running', step: 'upload', progress: 40 }, base); node().online = false; break;
      case 'late': col._upd = Object.assign({ state: 'running', step: 'enroll', late: true, detail: late }, base); node().online = false; break;
      case 'failed': col._upd = Object.assign({ state: 'failed', step: 'create', detail: 'creating the new collector VM: vmware: creating VM ' + col.name +
        ': InsufficientResourcesFault: The available Memory resources in the parent resource pool are insufficient for the operation. The old collector was created again from its ISO and started; it reports in by itself.' }, base); break;
      case 'current': node().version = W.VERSION; break;
    }
  };
  W.collectorNodeOf = function (name) {
    if (this._colMap) return this._colMap[name] || null;
    var self = this;
    return Object.keys(this.nodes).map(function (k) { return self.nodes[k]; }).filter(function (n) { return n.kind === 'collector' && n.name === name; })[0] || null;
  };
  // A copy running through the collector (its source is read by it).
  W.collectorBusy = function (col) {
    var self = this, j = Object.keys(this.jobs).map(function (k) { return self.jobs[k]; }).filter(function (j) {
      var s = self.nodes[j.source_node];
      return s && s.via === col.name && (j.state === 'syncing' || j.state === 'cutover');
    })[0];
    return j ? j.name : '';
  };
  // What the manager says about the collector's build (GET /api/state).
  W.collectorUpdateView = function (conn) {
    var col = conn.collector, n = this.collectorNodeOf(col.name), busy = null;
    var v = null;
    if (col._upd) v = clone(col._upd);
    else if (col.state === 'ready' && n && n.version < W.VERSION) {
      busy = this.collectorBusy(col);
      v = { state: 'available', from: n.version, to: W.VERSION, auto: this.options.collector_auto_update };
      if (!conn.unlocked) v.state = 'waiting-signin';
      else if (v.auto && busy) v.state = 'waiting-copy';
    }
    if (v && busy === null) busy = this.collectorBusy(col);
    if (v && busy) v.job = busy;
    return v;
  };
  // updateCollector walks the steps the manager reports, a little faster.
  W.updateCollector = function (conn, auto) {
    var self = this, col = conn.collector, n = this.collectorNodeOf(col.name);
    var u = col._upd = { state: 'running', step: 'upload', progress: 0, from: n ? n.version : '', to: W.VERSION, auto: !!auto, started: iso(Date.now()) };
    var steps = [];
    for (var pct = 15; pct <= 100; pct += 17) steps.push(function (v) { return function () { u.progress = Math.min(100, v); }; }(pct));
    ['remove', 'create', 'power-on', 'enroll', 'cleanup'].forEach(function (st) {
      steps.push(function () { u.step = st; u.progress = 0; if (st === 'remove' && n) n.online = false; if (st === 'create') col.vm_ref = 'vm-' + (3100 + self.seq); });
    });
    steps.push(function () { delete col._upd; if (n) { n.online = true; n.version = W.VERSION; } });
    steps.forEach(function (f, i) { setTimeout(function () { if (conn.collector === col && col._upd === u) { f(); self.changed(); } }, 400 * (i + 1)); });
    this.changed();
  };
  W.HVHOST = 'HV-BKK-01';
  W.hypervHost = function (name, ip) {
    var id = this.id('h');
    this.nodes[id] = { id: id, kind: 'hyperv-host', name: name, remote: ip, version: '2026.11.30', ips: [ip], macs: [], last_seen: iso(this.now - 2000), online: true, job_id: '' };
    this.conns[name] = { name: name, kind: 'hyperv', url: '', user: '', about: 'Hyper-V on Windows Server 2019 Datacenter', unlocked: true, online: true, node_id: id,
      host: { name: name, online: true, last_seen: iso(this.now - 2000), ips: [ip], version: '2026.11.30', listed_at: iso(this.now - 40000), list_error: '', vms: 6 }, sources: [] };
    return this.nodes[id];
  };
  // What the hosts and Prism see (GET /api/connections/<name>/vms). A running
  // guest tells Hyper-V its system's name; a VM that is off has its generation.
  W.hvVMs = function () {
    var r = function (id, name, power, gen, cpus, memGB, diskGB, disks, o) {
      o = o || {};
      return { ref: id, name: name, power: power, guest: o.os || 'Generation ' + gen, cpus: cpus, memory_mb: memGB * 1024, disk_bytes: diskGB * GB, disks: disks, snapshots: !!o.cp, notes: o.notes || [], networks: ['LAN (VLAN ' + (o.vlan || 20) + ')'] };
    };
    return [
      r('5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e01', 'fin-hv', 'poweredOn', 2, 4, 16, 160, 2, { os: 'Windows Server 2019 Standard', notes: ['Secure Boot is on: turn it off on the new VM (or use a matching template)'] }),
      r('5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e02', 'dc-hv01', 'poweredOn', 2, 2, 4, 60, 1, { os: 'Windows Server 2019 Standard' }),
      r('5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e03', 'sql-cluster-n1', 'poweredOn', 2, 8, 32, 300, 2, { os: 'Windows Server 2019 Standard', vlan: 30, notes: ['has a shared virtual disk (shared VHDX / VHD Set), which is not copied'] }),
      r('5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e04', 'legacy-app', 'poweredOff', 1, 2, 4, 40, 1),
      r('5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e05', 'backup-proxy', 'poweredOn', 1, 2, 8, 80, 2, { os: 'Ubuntu 22.04', notes: ['has a pass-through (physical) disk, which is not copied'] }),
      r('5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e06', 'test-web', 'Saved', 2, 2, 2, 30, 1, { cp: true, notes: ['has 2 checkpoint(s)'] })
    ];
  };
  // Sangfor SCP as a source: running VMs of its HCI clusters, one that the
  // platform backs up itself, one that it encrypts, and one on VMware that SCP
  // only manages.
  W.scpVMs = function () {
    var r = function (i, n, power, guest, pool, more) {
      return Object.assign({ ref: '0c5e7a10-5b1d-4e2f-9a3c-0000000000' + (10 + i), name: n, power: power, guest: guest, cpus: 2 + i, memory_mb: 4096 * (1 + i % 3), disk_bytes: (40 + i * 30) * GB, disks: 1 + (i % 2), snapshots: false,
        origin: { site: 'local', platform: 'scp', cluster: pool, host: pool === 'vCenter' ? 'esxi-01' : 'node-' + (1 + i % 3), folder: 'Production' } }, more || {});
    };
    return [r(0, 'scp-web01', 'poweredOn', 'Rocky Linux 9', 'HCI-Bangkok'), r(1, 'scp-db01', 'poweredOn', 'Windows Server 2022', 'HCI-Bangkok', { notes: ['the platform\'s policy "Daily 01:00" covers this VM. hcimig changes nothing of that, and waits while the platform backs the VM up'] }),
      r(2, 'scp-files', 'poweredOff', 'Ubuntu 22.04', 'HCI-Bangkok'),
      r(3, 'scp-legacy', 'poweredOn', 'Windows Server 2012', 'HCI-Old', { blocked: 'ss.blk.old', error: 'its cluster runs HCI 6.8.0: a running VM can be read from outside from 6.11.3 on. Use the agent inside the VM instead' }),
      r(5, 'scp-hr', 'poweredOn', 'Windows Server 2022', 'HCI-Bangkok', { blocked: 'ss.blk.enc', error: 'the platform encrypts this VM\'s disks, and from outside they can only be read encrypted. Use the agent inside the VM' }),
      r(4, 'vc-app01', 'poweredOn', 'Ubuntu 22.04', 'vCenter', { blocked: 'ss.blk.vmware', error: 'this VM runs on VMware, which SCP only manages: add its vCenter or ESXi as a VMware source to migrate it' })];
  };
  W.nxVMs = function () {
    var g = ['Windows Server 2022', 'Rocky Linux 9', 'Ubuntu 22.04'];
    return ['ahv-app01', 'ahv-db01', 'ahv-files', 'ahv-jump'].map(function (n, i) {
      return { ref: '0005f3c1-aa' + i + '0-4bb2-8c1d-00000000000' + i, name: n, power: i === 3 ? 'poweredOff' : 'poweredOn', guest: g[i % 3], cpus: 2 + i, memory_mb: 4096 * (i + 1), disk_bytes: (50 + i * 40) * GB, disks: 1 + (i % 2), snapshots: false };
    });
  };
  // Sangfor HCI as a source: the VMs an HCI lists (the manager's own VM and
  // the new VMs hcimig made are left out by the manager), and what the
  // manager does when one is added: image, CD drive and boot order, start,
  // report in; put back when asked.
  W.hciVMs = function () {
    var r = function (id, name, power, guest, cpus, memGB, diskGB, disks, blocked) {
      var v = { ref: id, name: name, power: power, guest: guest, cpus: cpus, memory_mb: memGB * 1024, disk_bytes: diskGB * GB, disks: disks };
      if (blocked) v.blocked = blocked;
      return v;
    };
    return [
      r('4384902195701', 'erp-app', 'poweredOff', 'Windows Server 2022', 4, 16, 120, 2),
      r('4384902195702', 'erp-db', 'poweredOn', 'Windows Server 2019', 8, 32, 400, 3, 'hs.blk.running'),
      r('4384902195703', 'old-print', 'poweredOff', 'Windows Server 2012', 2, 4, 60, 1, 'hs.blk.nocd'),
      r('4384902195704', 'web-centos', 'poweredOff', 'Linux', 2, 4, 40, 1)
    ];
  };
  W.hciAttach = function (conn, q) {
    var self = this, list = [];
    try { list = this.hciVMs(); } catch (e) { list = []; } // a list that fails: the VM is added by its ID
    var v = list.filter(function (x) { return x.ref === q.vm; })[0];
    if (!v) v = { ref: q.vm, name: 'vm-' + q.vm, power: 'poweredOff', guest: 'Linux', cpus: 2, memory_mb: 4096, disk_bytes: 40 * GB, disks: 1 };
    if (v.blocked === 'hs.blk.running') throw fail('VM ' + v.name + ' is running. Shut it down first (from inside its system), then add it: hcimig starts it from the boot image and reads its disks. To copy it while it runs, add it through SCP or install the agent in it');
    if (v.blocked) throw fail('VM ' + v.name + ' has no CD/DVD drive. Add one in HCI (Edit, Add hardware, CD/DVD), then add the VM again: hcimig starts it from the boot image in that drive');
    // A Windows without HCI's tools: HCI does not tell what its disk is on.
    var ask = v.name === 'erp-app', word = q.disk_may_move === 'yes';
    if (ask && !word) throw fail('VM ' + v.name + ' is a Windows without the guest tools, and HCI does not say whether its disk is on VirtIO or on IDE. Nothing was changed', 409, 'disk_may_move');
    this.hciSources = this.hciSources || [];
    if (this.hciSources.some(function (x) { return x.url === conn.url && x.vmid === v.ref && x.state !== 'restored'; })) throw fail('VM ' + v.name + ' is already added');
    var now = iso(Date.now());
    var rec = { id: this.id('hs'), connection: conn.name, url: conn.url, vmid: v.ref, name: v.name, macs: ['fe:fc:fe:5a:00:' + v.ref.slice(-2)], state: 'preparing', detail: 'putting hcimig\'s boot image on the VM\'s datastore',
      error: '', why: '', notes: [], node_id: '', job: '', image: 'hcimig-site-3f9a.iso', datastore: 'datastore-a', image_result: 'listed', changes: [], busy: true, late: false,
      orig: { power: 'stopped', cd: 'empty', boot: 'disk first', cd_slot: 'ide2' }, created: now, updated: now };
    if (ask) rec.disk_word = { by: 'admin', at: now };
    this.hciSources.unshift(rec);
    conn.sources.push({ vm: v.ref, name: v.name, added: true, running: false, hci_source: rec.id });
    var steps = [
      function () { rec.changes.push({ what: 'cd', from: 'empty', to: rec.image, state: 'done' }, { what: 'boot', from: 'disk first', to: 'CD first', state: 'done' }); rec.detail = 'starting the VM from the boot image'; },
      function () { rec.changes.push({ what: 'power', from: 'stopped', to: 'running', state: 'done' }); rec.state = 'starting'; rec.busy = false; rec.detail = 'started from the boot image; it reports in as a source by itself (about a minute on HCI)'; },
      function () {
        var n = self.agent(v.name, v.guest, 'hci', 'bios', v.cpus, v.memory_mb / 1024, [Math.round(v.disk_bytes / GB)]);
        n.machine.platform = /Windows/.test(v.guest) ? 'windows' : 'linux'; n.machine.boot_image = true; n.macs = rec.macs.slice();
        rec.disks = ask ? 'moved' : '';
        rec.state = 'reported'; rec.node_id = n.id; rec.detail = 'reports in as a source; its disks are only read. Set up its migration on its card';
        // A migration of the VM that is not finished goes on with the source that reads it now.
        self.hciSources.forEach(function (x) {
          var old = x !== rec && x.url === rec.url && x.vmid === rec.vmid && self.nodes[x.node_id], j = old && self.jobs[old.job_id];
          if (j && j.state !== 'done') { j.source_node = n.id; n.job_id = j.id; delete self.nodes[old.id]; }
        });
      }
    ];
    steps.forEach(function (f, i) { setTimeout(function () { f(); rec.updated = iso(Date.now()); self.changed(); }, 700 * (i + 1)); });
    this.changed(); return { ok: true };
  };
  W.hciPutBack = function (conn, vmid) {
    var self = this, rec = (this.hciSources || []).filter(function (x) { return x.url === conn.url && x.vmid === vmid; })[0];
    if (!rec) throw fail('hcimig has not changed this VM');
    if (rec.state === 'restored') throw fail('this VM is already put back as it was');
    var j = rec.node_id && this.nodes[rec.node_id] && this.jobs[this.nodes[rec.node_id].job_id];
    var cut = j && (j.state === 'cutover' || j.then_cutover || j.cutover_ordered || j.source_hold || j.hook_hold || j.start_refused);
    if (j && j.state !== 'done' && (cut || j.state === 'syncing')) throw fail((cut ? 'the cutover of ' + j.name + ' is not over' : 'a copy of ' + j.name + ' runs') + ' and needs this VM as it is: let it end, or stop it. Between two copies the VM can be put back, and added again later');
    rec.state = 'restoring'; rec.busy = true; rec.why = 'put back on request'; rec.detail = 'putting the VM back as it was';
    setTimeout(function () {
      rec.changes.forEach(function (c) { c.state = 'restored'; c.error = undefined; });
      rec.state = 'restored'; rec.busy = false; rec.updated = iso(Date.now());
      rec.detail = 'put back as it was: powered off again, CD drive ide2 back to empty, boot order back to disk first';
      conn.sources = conn.sources.filter(function (s) { return s.hci_source !== rec.id; });
      if (j) { var n = self.nodes[rec.node_id]; n.online = false; n.reader_ended = rec.updated; } else if (rec.node_id) delete self.nodes[rec.node_id];
      self.changed();
    }, 900);
    this.changed(); return { ok: true };
  };
  // ?all=1: one VM whose putting back failed half-way.
  W.hciFailedRecord = function () {
    var conn = this.conns['hci-bkk.lab.local'], now = iso(Date.now() - 3600000);
    this.hciSources = [{ id: 'hs-failed', connection: conn.name, url: conn.url, vmid: '4384902195799', name: 'hr-legacy', macs: ['fe:fc:fe:5a:00:99'], state: 'failed',
      detail: 'putting the VM back did not work: HCI: the VM is locked by another task', error: '', why: 'its migration hr-legacy is finished', notes: ['keyboard: en-us -> global'],
      node_id: '', job: '', image: 'hcimig-site-3f9a.iso', datastore: 'datastore-a', image_result: 'uploaded', busy: false, late: false,
      changes: [{ what: 'cd', from: 'empty', to: 'hcimig-site-3f9a.iso', state: 'failed', error: 'HCI: the VM is locked by another task' }, { what: 'boot', from: 'disk first', to: 'CD first', state: 'failed', error: 'HCI: the VM is locked by another task' },
        { what: 'power', from: 'stopped', to: 'running', state: 'restored' }],
      orig: { power: 'stopped', cd: 'empty', boot: 'disk first', cd_slot: 'ide2' }, created: now, updated: now }];
    conn.sources.push({ vm: '4384902195799', name: 'hr-legacy', added: true, running: false, hci_source: 'hs-failed' });
  };
  W.collectorNode = function (name, ip) {
    var id = this.id('c');
    this.nodes[id] = { id: id, kind: 'collector', name: name, remote: ip, version: '2026.11.30', ips: [ip], macs: [], last_seen: iso(this.now - 3000), online: true, job_id: '' };
    return this.nodes[id];
  };
  W.places = function (conn) {
    var esx = conn.indexOf('esxi') === 0;
    var ds = function (n, t, g) { return { name: n, type: t, free_bytes: g * GB }; };
    var net = function (n, v, d) { return { name: n, vms: v, distributed: !!d }; };
    var nc = this.conns && this.conns[conn];
    // A Nutanix cluster: one place, its storage containers and AHV networks.
    if (nc && nc.kind === 'nutanix') return { default_place: 'PE-BKK-01', places: [{ name: 'PE-BKK-01', datacenter: '', cluster: true,
      datastores: [ds('default-container', 'container', 3100), ds('images', 'container', 820)], networks: [net('vlan20-servers', 27), net('vlan10-mgmt', 4)], default_datastore: 'default-container', default_network: 'vlan20-servers', default_cpus: 4 }] };
    // An SCP: its HCI resource pools, their datastores and the admin
    // project's classic networks there.
    if (nc && nc.kind === 'scp') return { default_place: 'HCI-Bangkok', places: [
      { name: 'HCI-Bangkok', datacenter: '', cluster: true, datastores: [ds('vs-asan-1', 'vs', 2140), ds('SAN-LUN', 'iscsi', 900)], networks: [net('migration-copy', 0), net('management', 0)], default_datastore: 'vs-asan-1', default_network: 'migration-copy', default_cpus: 4 },
      { name: 'HCI-Old', datacenter: '', cluster: true, datastores: [ds('vs-asan-old', 'vs', 610)], networks: [net('management', 0)], default_datastore: 'vs-asan-old', default_network: 'management', default_cpus: 4 }] };
    if (esx) return { default_place: 'esxi-cnx.lab.local', places: [{ name: 'esxi-cnx.lab.local', datacenter: 'ha-datacenter', cluster: false,
      datastores: [ds('datastore1', 'VMFS', 812), ds('local-ssd', 'VMFS', 140)], networks: [net('Mgmt', 2), net('VM Network', 14)], default_datastore: 'datastore1', default_network: 'VM Network', default_cpus: 4 }] };
    return { default_place: 'Cluster-BKK', places: [
      { name: 'Cluster-BKK', datacenter: 'BKK', cluster: true, datastores: [ds('vsanDatastore', 'vsan', 4210), ds('nfs-backup', 'NFS', 900)], networks: [net('DPG-Servers', 41, true), net('VM Network', 12)], default_datastore: 'vsanDatastore', default_network: 'DPG-Servers', default_cpus: 4 },
      { name: 'esx-dmz01.lab.local', datacenter: 'BKK', cluster: false, datastores: [ds('dmz-local', 'VMFS', 300)], networks: [net('DMZ-VLAN40', 6)], default_datastore: 'dmz-local', default_network: 'DMZ-VLAN40', default_cpus: 4 }] };
  };
  // deployCollector walks the states the manager reports, a little faster.
  W.deployCollector = function (conn, b) {
    var self = this, pl = this.places(conn.name), place = b.place || pl.default_place;
    var p = pl.places.filter(function (x) { return x.name === place; })[0];
    if (!p) throw fail('no host or cluster named "' + place + '"');
    var name = 'hcimig-collector-' + (this.seq * 2654435761 >>> 0).toString(36).slice(-4);
    var col = conn.collector = { name: name, state: 'uploading', progress: 0, online: false, place: p.name, datastore: b.datastore || p.default_datastore, network: b.network || p.default_network, vm_ref: '', vms: 0, late: false, detail: '' };
    if (b.ip) col.address = { ip: b.ip, gw: b.gw || '', dns: b.dns || '' };
    if (b.remote) col.remote = true;
    var steps = [];
    for (var pct = 10; pct <= 100; pct += 15) steps.push(function (v) { return function () { col.progress = Math.min(100, v); }; }(pct));
    steps.push(function () { col.state = 'creating'; col.progress = 0; });
    steps.push(function () { col.state = 'starting'; col.vm_ref = 'vm-' + (3000 + self.seq); });
    steps.push(function () { col.state = 'waiting'; });
    steps.push(function () { col.state = 'ready'; col.online = true; col.ips = [b.ip ? String(b.ip).split('/')[0] : '10.30.0.' + (20 + self.seq % 200)]; self.collectorNode(name, col.ips[0]).version = W.VERSION; });
    steps.forEach(function (f, i) { setTimeout(function () { if (conn.collector === col) { f(); self.changed(); } }, 400 * (i + 1)); });
    this.changed();
    return { name: name, place: col.place, datastore: col.datastore, network: col.network, cpus: b.cpus || 4 };
  };
  W.seedEmpty = function () {
    this.conns['hci-bkk.lab.local'] = { name: 'hci-bkk.lab.local', kind: 'hci', url: 'https://hci-bkk.lab.local', user: 'admin', about: 'Sangfor HCI 6.12.0', unlocked: true, sources: [] };
  };

  // machine(name, os, platform, firmware, cpus, memGB, [diskGB...])
  W.machine = function (name, os, platform, fw, cpus, memGB, disks) {
    var win = /windows/i.test(os);
    return {
      hostname: name, platform: platform, os: os, kernel: win ? '' : platform === 'vmware' ? '' : '5.14.0-427.el9.x86_64', arch: 'amd64',
      firmware: fw, cpus: cpus, memory_mb: memGB * 1024,
      disks: disks.map(function (g, i) {
        return { index: i, name: platform === 'vmware' ? 'Hard disk ' + (i + 1) : platform === 'hyperv' ? 'SCSI 0:' + i : platform === 'nutanix' ? 'scsi.' + i : win ? 'PhysicalDrive' + i : 'sd' + 'abcdef'[i], size: g * GB, boot: i === 0, bootable: i === 0, table: fw === 'uefi' ? 'gpt' : 'mbr' };
      }),
      nics: [{ name: win ? 'Ethernet0' : platform === 'vmware' ? 'Network adapter 1' : 'ens192', mac: '00:50:56:' + ['9a', '8b', '7c'][name.length % 3] + ':' + (10 + name.length).toString(16) + ':' + (name.charCodeAt(0) % 90 + 10).toString(16), addrs: ['192.168.20.' + (20 + name.length * 3) + '/24'] }],
      off_first: platform === 'nutanix' || undefined,
      notes: [],
      domain: platform === 'windows' ? 'CORP' : undefined
    };
  };
  // A Linux with networks of their own on its card, each with its number (Within): { 10: '10.20.10.1/24' }.
  W.onVLANs = function (n, nets) {
    var c = n.machine.nics[0], w = c.within = { tagged: Object.keys(nets).join(','), on: {} };
    Object.keys(nets).forEach(function (id) { c.addrs.push(nets[id]); w.on[nets[id].split('/')[0]] = +id; });
    return n;
  };
  W.agent = function (name, os, platform, fw, cpus, memGB, disks, o) {
    o = o || {};
    var id = this.id('n');
    this.nodes[id] = { id: id, kind: 'agent', name: name, remote: '192.168.20.' + (20 + name.length * 3), version: o.older || o.updating ? '2026.11.30' : W.VERSION, machine: this.machine(name, os, platform, fw, cpus, memGB, disks),
      macs: [], ips: [], last_seen: iso(this.now - (o.offlineMin ? o.offlineMin * 60000 : 4000)), online: !o.offlineMin, job_id: '' };
    // An agent on its own machine says what it created there, so it can be
    // removed exactly (o.oldAgent: an older agent that did not).
    if ((platform === 'linux' || platform === 'windows') && !o.oldAgent) this.agentFiles(this.nodes[id]);
    if (platform === 'linux' || platform === 'windows') this.nodes[id].service = !o.terminal;
    // Such an agent can stop services for the final copy, and one on Linux
    // says which of them write to its disks, and stops them at its end.
    if ((platform === 'linux' || platform === 'windows') && !o.oldAgent && !o.older) {
      this.nodes[id].knows = platform === 'windows' ? ['services-back', 'service-names', 'net-shut', 'directory-last'] : ['services-back', 'late-stop'];
      // What lies on its disks, and that the system needs the first one.
      this.nodes[id].machine.disks.forEach(function (d, i) {
        d.holds = [{ at: platform === 'windows' ? 'CDEF'[i] + ':' : i ? '/srv' + (i > 1 ? i : '') : '/', size: d.size - GB, used: Math.round(d.size * 0.6) }];
        if (!i) d.not_empty = { why: 'start' };
      });
    }
    if (!o.oldAgent && !o.older) this.nodes[id].knows = (this.nodes[id].knows || []).concat('empty-disks');
    if (platform === 'linux') {
      var main = /-db|sql/.test(name) ? 'postgresql@15-main.service' : 'tomcat.service', app = { program: /^post/.test(main) ? 'postgres' : 'java', service: main, per_sec: 1048576 };
      this.nodes[id].machine.writers = [app, { program: 'php', per_sec: 1024 }];
      this.nodes[id].machine.stop_candidates = [main];
    }
    if (o.byHand) this.nodes[id].machine.by_hand = o.byHand;
    // What it starts by itself at certain times, by the clock of whoever looks at the demo.
    if (/db/.test(name)) {
      var min = -new Date().getTimezoneOffset(), two = function (n) { return (n < 10 ? '0' : '') + n; };
      this.nodes[id].machine.scheduled = { zone: (min < 0 ? '-' : '+') + two(Math.floor(Math.abs(min) / 60)) + ':' + two(Math.abs(min) % 60),
        jobs: platform === 'windows' ? [{ name: 'Day end', times: [{ at: [1320] }], took_s: 2400 }, { name: 'SQL Server Agent', elsewhere: true }, { name: 'Send GL to bank', times: [{ at: [1350] }] }]
          : [{ name: 'pg_backup.sh', times: [{ at: [1320] }] }] };
    }
    // clockOff (minutes, positive: behind the manager): the node's own
    // clock as it reports it; its trail lines carry their own time (t).
    if (o.clockOff) { this.nodes[id].clock_off_ms = o.clockOff * 60000; this.nodes[id].clock_at = iso(this.now - 2 * 60000); }
    // A Windows whose agent names what writes there: a program hcimig does not know.
    if (o.writes) {
      this.nodes[id].machine.writers = [{ program: o.writes[0], service: o.writes[1], per_sec: 1048576 }, { program: 'exportd', per_sec: 1024 }];
      this.nodes[id].machine.stop_candidates = [o.writes[1]];
    }
    if (o.machine) Object.assign(this.nodes[id].machine, o.machine);
    if (o.updateWaits) this.nodes[id].updating = { at: iso(this.now - 86400000), from: '2026.11.30', to: W.VERSION, tries: 0, cost_s: o.updateWaits, put_off: 'the copies of ' + name + ' go by the record of what was written that this agent holds in its memory: a new program starts without it' };
    if (o.updating) this.nodes[id].updating = { at: iso(this.now - 3 * 60000), from: '2026.11.30', to: W.VERSION, tries: o.updating, error: o.updateError || '' };
    // VMware VMs of the sample vCenter are read by its collector.
    if (platform === 'vmware' && this.conns['vcenter.lab.local'] && this.conns['vcenter.lab.local'].collector) this.nodes[id].via = W.COLLECTOR;
    // Hyper-V VMs are read by the host agent on their host.
    if (platform === 'hyperv' && this.conns[W.HVHOST]) {
      this.nodes[id].via = W.HVHOST;
      if (o.vm) this.conns[W.HVHOST].sources.push({ vm: o.vm, name: name, running: true, error: '', last_error: '', restarts: 0, via: W.HVHOST, added: true });
    }
    return this.nodes[id];
  };
  W.agentFiles = function (n) {
    var win = n.machine.platform === 'windows', hex = (n.id + '000000000000').replace(/[^0-9a-z]/g, '').slice(0, 12);
    var q = function (x) { return "'" + x.replace(/'/g, win ? "''" : "'\\''") + "'"; };
    var af = win ? { os: 'windows', program: 'C:\\Users\\Administrator\\Downloads\\hcimig.exe', spool: 'C:\\Users\\Administrator\\AppData\\Local\\hcimig\\log-spool-' + hex,
      dirs: ['C:\\Users\\Administrator\\AppData\\Local\\hcimig', 'C:\\ProgramData\\hcimig'], system_drive: 'C:', in_guest: true }
      : { os: 'linux', program: '/root/hcimig', spool: '/root/.cache/hcimig/log-spool-' + hex, dirs: ['/root/.cache/hcimig'], in_guest: true };
    n.agent_files = af;
    n.uninstall_command = (win ? '& ' : 'sudo ') + q(af.program) + ' agent --uninstall --log-spool ' + q(af.spool);
  };
  // What the clean-up of a finished migration found (o.removal, o.guest).
  W.cleanupDone = function (j, src, o) {
    if (o.notAdapted) j.not_adapted = o.notAdapted;
    var af = src.agent_files;
    if (!af) return;
    var all = [af.program, af.spool].concat(af.dirs);
    j.guest_cleanup = j.keep_agent ? { state: 'kept' } : o.guest === 'partial' ? { state: 'partial', removed: all.slice(0, 2), skipped: ['D:\\Tools\\hcimig.exe: on drive D:, not the system volume C: (only that volume is adapted)'] }
      : o.guest === 'not-run' ? { state: 'not-run' } : o.guest === 'nothing' ? { state: 'nothing', not_found: all } : { state: 'removed', removed: all };
    var at = iso(this.now - (o.doneMin || 600) * 60000 + 30000);
    switch (o.removal) {
      case 'removed': src.removal = { state: 'removed', job: j.id, at: at, result: { state: 'removed', removed: all, program: af.os === 'windows' ? 'after-exit' : 'removed', shutdown: j.shutdown_source ? 'requested' : '' } }; break;
      case 'partial': src.removal = { state: 'partial', job: j.id, at: at, result: { state: 'partial', removed: [af.program, af.spool], program: 'after-exit', left: [af.dirs[0] + ': not empty, kept (log-spool-7f3e9a01c2d4)'] } }; break;
      case 'refused': src.removal = { state: 'refused', job: j.id, at: at, detail: 'the program is not named hcimig*; not deleted (delete it yourself if it is hcimig)', result: { state: 'refused', detail: 'the program is not named hcimig*; not deleted (delete it yourself if it is hcimig)' } }; break;
      case 'unreachable': src.removal = { state: 'unreachable', job: j.id, at: at, detail: src.name + ' is not reporting in, so the hcimig agent could not be removed from it', command: src.uninstall_command }; break;
      case 'removing': src.removal = { state: 'removing', job: j.id, at: iso(Date.now() - 20000), command: src.uninstall_command }; break;
    }
  };
  W.receiver = function (name, diskGB, o) {
    o = o || {};
    var id = this.id('r');
    this.nodes[id] = { id: id, kind: 'receiver', name: name, remote: '192.168.30.' + (40 + this.seq % 150), version: W.VERSION, macs: ['fe:fc:fe:' + (this.seq % 89 + 10) + ':1a:2b'],
      ips: ['192.168.30.' + (40 + this.seq % 150)], disk_mb: diskGB.map(function (g) { return g * 1024; }), last_seen: iso(this.now - (o.offlineMin ? o.offlineMin * 60000 : 3000)), online: !o.offlineMin, job_id: '' };
    return this.nodes[id];
  };
  W.evenCpus = function (n) { return n > 1 ? n + n % 2 : n; }; // as dest.EvenCores: HCI and SCP take 1 or an even number
  W.spec = function (n, name, keepMac) {
    var m = n.machine;
    return { name: name, cpus: W.evenCpus(m.cpus), memory_mb: m.memory_mb, firmware: m.firmware, disk_mb: m.disks.map(function (d) { return Math.ceil(d.size / MB); }), disk_bus: 'virtio',
      nics: m.nics.map(function (x) { return { mac: keepMac ? x.mac : '', model: 'virtio', connect: true }; }), os: m.os, tpm: m.tpm === '2.0' || m.tpm === '1.2' || undefined };
  };
  var NOT_ADAPTABLE = /freebsd|pfsense|opnsense|solaris/i; // as planlist.NotAdaptable
  // As the manager (byhand.go): what the machine does not start by itself, and the new VM does not either. handStarts: the
  // services that the new VM starts (ownservices.go): not where another machine can take over.
  function byHand(m) { return (m.by_hand || []).filter(function (h) { return !h.service || !handStarts(m).length; }).map(function (h) { return h.what + ': ' + h.fix; }).join('; '); }
  function handStarts(m) { return (m.stand_ins || []).some(function (s) { return s.kind !== 'domain'; }) ? [] : (m.by_hand || []).map(function (h) { return h.service; }).filter(Boolean); }
  // withUSB: as the manager (inventory.WithUSB), a disk on USB is one of a machine's disks for a
  // migration that names it.
  function withUSB(m, pick) {
    var disks = m.disks.slice(), left = [];
    (m.usb_disks || []).forEach(function (d) {
      if ((pick || []).indexOf(d.name) < 0) left.push(d); else disks.splice(d.index + disks.length - m.disks.length, 0, d);
    });
    return Object.assign({}, m, { disks: disks, usb_disks: left.length ? left : undefined });
  }
  // As the manager (attached.go): what hangs on a source and does not come along with the copy.
  var HANGS = {
    program: 'PCs work with a program that lies in a shared folder of this machine: %s. Its registration may be bound to this machine, and the new VM has another board, another processor and other disk serial numbers. Ask its maker before the cutover whether it may run on a virtual machine, and how it is registered there',
    'licence-key': 'this machine has a licence key on USB: %s. Its program looks for it on the new VM too. At the cutover, plug the key into a node of the new platform and map it to the new VM (HCI: USB Mapping), or ask the maker before that for a licence without a key',
    port: 'the new VM does not get these ports of this machine: %s. For a device on one of them, map a USB adapter with such a port to the new VM (HCI: USB Mapping), or use a box that brings serial lines over the network. Try it before the cutover',
    'card-choice': 'a program here works with a chosen network card of this machine: %s. The new VM has other cards. After the cutover, open the program\'s settings on the new VM and choose the new card. In brackets: the connection that is chosen now',
    'file-encryption': 'a program here can encrypt files: %s. The new VM is another machine to it and may get no key, and then such files cannot be opened there. Before the cutover, ask the person who looks after that program how the new VM gets the key'
  };
  function namesOf(l) {
    return l.map(function (a) { var x = [a.on, a.kind === 'port' && a.by].filter(Boolean); return a.name + (x.length ? ' (' + x.join(', ') + ')' : ''); }).join(', ');
  }
  // What each kind is called, and what the dialog of a cutover says of it (attached.go, attachedWord and attachedCut).
  var IS = { 'licence-key': 'USB licence key', port: 'serial or parallel port' }, CUT = {
    'licence-key': 'programs and data come along. The USB licence key %s does not: after the cutover, plug it into a node of the new platform and map it to the new VM (HCI: USB Mapping), then check the program\'s licence',
    port: 'the new VM does not have the port %s. If a device is connected to it, map a USB adapter with such a port to the new VM (HCI: USB Mapping). Try it before the cutover'
  };
  function behindByKind(m) {
    return Object.keys(IS).map(function (k) { return { kind: k, names: namesOf(behind(m).filter(function (a) { return a.kind === k; })) }; }).filter(function (x) { return x.names; });
  }
  function programs(m) { return (m.attached || []).filter(function (a) { return a.kind === 'program'; }); } // they come along, their licence may not
  function behind(m) { return (m.attached || []).filter(function (a) { return ['program', 'card-choice', 'file-encryption'].indexOf(a.kind) < 0; }); }
  function hangsLines(m) {
    return Object.keys(HANGS).map(function (k) { return [k, (m.attached || []).filter(function (a) { return a.kind === k; })]; })
      .filter(function (x) { return x[1].length; }).map(function (x) { return HANGS[x[0]].replace('%s', namesOf(x[1])); });
  }
  // As the manager (farnewvm.go): ms from the source's site to the new VM, of a machine that programs elsewhere work with; 0: near.
  function apart(src, roles) {
    var asked = (roles || []).some(function (r) { return r.state !== 'stopped' && ['sql-server', 'postgresql', 'mysql', 'oracle', 'mongodb', 'database', 'redis', 'file-server'].indexOf(r.kind) >= 0; });
    return asked && src.round_ms >= 5 ? Math.round(src.round_ms) : 0;
  }
  // The network card to whose MAC address the licence of a licence service is bound, as far as its file says it.
  function licenceCard(r, m) {
    var macs = (r.hosts || []).map(function (h) { return h.kind === 'mac' && h.value; });
    return (m.nics || []).filter(function (n) { return macs.indexOf(n.mac) >= 0; })[0];
  }
  // The licence is bound to the hardware id of the machine.
  function licenceID(r, m) { return (r.hosts || []).some(function (h) { return h.kind === 'vm' && h.value && h.value === (m.hardware_id || {}).uuid; }); }
  function licencesOf(j, m) { return ((j ? j.guest_roles : m) || {}).roles ? (j ? j.guest_roles : m).roles.filter(function (r) { return r.kind === 'licence-service'; }) : []; }
  // hangsOn: the kinds of what a person sees to on a machine before its cutover (a row's attached).
  W.hangsOn = function (j, m) {
    if (j && (j.state === 'cutover' || j.state === 'done')) return undefined;
    var out = behind(m).map(function (a) { return a.kind; }).filter(function (k, i, l) { return l.indexOf(k) === i; });
    if (programs(m).length || licencesOf(j, m).some(function (r) { return !(j && (j.keep_mac && licenceCard(r, m) || j.keep_uuid && licenceID(r, m))); })) out.push('licence');
    return out.length ? out : undefined;
  };
  // seeToOf: the same by name; j: without a licence that needs the MAC addresses of the source, or its hardware id.
  W.seeToOf = function (j, m) {
    return behindByKind(m).map(function (x) { return IS[x.kind] + ' ' + x.names; }).concat(licencesOf(j, m).filter(function (r) { return !j || !licenceCard(r, m) && !licenceID(r, m); }).concat(programs(m)).map(function (r) { return 'licence (' + r.name + ')'; })).join('; ') || undefined;
  };
  // offAtCut: the source does not run beside the new VM, as this machine is set up (manager/hwid.go, staysOff).
  W.offAtCut = function (j) { var src = this.nodes[j.source_node] || {}; return j.source_after === 'shutdown' || !!(src.machine || {}).boot_image || !!this.nodeOff(src); };
  // leaseMoves: the card from which a machine that others use has its address by DHCP, where its new VM may get another
  // one (manager/lease.go).
  W.leaseMoves = function (j) {
    var src = this.nodes[j.source_node] || {}, n = ((src.machine || {}).nics || [])[0];
    return n && n.dhcp && src.used_by && !src.machine.boot_image && (this.dests[j.destination] || {}).driver !== 'scp' && !((j.new_addrs || [])[0] || {}).address ? n : null;
  };
  // licenceSeed: the licence of the demo's vCenter, which runs its VMware machines, ends in so many days (manager/licences.go).
  W.licenceSeed = function (days) { this.conns['vcenter.lab.local'].licence_ends = [{ name: 'vSphere 7 Standard', at: iso(Date.now() + days * 86400000) }]; };
  // licenceOf: that end for a job's source, when it is no more than so many days away.
  W.licenceOf = function (j, days) {
    var e = ((this.conns['vcenter.lab.local'] || {}).licence_ends || [])[0], m = (this.nodes[j.source_node] || {}).machine || {};
    return e && m.platform === 'vmware' && Date.parse(e.at) < Date.now() + days * 86400000 ? e : undefined;
  };
  // licences: the same for Today.
  W.licences = function () {
    var self = this, w = { connection: 'vcenter.lab.local', left: 0, back: 0 };
    Object.keys(this.jobs).forEach(function (k) {
      var j = self.jobs[k], e = self.licenceOf(j, 60);
      if (!e) return;
      w.name = e.name; w.at = e.at;
      if (j.state !== 'done') w.left++; else if (self.srcOff(j)) w.back++;
    });
    return w.left + w.back ? [w] : [];
  };
  // forecastOf: what a cutover of j takes (manager/forecast.go); undefined while no good copy says so.
  W.forecastOf = function (j) {
    if (['synced', 'ready', 'failed'].indexOf(j.state) < 0 || !j.passes.some(function (p) { return p.ok && !p.final; })) return undefined;
    return Object.assign({ reads: j.tracking_fail ? 'all' : 'written', seconds: 90 }, this.srcOff(j) && !j.start_destination ? {} : { up_seconds: 70 }, j.cutover_forecast);
  };
  // aheadOf: that of a machine, and why its new VM needs the MAC addresses of the source, or its hardware id.
  W.aheadOf = function (j) {
    var m = (this.nodes[j.source_node] || {}).machine || {}, k;
    var ends = this.licenceOf(j, 30);
    if (j.state === 'cutover' || j.state === 'done') return { licence_ends: ends };
    licencesOf(j, m).forEach(function (r) { var c = licenceCard(r, m); if (c) k = { why: 'licence', what: r.name, card: c.name, mac: c.mac }; });
    if (!k && NOT_ADAPTABLE.test(m.os || '')) k = { why: 'system' };
    var nic = !k && this.leaseMoves(j);
    if (nic) k = { why: 'dhcp', what: nic.dhcp, card: nic.name, mac: nic.mac };
    if (k) { k.on = !!j.keep_mac; k.by = j.vm && this.isManual(j) ? 'platform' : 'settings'; }
    var byHand = this.isManual(j), scp = (this.dests[j.destination] || {}).driver === 'scp', id;
    licencesOf(j, m).forEach(function (r) { if (licenceID(r, m)) id = { what: r.name, on: !!j.keep_uuid, by: byHand ? 'platform' : scp && j.vm ? 'late' : 'settings' }; });
    return { keep_mac_for: k, see_to: this.seeToOf(j, m), keep_uuid_for: id, licence_ends: ends, same_name: this.sameNameOf(j), empty_hold: this.emptyHoldOf(j), cutover_forecast: this.forecastOf(j),
      gets_uuid: j.keep_uuid && !byHand && m.hardware_id ? { shown: m.hardware_id.uuid, has: !!(j.vm || {}).given_uuid, needs_off: !this.offAtCut(j) } : undefined };
  };
  // sameNameOf: the others with its computer name that go into the same network (manager/samename.go).
  W.sameNameOf = function (j) {
    var self = this, host = function (x) { return ((self.nodes[x.source_node] || {}).machine || {}).hostname; }, to = (j.moves || {}).network;
    var l = !to || j.state === 'cutover' || j.state === 'done' ? [] : Object.keys(this.jobs).map(function (k) { return self.jobs[k]; }).filter(function (o) { return o !== j && host(o) === host(j) && (o.moves || {}).network === to; });
    return l.length ? { name: host(j), with: l.map(function (o) { return o.name; }).sort(), network: to } : undefined;
  };
  // HQ: another network, into which some machines go. addressesOf: the cards of the new VM (manager/newaddr.go).
  var HQ = { network: '192.168.40.0/24', router: '192.168.40.1' };
  W.addressesOf = function (j) {
    var m = (this.nodes[j.source_node] || {}).machine || {}, given = j.new_addrs, on = j.moves || {}, self = this;
    if (j.state === 'done' && !given) return undefined;
    var way = (m.nics || []).findIndex(function (n) { return n.gateway; }) + 1; // the card with the default gateway
    return (m.nics || []).map(function (n, i) {
      var g = (given || [])[i] || {}, v = { card: i + 1, source: n.addrs, dhcp: !!n.dhcp && String((n.addrs || [])[0]).split('/')[0] === n.dhcp || undefined, network: on.network, router: on.router, chosen: !!given || undefined, gateway_card: !n.gateway && way || undefined };
      var sub = self.subnetOf(j, i), had = HC.core.ipv4(n.addrs), at, len, stays = function () { return false; };
      if (sub) { // a tenant's subnet: one address for the card
        len = '/' + sub.cidr.split('/')[1]; at = j.target.cards[i].ip;
        Object.assign(v, { tenant: true, network: sub.cidr, router: sub.gateway, keeps: had.filter(function (a) { return netOf(a + len) === sub.cidr && a !== sub.gateway; })[0], address: at ? at + len : undefined, dns: g.dns, chosen: !!at || undefined });
        at = at || v.keeps;
      } else if (g.address) {
        at = g.address.split('/')[0]; len = '/' + g.address.split('/')[1];
        var own = netOf(had[0] + len) === netOf(g.address); // it takes the place of the first
        stays = function (a) { return own ? a !== had[0] || had.indexOf(at) >= 0 : netOf(a + len) === netOf(g.address); };
        Object.assign(v, { address: g.address, gateway: g.gateway || (netOf(g.address) === on.network ? on.router : undefined), dns: g.dns, outside: on.network && netOf(g.address) !== on.network || undefined, set: j.state === 'done' || undefined });
      } else if (on.network && !given && !v.dhcp) v.other_network = true;
      var other = !v.address && j.state !== 'done' && ((j.addr_ahead || {}).taken || []).filter(function (a) { return HC.core.ipv4(n.addrs).indexOf(a.ip) >= 0; })[0];
      if (other) { v.taken = other.ip; v.taken_by = other.mac; }
      if (sub || g.address) had = had.filter(function (a) { return a !== at && !stays(a); }); else had = [];
      if (had.length) v.gone = had;
      return v;
    });
  };
  // apartAhead: the new VM gets none of the source's (as the manager's).
  W.apartAhead = function (j) {
    var gone = [], ips = [];
    (this.addressesOf(j) || []).forEach(function (c) { gone = gone.concat(c.gone || []); ips = ips.concat(HC.core.ipv4(c.source)); });
    return ips.length > 0 && ips.every(function (a) { return gone.indexOf(a) >= 0; });
  };
  // netOf: '192.168.40.20/24' as its network, '192.168.40.0/24'; '' for what is no address with a length.
  function netOf(a) {
    var x = /^(\d+)\.(\d+)\.(\d+)\.(\d+)\/(\d+)$/.exec(a || ''), n, mask;
    if (!x || x.slice(1, 5).some(function (b) { return +b > 255; }) || +x[5] < 1 || +x[5] > 30) return '';
    mask = (0xffffffff << (32 - x[5])) >>> 0; n = (((+x[1] << 24) | (+x[2] << 16) | (+x[3] << 8) | +x[4]) & mask) >>> 0;
    return [n >>> 24, (n >>> 16) & 255, (n >>> 8) & 255, n & 255].join('.') + '/' + x[5];
  }
  W.netOf = netOf;
  // setAddresses: POST /api/jobs/{id}/addresses, as the manager takes it.
  W.setAddresses = function (j, cards) {
    var on = j.moves || {}, n = (((this.nodes[j.source_node] || {}).machine || {}).nics || []).length || 1, next = [], self = this;
    if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over: change the address on the new VM itself');
    for (var i = 0; i < n; i++) next.push((j.new_addrs || [])[i] || {});
    (cards || []).forEach(function (c) {
      var a = String(c.address || '').trim(), no = function (s) { throw fail('card ' + c.card + ': ' + s); }, sub = self.subnetOf(j, c.card - 1);
      if (sub && !a) j.target.cards[c.card - 1].ip = '';
      if (!a) { next[c.card - 1] = {}; return; }
      if (!/^\d+(\.\d+){3}(\/.*)?$/.test(a)) no('"' + a.split('/')[0] + '" is not an IPv4 address that a machine can have');
      if (sub) {
        if (netOf(a.split('/')[0] + '/' + sub.cidr.split('/')[1]) !== sub.cidr) no(a.split('/')[0] + ' is not in the subnet it goes to, ' + sub.cidr);
        j.target.cards[c.card - 1].ip = a.split('/')[0]; next[c.card - 1] = { dns: (c.dns || []).length ? c.dns : undefined };
        return;
      }
      if (a.indexOf('/') < 0 && on.network && netOf(a + '/' + on.network.split('/')[1]) === on.network) a += '/' + on.network.split('/')[1];
      if (a.indexOf('/') < 0) no('give ' + a + ' with the length of its network, for example ' + a + '/24');
      if (!netOf(a)) no('"' + a + '": the length of the network is a number from 1 to 30, or a mask such as 255.255.255.0');
      if (c.gateway && netOf(c.gateway + '/' + a.split('/')[1]) !== netOf(a)) no('the gateway ' + c.gateway + ' is not in the network ' + netOf(a) + ' of the new address');
      next[c.card - 1] = { address: a, gateway: c.gateway || undefined, dns: (c.dns || []).length ? c.dns : undefined };
    });
    var h = j.source_hold, text = function (l) { return JSON.stringify((l || []).map(function (c) { return [c.address, c.gateway, c.dns]; }).filter(function (c) { return c[0]; })); };
    if (h && (h.why === 'address' || h.why === 'adapt')) { // held before the switch: its system has the ones before (newaddr.go)
      if (h.chosen == null) h.chosen = text(j.new_addrs);
      if (text(next) !== h.chosen) h.later = true; else delete h.later;
    }
    j.new_addrs = next;
    this.jobLog(j, Date.now(), 'the addresses of the new VM were set: ' + this.addressesOf(j).map(function (c) { return 'card ' + c.card + ': ' + (c.address || (c.tenant && !c.keeps ? 'SCP chooses it' : 'as on the source')); }).join('; '));
    this.sayNets(j); this.changed();
    return { id: j.id, addresses: this.addressesOf(j) };
  };
  W.preflight = function (m) {
    var w = [];
    (m.usb_disks || []).forEach(function (d) { // as the manager (disksleft.go, usbLines)
      var s = d.shares || [], is = 'disk ' + d.name + ' (' + HC.core.size(d.size) + ', on USB) is not copied, and ';
      if (s.length === 1) w.push(is + 'the shared folder "' + s[0] + '" is on it. Move the folder to a disk that is copied, or connect this disk to the new VM');
      else if (s.length) w.push(is + s.length + ' shared folders are on it: ' + s.join(', ') + '. Move them to a disk that is copied, or connect this disk to the new VM');
    });
    if (m.firmware === 'uefi') w.push('this machine boots with UEFI, and the new VM does too. If you create the new VM yourself, leave Secure Boot off');
    if (NOT_ADAPTABLE.test(m.os)) w.push('hcimig copies this system (' + m.os + ') as it is and cannot adapt it: it adapts Linux and Windows. The new VM gets IDE disks and E1000 network cards, and the names of its disks and cards may change with them. Make a test start first, and have the new VM\'s console open at the cutover');
    w = w.concat(hangsLines(m));
    if (/windows/i.test(m.os)) w.push('Windows: at its first start on HCI, the new VM installs the guest tools of HCI (vmTools) and uninstalls VMware Tools if it has them, unless Settings say otherwise. Guest tools of another platform stay: this page names them for you to uninstall. Nothing is uninstalled on the source');
    w = w.concat(m.notes || []);
    if (byHand(m)) w.push('this works now but does not come back by itself after a restart, so the new VM will not have it: ' + byHand(m) + '. Set it up for good before the final copy, or do it on the new VM. hcimig changes nothing of it');
    return w.length ? w : ['no problems found'];
  };
  W.jobLog = function (j, t, text) {
    j.log.push(stamp(t || this.now) + text);
    if (j.log.length > 200) j.log = j.log.slice(-200);
  };
  // job(src, opts): opts.state, dest, interval, passes [[minutesAgo, changedGB, seconds, final, ok, error]], progress, ...
  W.checkOptions = function () {
    if (this.old) return {};
    var o = { answer_look: this.options.answer_look !== false, check_tell_minutes: this.options.check_tell_minutes || 0 };
    if (this.options.windows_live_copies) o.windows_live_copies = true; // sent only when it is on
    if (this.options.times) o.times = this.options.times; // the same
    if (Object.keys(this.options.site_times || {}).length) o.site_times = this.options.site_times;
    return o;
  };
  // whyStep: the next step of a look why the new VM does not start (nostart.go).
  W.whyStep = function (j, now) {
    var l = j.no_start, win = /windows/i.test((j.spec && j.spec.os) || ''), at = iso(now - 9 * 60000).slice(0, 16).replace('T', ' ') + ' UTC', self = this;
    var go = function (state, detail, wait) { l.state = state; l.detail = detail; l.since = iso(now); j._whyAt = wait ? now + wait : undefined; };
    if (l.state === 'asks') return go('off', 'the new VM is switched off and started from the boot image', 2000);
    if (l.state === 'off') return go('waits', 'the new VM starts from the boot image, which only reads its disks', 4000);
    if (l.state === 'waits') return go('looks', 'hcimig reads the new VM\'s disks. Nothing is written to them', 4000);
    if (l.state === 'looks') {
      l.end = 'looked';
      l.found = win ? [{ code: 'filter', text: 'Windows starts its disks through the driver bkpflt, which is gone or switched off, and stops with 0x7B', do: 'in the registry editor of Windows\' repair console take bkpflt out of UpperFilters and LowerFilters of that device class' },
        { code: 'stop', text: 'Windows stopped at ' + at + ' with the stop code 0x7B INACCESSIBLE_BOOT_DEVICE', do: 'the new VM gets its disk on VirtIO again. If it stops with this code again, set the disk to IDE on its platform and start it' }]
        : [{ code: 'fstab', text: '/etc/fstab wants UUID=5b0c6a7e-1f42-4c55-9d0e-2f6f1c1d7a90 at /export, and no disk of the new VM has it: Linux stops there in emergency mode', do: 'add that disk to the new VM. Or open its console, sign in as root, put # before that line of /etc/fstab and restart' },
          { code: 'log-ends', text: 'Linux began to start, and its log ends at ' + at + ': Dependency failed for Local File Systems.', do: 'open the new VM\'s console: what stands there after that says more' }];
      if (!win) { l.log_from = 'journalctl'; l.log = ['Timed out waiting for device /dev/disk/by-uuid/5b0c6a7e-1f42-4c55-9d0e-2f6f1c1d7a90.', 'Dependency failed for /export.', 'Dependency failed for Local File Systems.', 'Started Emergency Shell.', 'Reached target Emergency Mode.'].map(function (s) { return iso(now - 9 * 60000).slice(0, 19) + '+0000 ' + j.name + ' systemd[1]: ' + s; }).join('\n'); }
      return go('back', 'the new VM gets its own disk back and is started', 2000);
    }
    go('over', 'the new VM has its own disk back and was started');
    var why = l.end === 'looked' ? 'it did not start: ' + l.found[0].text : 'it did not start, and hcimig could not look why: ' + l.why;
    j.check = this.demoCheck(j, { check: 'pending' }, now);
    j.check.rows.forEach(function (r) { if (r.key === 'up') { r.state = 'look'; r.text = why; } });
    Object.assign(j.check, { state: 'look', why: why, told: 'look' });
    self.jobLog(j, now, (l.end === 'looked' ? 'What hcimig found: ' + l.found.map(function (f) { return f.text; }).join('. ') : 'A person ended it') + '. The new VM has its own disk back and was started');
  };
  // demoCheck: the check after a cutover as the manager records it
  // (aftercheck.go): the rows, the state (the worst row), one sentence why.
  W.demoCheck = function (j, o, at) {
    var src = this.nodes[j.source_node] || {}, addr = (src.ips || [])[0] || '192.0.2.40', win = /windows/i.test((j.spec && j.spec.os) || ''), port = win ? 3389 : 22;
    var t0 = at, t1 = at + 4 * 60000, when = function (t) { return iso(t).slice(0, 16).replace('T', ' ') + ' UTC'; };
    var kind = o.check || (j.tools === 'running' ? 'checked' : 'pending');
    var rows = [], row = function (key, state, text, t) { rows.push({ key: key, state: state, text: text, at: iso(t) }); };
    var ports = win ? '3389, 445, 135, 5985, 443, 80' : '22, 443, 80, 3389, 445', wait = 'nothing has said yet that its system is up. hcimig waits for the platform\'s guest tools or the new system\'s own report';
    var was = src.machine && (src.machine.nics || [])[0], now = ((j.vm && j.vm.macs) || [])[0];
    var mac = was && was.mac && now && !j.keep_mac ? ' If both are in order, ask whoever runs the network whether it admits only registered MAC addresses: the new VM has ' + now + ', the source had ' + was.mac + '.' : '';
    if (kind === 'off') {
      row('started', 'unknown', 'hcimig did not start the new VM, because the source was switched off: there is nothing to check until somebody starts it', t0);
      row('up', 'unknown', 'the new VM is not started', t0);
      return { state: kind, left_off: true, closed: true, why: 'the source was switched off, so the new VM was left off too', since: iso(t0), rows: rows };
    }
    if (this.isManual(j)) row('started', 'unknown', 'hcimig does not operate this destination: a person starts the new VM there, and hcimig does not know when', t0);
    else row('started', kind === 'pending' ? 'done' : 'checked', kind === 'pending' ? 'the platform took the order to start the new VM at ' + when(t0) + '. It was not asked yet whether the VM runs' : 'the platform says the new VM runs (asked ' + when(t1) + ')', t0);
    if (kind === 'pending') row('up', 'unknown', wait, t0);
    else row('up', 'checked', 'the platform reports its guest tools from inside the VM (seen ' + when(t1) + ', 4 min after its start)', t1);
    if (kind === 'look') row('answers', 'look', 'the new VM does not answer at ' + addr + ', as the source did before the cutover. Open its console: its network card may have no IP address, or its firewall blocks.' + mac + ' hcimig looked 6 times in 25 min (the last at ' + when(t0 + 25 * 60000) + ', ports ' + ports + '; the source: port ' + port + ' accepted at ' + when(t0 - 20 * 60000) + ')', t0 + 25 * 60000);
    else if (kind === 'pending') row('answers', 'unknown', 'the manager gets no answer from ' + addr + ' (3 looks in 6 min, ports ' + ports + '), and got none before the cutover either. It probably cannot reach that network, so this says nothing about the machine', t1);
    else row('answers', 'checked', addr + ' accepted a connection on port ' + port + ' (asked by the manager at ' + when(t1) + ', 4 min after the start). The source accepted there too before the cutover' +
      (was && was.within ? '. This says nothing of its tagged VLANs: ' + was.name + ' (' + was.within.tagged.replace(/,/g, ', ') + '). Try one of them from a machine there' : ''), t1);
    if (o.web) { // its web sites, asked for by their names (websites.go)
      var part = o.web === 'part', was = { status: 200 };
      var sites = ['reg', 'exam', 'library', 'science', 'alumni', 'staff', 'journal'].map(function (n, i) {
        return part ? { name: n + '.example.org', port: 443, tls: true, was: was, now: i === 6 ? {} : { status: 500 }, say: n + '.example.org (' + (i === 6 ? 'no answer' : 'error 500') + ')' } : { name: n + '.example.org', port: 443, tls: true, was: was, now: was, back: true };
      });
      j.web_look = { at: iso(t0 - 20 * 60000), host: addr, sites: sites.concat({ name: 'archive.example.org', port: 80, was: { status: 503 }, say: 'archive.example.org (error 503)' }), over: !part };
      row('websites', part ? 'look' : 'checked', (part ? '113 of 120 web sites answer as before the cutover. Not: ' + sites.slice(0, 5).map(function (s) { return s.say; }).join('; ') + '; and 2 more. Open them in a browser, and look into the web server\'s log on the new VM' : 'all 7 web sites answer as before the cutover') +
        '. Broken before the cutover too, and not counted: archive.example.org (error 503)', part ? t0 + 25 * 60000 : t1);
      if (part) kind = 'look';
    }
    if (o.udp) { // what it serves by UDP (servesudp.go)
      var said = ' (the new system said so at ' + when(t1) + ')', gone = o.udp === 'look';
      if (gone) row('serves', 'look', 'the new VM does not have port 514/udp (rsyslogd) open, as the source did before the cutover. Its system is up: look at that service on the new VM. What is sent there until it runs is lost' + said, t0 + 25 * 60000);
      else row('serves', 'checked', 'ports 161/udp (snmpd) and 514/udp (rsyslogd): open again on the new VM, as on the source before the cutover' + said, t1);
      if (gone) kind = 'look';
    }
    if (o.users) { // who used the source, and has come back (users.go)
      var all = o.users === 'all';
      j.users = all ? { of: 64, back: 64, over: true } : { of: 64, back: 39 };
      if (all) row('users', 'checked', 'all 64 machines that used the source regularly have connected to the new VM', t1 + 9 * 3600000);
      else row('users', 'unknown', '39 of 64 machines that used the source at the same time of day have connected to the new VM. Not yet: 198.51.100.0/24 (23), 192.0.2.131, print-01 (192.0.2.140). If they are at work, look at the route and the firewalls on the way, the new VM\'s own included', t1 + 9 * 3600000);
    }
    if (o.calls) { // whom it connects to itself (calls.go)
      j.calls = o.calls === 'all' ? { of: 9, back: 9, over: true } : o.calls === 'part' ? { of: 12, back: 7 } : { of: 6, back: 5 };
      j._missed = o.calls === 'look' ? [{ addr: '192.168.20.71', port: 3306, by: 'php-fpm', silent: true }] : o.calls === 'part' ? ['198.51.100.61', '198.51.100.62', '198.51.100.63', '198.51.100.64'].map(function (a) { return { addr: a, port: 9100, by: 'badges' }; }).concat({ addr: '203.0.113.40', port: 22, by: 'winscp' }) : [];
      if (o.calls === 'all') row('calls', 'checked', 'the new VM has reached all 9 machines that the source connected to regularly', t1 + 9 * 3600000);
      else if (o.calls === 'part') row('calls', 'unknown', 'the new VM has reached 7 of 12 machines that the source connected to at the same time of day. Not reached yet: 198.51.100.0/24 (4), 203.0.113.40 (port 22, winscp)', t1 + 9 * 3600000);
      else { row('calls', 'look', 'the new VM gets no answer from 192.168.20.71 (port 3306, php-fpm). The source got one at this time of day. Look at the route and the firewalls on the way', t0 + 25 * 60000); kind = 'look'; }
    }
    if (o.desk) row('desk', 'unknown', 'not seen running on the new VM yet: ' + o.desk + '. The old machine was left running and may still do this work. When it is off, sign in on the new VM\'s console: this starts only after a sign-in', t1); // a program that ran at somebody's desktop (deskprograms.go)
    if (o.clock) { // what the clock of its system shows (newclock.go)
      row('clock', { set: 'checked', look: 'look' }[o.clock] || 'unknown', o.clock === 'set' ? 'its clock was 4 min ahead of the right time at first, and has been set right since' : 'its clock is 4 min ahead of the manager\'s' +
        (o.clock === 'look' ? ', and no time service has set it right. Look at the time on the new VM. If it is wrong, set it, and a time server for it. If it is right, the manager\'s clock is wrong: set a time server where the manager runs, then restart it' : '. A time service in the new system may still set it right: hcimig looks again'), o.clock === 'look' ? t0 + 14 * 60000 : t1);
      if (o.clock === 'look') kind = 'look';
    }
    if (o.activated) row('activation', 'checked', 'its Windows is activated', t1 + 40 * 60000); // after the move it was not (activation.go)
    if (o.own) { // the services that ran on the old machine (ownservices.go)
      row('own-services', { all: 'checked', look: 'look' }[o.own] || 'unknown', o.own === 'all' ? 'all 9 services that ran on the old machine run on the new VM. Set to start by hand, and started by hcimig: intranet-search.service' :
        o.own === 'look' ? 'a service that ran on the old machine does not run on the new VM: docs-index.service (exit-code 1). Look at its log there, and start it' :
          'services that ran on the old machine and do not run on the new VM yet: spool-forward.service (1 of 6). hcimig looks again', o.own === 'look' ? t0 + 14 * 60000 : t1);
      if (o.own === 'look') kind = 'look';
    }
    var disks = (src.machine || {}).disks || [], on = disks.reduce(function (l, d) { return l.concat(d.holds || []); }, []).map(function (v) { return v.at + (v.label ? ' "' + v.label + '"' : ''); });
    if (o.drives) { // the drives of the old machine (newdrives.go)
      row('disks', 'look', 'not mounted on the new VM: ' + o.drives + '. Run "mount -a" there: it says why', t0 + 14 * 60000);
      kind = 'look';
    } else if ((disks.length > 1 || on.length > 1) && kind !== 'pending') {
      row('disks', 'checked', on.length ? 'every drive of the old machine is there: ' + on.join(', ') : 'its system sees all ' + disks.length + ' disks of the new VM, with these drives: ' + disks.map(function (d, i) { return win ? 'CDEFGHIJKLMNOP'[i] + ':' : i ? '/srv' + (i > 1 ? i : '') : '/'; }).slice(0, 5).join(', ') + (disks.length > 5 ? ' +' + (disks.length - 5) : ''), t1);
    }
    if (kind !== 'pending') row('cards', o.lostAddr ? 'unknown' : 'checked', o.lostAddr ? 'the new system reports (' + when(t1) + ') the IP addresses ' + addr + '. It does not have ' + o.lostAddr + ', which the source had. If this machine is reached by that one, set it on the new VM (one given by DHCP may change)' : 'the new system reports (' + when(t1) + ') every IP address the source had: ' + addr, t1);
    var why = kind === 'look' ? rows.filter(function (x) { return x.state === 'look'; })[0].text : kind === 'pending' ? wait : '';
    var c = { state: kind, why: why || undefined, since: iso(kind === 'checked' ? t1 : t0), rows: rows };
    if (kind === 'look') c.told = 'look';
    if (kind === 'pending' && this.now - at > 3600000) c.told = 'pending'; // so long after its start people were told
    return c;
  };
  W.job = function (src, o) {
    var id = this.id('j'), t0 = this.now - (o.ageMin || 300) * 60000;
    var j = {
      id: id, name: o.name || src.name, source_node: src.id, destination: o.dest || 'HCI Bangkok', path: o.path || 'auto', interval_min: o.interval != null ? o.interval : 30,
      keep_mac: !!o.keepMac, keep_uuid: o.keepUuid || undefined, freeze: o.freeze !== false && canPauseSrc(src), shutdown_source: o.after ? o.after === 'shutdown' : !!o.shutdown, source_after: o.after || (o.shutdown ? 'shutdown' : ''), start_destination: o.start !== false, no_compress: false, keep_agent: !!o.keepAgent,
      queued_at: o.queuedBehind ? iso(this.now - 4 * 60000) : undefined, queued_behind: o.queuedBehind || undefined, queue_for: o.queuedBehind && src.machine.host ? 'host ' + src.machine.host : undefined,
      state: o.state, detail: o.detail || '', spec: this.spec(src, o.name || src.name, !!o.keepMac), receiver: '', passes: [], next_sync: ZERO, log: [], created: iso(t0),
      net_shut: W.NET_SHUT, moves: o.moves, new_addrs: o.addrs, plan: o.owner ? { list: 'estate.csv', key: src.name, owner: o.owner } : undefined
    };
    this.giveTimes(j, o.times ? { times: o.times } : { limit_mbps: o.limit });
    src.job_id = id;
    var total = src.machine.disks.reduce(function (a, d) { return a + d.size; }, 0);
    this.jobLog(j, t0, 'job created for source "' + src.name + '": ' + j.spec.disk_mb.length + ' disk(s), firmware ' + j.spec.firmware);
    var self = this, seen = withUSB(src.machine, o.disks);
    var quiet = (seen.usb_disks || []).filter(function (d) { return !(d.shares || []).length; }).map(function (d) { return d.name + ' (' + HC.core.size(d.size) + ')'; });
    if (quiet.length) this.jobLog(j, t0, 'on USB and not chosen, so not copied: ' + quiet.join(', '));
    this.preflight(seen).forEach(function (w) { self.jobLog(j, t0, 'preflight: ' + w); });
    if (apart(src, o.roles)) this.jobLog(j, t0 + 240000, 'preflight: a ping from the source\'s site to the new VM takes ' + apart(src, o.roles) + ' ms, within a building under 1 ms. Programs that stay at that site and use this machine\'s database or shared folders directly get slower: one page can take hundreds of such round trips. Try one before the cutover: run it on a computer at the new VM\'s site and let it work with the source');
    if (o.state !== 'new' && !(o.state === 'failed' && o.noVm)) {
      j.vm = { id: 'vm-' + (4000 + this.seq), name: j.name, macs: this.dests[j.destination] && this.dests[j.destination].driver === 'hci' ? ['fe:fc:fe:' + (this.seq % 89 + 10) + ':00:01'] : [] };
      j.made = this.madeWith(j, t0 + 60000);
      if (this.isManual(j)) this.jobLog(j, t0 + 60000, 'manual destination. Create a VM named "' + j.name + '" with ' + j.spec.cpus + ' CPU, ' + j.spec.memory_mb + ' MB memory, ' + j.spec.firmware.toUpperCase() + ' firmware, disks ' + j.spec.disk_mb.map(function (x) { return Math.round(x / 1024) + ' GB'; }).join(', ') + ' on VirtIO, network card virtio; start it from hcimig-site.iso');
      else this.jobLog(j, t0 + 60000, 'VM "' + j.name + '" created on ' + j.destination + ' and started from the hcimig boot image');
    }
    var needRcv = ['ready', 'syncing', 'synced', 'cutover', 'done'].indexOf(o.state) >= 0 || (o.state === 'failed' && !o.noVm && !o.noRcv);
    if (needRcv) {
      var r = this.receiver('hcimig-' + id.slice(-4), j.spec.disk_mb.map(function (mb) { return Math.ceil(mb / 1024) + 2; }), { offlineMin: o.rcvOffline });
      r.job_id = id; j.receiver = r.id;
      this.jobLog(j, t0 + 180000, 'destination VM "' + r.name + '" (' + r.ips.join(', ') + ') is up and bound to this job');
    }
    (o.passes || []).forEach(function (p) {
      var st = self.now - p[0] * 60000, changed = p[1] * GB;
      var pass = { start: iso(st), seconds: p[2] || 0, final: !!p[3], ok: p[4] !== false, compared: total, changed: changed, wire: Math.round(changed * 0.37), read_errors: p[6] || 0, finalized: !!p[3] && p[4] !== false && !p[7] };
      if (p[5]) { pass.error = p[5]; pass.ok = false; }
      // Round 10-11 figures of a pass, when the fixture gives them.
      var x = (o.passX || {})[j.passes.length];
      if (x) Object.keys(x).forEach(function (k) { pass[k] = x[k] * GB; });
      j.passes.push(pass);
      if (pass.ok) self.jobLog(j, st + p[2] * 1000, 'copy done in ' + Math.round(p[2]) + 's: ' + HC.core.size(total) + ' compared, ' + HC.core.size(changed) + ' changed (' + HC.core.size(pass.wire) + ' on the wire)');
      else if (pass.error) self.jobLog(j, st + p[2] * 1000, 'the copy failed: ' + pass.error + (/kept\)$/.test(pass.error) ? '' : ' (what was copied is kept)'));
    });
    if (o.progressPct != null) {
      j.passes.push({ start: iso(this.now - (o.runningMin || 20) * 60000), seconds: 0, final: o.state === 'cutover', ok: false, compared: 0, changed: 0, wire: 0, read_errors: 0, finalized: false });
      var done = Math.round(total * o.progressPct / 100);
      j.progress = { disk: 0, disks: src.machine.disks.length, disk_size: src.machine.disks[0].size, scanned: done, sent_bytes: Math.round(done * (o.okPassSim ? 0.01 : 0.38)), wire_bytes: Math.round(done * 0.14), total_size: total, total_done: done, phase: 'syncing', read_errors: 0, mode: src.via ? 'direct' : 'direct', secure: 'TLS 1.3', read_ms: Math.round(done / 2e4), wait_ms: Math.round(done / 2e5), pack_ms: Math.round(done / 1e5), send_ms: Math.round(done / 8e4) };
      if (o.link) j.progress.link = o.link;
      this.disksNow(j.progress, src.machine);
      j.left_s = this.leftS(j.progress, done / ((o.runningMin || 20) * 60));
      if (o.state === 'cutover') this.jobLog(j, this.now - (o.runningMin || 2) * 60000, 'CUTOVER started: the final copy' + (j.freeze ? ', with the source\'s writes paused for it' : ', while the source writes on'));
    }
    if (o.heard) j.heard = { source_at: iso(this.now - o.heard * 60000), text: 'no progress for a minute; the source was last heard ' + o.heard + ' min ago', session_over: false };
    if (o.worksWith) j._worksWith = o.worksWith;
    if (o.roles) {
      // As the manager: what the machine was found to be (roles.go).
      j.guest_roles = { at: iso(t0), from: src.machine.platform === 'windows' || src.machine.platform === 'linux' ? 'source' : 'copied-disks', roles: o.roles };
      // An agent reports them with its machine (inventory), where the cutover dialog reads the services to offer.
      if (j.guest_roles.from === 'source') src.machine.roles = o.roles;
      licencesOf(j).forEach(function (r) {
        var c = licenceCard(r, src.machine);
        if (c) self.jobLog(j, t0, 'preflight: the licence of the ' + r.name + ' server on this machine is bound to the MAC address of its network card ' + c.name + ' (' + c.mac + '). The new VM needs the same address, or this server gives out no licence. The setting "Keep the same MAC addresses" of this machine does that');
      });
    }
    if (o.unreadable) {
      j.unreadable = { bytes: o.unreadable * 1048576, at: iso(this.now - 40 * 60000), final: false, detail: o.unreadable + ' MiB of the source could not be read (' + ((src.machine.disks || [])[0] || {}).name + ' at 39728447488): the cutover is refused, the new VM would get zeros there. Nothing was switched. Repair or replace the source\'s disk and cut over again, or choose to go on with zeros there', accepted: false };
      this.jobLog(j, this.now - 40 * 60000, j.unreadable.detail);
    }
    if (o.interval > 0 && (o.state === 'synced' || o.nextMin != null)) {
      // One interval after the end of the last copy, as the manager has it.
      var lastP = j.passes[j.passes.length - 1], nextAt = lastP ? Date.parse(lastP.start) + lastP.seconds * 1000 + o.interval * 60000 : 0;
      j.next_sync = iso(o.nextMin != null ? this.now + o.nextMin * 60000 : nextAt > this.now + 60000 ? nextAt : this.now + 17 * 60000);
    }
    if (o.daily) {
      // A copy stopped its VM for long: its copies come once a day (manager/stood.go).
      var lc = j.passes[j.passes.length - 1];
      lc.stood = { made_ms: 300, gone_ms: 4200 };
      j.daily = { since: iso(Date.parse(lc.start) + lc.seconds * 1000), stood: lc.stood, was: o.daily, at: 200 };
      this.nextCopy(j);
    }
    if (o.state === 'done') {
      j.interval_min = 0;
      // What ran the boot image in the new VM stopped at the switch to its
      // own disk: it is not "online" any more (as the manager has it).
      if (this.nodes[j.receiver]) { this.nodes[j.receiver].online = false; this.nodes[j.receiver].last_seen = iso(this.now - (o.doneMin || 600) * 60000); }
      // The cards the system got (the manager's nic_after): VirtIO where the
      // adaptation found the driver, e1000 for the odd old system.
      if (!this.isManual(j)) { var oldOS = /2003|XP|CentOS 5|RHEL 5/i.test(j.spec && j.spec.os || ''); j.nic_after = oldOS ? 'e1000' : 'virtio'; j.nic_why = oldOS ? 'no-driver' : 'driver'; }
      j.detail = this.isManual(j) ? 'The new VM "' + j.name + '" switches itself off. Set it to boot from disk 1, or take the boot image out of its CD drive, then start it.' : 'the new VM boots from its own disk';
      this.jobLog(j, this.now - (o.doneMin || 600) * 60000, 'CUTOVER complete: VM "' + j.name + '" now boots from disk 1 (started: ' + j.start_destination + ')');
      // Guest tools as the platform reports them (round 11 J): no deadline.
      j.tools = o.tools || (this.isManual(j) ? 'not-known' : 'running');
      if (j.tools === 'running') j.tools_seen = iso(this.now - (o.doneMin || 600) * 60000 + 4 * 60000);
      else if (j.tools === 'waiting') j.tools_since = iso(this.now - (o.doneMin || 600) * 60000 + 60000);
      // The old platform's tools found in the copied system, and what
      // became of each (the manager's old_tools).
      if (o.oldTools) { var otAt = iso(this.now - (o.doneMin || 600) * 60000 + 6 * 60000); j.old_tools = o.oldTools.map(function (x) { return Object.assign({ at: otAt }, x); }); }
      // The last final pass (one cutover and its automatic retries).
      if (!this.isManual(j)) j.final_id = 'fin-' + id.slice(-6) + '-1';
      // The check after the cutover, as the manager records it.
      j.check = this.demoCheck(j, o, this.now - (o.doneMin || 600) * 60000);
      if (j.check.rows.some(function (r) { return r.key === 'up' && r.state === 'checked'; })) j.detail = 'the new VM boots from its own disk'; // also one that a person started
      if (o.cameBack) this.cameBack(j, this.now - o.cameBack * 60000);
      this.cleanupDone(j, src, o);
    }
    if (o.log) o.log.forEach(function (l) { self.jobLog(j, self.now - 60000, l); });
    if (o.failedStep) j.failed_step = o.failedStep;
    j.created = iso(t0);
    this.jobs[id] = j;
    return j;
  };
  // nextCopy: when the next copy starts by itself, for one that is copied once a day at 03:20.
  W.nextCopy = function (j) {
    var at = new Date(Date.now() + j.interval_min * 60000);
    if (j.daily && !j.daily.off && j.interval_min === 1440) for (at = new Date(), at.setHours(3, 20, 0, 0); at - Date.now() < 3 * 3600000;) at.setDate(at.getDate() + 1);
    j.next_sync = iso(at);
  };
  W.isManual = function (j) { var d = this.dests[j.destination]; return !d || d.driver === 'manual'; };

  // ------------------------------------------------------------ the trail
  // What GET /api/jobs/<id>/trail returns for a job, derived from the job's
  // own data so it always agrees with what the rest of the page shows.
  var LEVELS = { debug: 0, info: 1, warn: 2, error: 3 };
  W.trailEvents = function (j) {
    var self = this, out = [], src = this.nodes[j.source_node] || { name: j.name, machine: { disks: [], platform: 'linux', os: '' } };
    var rcv = this.nodes[j.receiver], m = src.machine || {}, manual = this.isManual(j), now = Date.now();
    var seed = 0;
    for (var i = 0; i < j.id.length; i++) seed = (seed * 31 + j.id.charCodeAt(i)) >>> 0;
    var r = rng(seed);
    var rcvName = rcv ? rcv.name : 'hcimig-' + j.id.slice(-4);
    var who = { manager: ['manager', 'manager'], source: [src.name, src.id || 'n0'], receiver: [rcvName, rcv ? rcv.id : 'r0'] };
    var win = /windows/i.test(m.os || ''), plat = m.platform;
    function ev(at, role, pass, step, ph, level, msg, o) {
      o = o || {};
      var e = { at: Math.min(at, now - 50), role: role, node: who[role][0], nid: who[role][1], job: j.id, pass: pass, step: step, level: level, msg: msg };
      if (ph) e.ph = ph;
      if (o.dur != null) e.dur_ms = Math.round(o.dur);
      if (o.err) e.err = o.err;
      if (o.f) e.f = o.f;
      out.push(e);
    }
    // span: a start and an end event; returns the end time
    function span(at, role, pass, step, durMs, msg, o) {
      o = o || {};
      ev(at, role, pass, step, 'start', 'info', o.startMsg || msg, { f: o.sf || (o.f && o.f.disk != null ? { disk: o.f.disk, disk_name: o.f.disk_name } : null) });
      var end = at + durMs, bad = !!o.err;
      ev(end, role, pass, step, o.skip ? 'skip' : bad ? 'fail' : 'ok', bad ? 'error' : 'info', o.endMsg || msg, { dur: durMs, err: o.err, f: o.f });
      return end;
    }
    function api(at, path, status, ms, extra) {
      ev(at, 'manager', 0, 'api.hci', '', 'debug', (extra && extra.method || 'GET') + ' ' + path + ' → ' + status, { dur: ms, f: Object.assign({ method: 'GET', path: path, status: status }, extra || {}) });
    }
    var t0 = Date.parse(j.created) || now - 3600000;
    var hci = !manual, vmid = j.vm && j.vm.id ? String(j.vm.id).replace(/\D/g, '') || '4021' : '4021';
    var upid = 'UPID:node1:000' + (4000 + (seed % 900)) + ':0' + (seed % 97) + ':6' + (seed % 89) + ':qmcreate:' + vmid + ':admin:';

    // ---- preparation (pass 0)
    var at = t0 - 240000;
    ev(at, 'source', 0, 'enroll', 'ok', 'info', 'enrolled with the manager as "' + src.name + '"', { dur: 180, f: { version: src.version || '2026.11.30', os: m.os, platform: plat } });
    ev(at + 900, 'source', 0, 'inventory', 'ok', 'info', 'inventory: ' + (m.disks || []).length + ' disk(s), firmware ' + m.firmware, { dur: 640, f: { disks: (m.disks || []).map(function (d) { return d.name; }).join(', '), firmware: m.firmware, cpus: m.cpus, memory_mb: m.memory_mb } });
    ev(t0, 'manager', 0, 'job.create', 'ok', 'info', 'job created for source "' + src.name + '"', { f: { destination: j.destination, disks: (j.spec.disk_mb || []).length, firmware: j.spec.firmware, path: j.path } });
    this.preflight(m).forEach(function (w, k) { ev(t0 + 20 + k, 'manager', 0, 'preflight', w === 'no problems found' ? 'ok' : '', w === 'no problems found' ? 'info' : 'warn', 'preflight: ' + w); });
    var failedStep = j.failed_step || '';
    at = t0 + 40000;
    if (j.vm || failedStep === 'provision.check') {
      if (hci) {
        ev(at, 'manager', 0, 'provision.check', 'start', 'info', 'checking ' + j.destination + ': datastore, network, boot image');
        api(at + 300, '/vapi/json/public_key', 200, 41); api(at + 700, '/vapi/extjs/access/ticket', 200, 233, { method: 'POST' });
        api(at + 1200, '/vapi/extjs/vtpstorage/storagetree', 200, 88); api(at + 1500, '/vapi/extjs/network/v1.0/evswitches', 200, 52);
        if (failedStep === 'provision.check') {
          ev(at + 1900, 'manager', 0, 'provision.check', 'fail', 'error', 'destination check failed', { dur: 1900, err: j.detail.replace(/^the new VM could not be created: /, ''), f: { storage: 'datastore-a', need_gb: 120, free_gb: 96 } });
        } else {
          api(at + 1800, '/vapi/json/vtpstorage/isolist', 200, 120);
          ev(at + 2100, 'manager', 0, 'provision.check', 'ok', 'info', 'destination check passed', { dur: 2100, f: { storage: 'datastore-a', network: 'Production-VLAN20', iso: 'hcimig-site.iso', hci_version: '6.12.0' } });
          ev(at + 2200, 'manager', 0, 'provision.create', 'start', 'info', 'creating VM "' + j.name + '"');
          api(at + 2500, '/vapi/extjs/cluster/qemu/create', 200, 310, { method: 'POST', params: 'name ostype cores sockets memory boot bootdisk uefi_bios ide0 net0' });
          api(at + 9000, '/vapi/json/log/process', 200, 35, { upid: upid, state: 'done' });
          ev(at + 9100, 'manager', 0, 'provision.create', 'ok', 'info', 'VM created', { dur: 6900, f: { vmid: vmid, upid: upid, name: j.name, cores: j.spec.cpus, memory: j.spec.memory_mb, uefi_bios: j.spec.firmware === 'uefi' ? 1 : 0, disks_gb: (j.spec.disk_mb || []).map(function (x) { return Math.ceil(x / 1024); }).join(','), bus: 'virtio', nic: 'virtio' } });
          if (failedStep === 'provision.power-on') {
            ev(at + 9500, 'manager', 0, 'provision.power-on', 'start', 'info', 'starting the VM from the boot image');
            ev(at + 129500, 'manager', 0, 'provision.power-on', 'fail', 'error', 'starting the VM from the boot image failed', { dur: 120000, err: 'HCI task "power on" timed out after 120s', f: { vmid: vmid } });
          } else {
            ev(at + 9300, 'manager', 0, 'provision.attach-iso', 'ok', 'info', 'boot image attached as CD drive, CD first in boot order', { dur: 180, f: { vmid: vmid, iso: 'hcimig-site.iso' } });
            ev(at + 9500, 'manager', 0, 'provision.power-on', 'start', 'info', 'starting the VM from the boot image');
            api(at + 9700, '/vapi/extjs/cluster/vm/' + vmid + '/status/start', 200, 140, { method: 'POST' });
            ev(at + 21000, 'manager', 0, 'provision.power-on', 'ok', 'info', 'VM is running', { dur: 11500, f: { vmid: vmid } });
          }
        }
      } else {
        ev(at, 'manager', 0, 'provision.create', 'ok', 'info', 'manual destination: instructions shown to the operator', { f: { cpus: j.spec.cpus, memory_mb: j.spec.memory_mb, firmware: j.spec.firmware } });
      }
    }
    if (rcv) {
      at = t0 + 180000;
      ev(at - 30000, 'receiver', 0, 'enroll', 'ok', 'info', 'enrolled with the manager as "' + rcvName + '"', { dur: 90, f: { ips: (rcv.ips || []).join(', '), disks_mb: (rcv.disk_mb || []).join(',') } });
      ev(at, 'manager', 0, 'bind', 'ok', 'info', 'destination VM "' + rcvName + '" bound to this job', { f: { receiver: rcvName, match: manual ? 'only waiting job' : 'MAC address' } });
    }

    // ---- passes
    var disks = m.disks || [], total = disks.reduce(function (a, d) { return a + d.size; }, 0) || 1;
    var relay = j.path === 'relay' || (rcv && (seed % 3 === 0));
    (j.passes || []).forEach(function (p, k) {
      var n = k + 1, st = Date.parse(p.start), running = !p.ok && !p.error, sec = p.seconds || (running ? (now - st) / 1000 : 60);
      var t = st;
      ev(t, 'manager', n, 'pass.start', 'ok', 'info', (p.final ? 'final pass started' : 'copy pass ' + n + ' started'), { f: { final: !!p.final, freeze: p.final ? !!j.freeze : false, path: j.path, compress: true } });
      t += 1200;
      var target = rcv && rcv.ips && rcv.ips[0] ? rcv.ips[0] + ':7443' : '192.168.30.50:7443';
      ev(t, 'source', n, 'connect', 'start', 'info', 'connecting to the destination VM');
      if (relay) {
        ev(t + 4100, 'source', n, 'connect', 'ok', 'info', 'sending through the manager relay', { dur: 4100, f: { mode: 'relay', relay: 'manager.demo.invalid:7443', reason: 'direct ' + target + ' not reachable: dial tcp: i/o timeout' } });
        ev(t + 4300, 'manager', n, 'relay', 'start', 'info', 'relay session opened', { f: { sender: src.name, receiver: rcvName } });
      } else {
        ev(t + 300, 'source', n, 'connect', 'ok', 'info', 'sending directly to the destination VM', { dur: 300, f: { mode: 'direct', target: target } });
      }
      t += 5000;
      if (plat === 'hyperv') {
        t = span(t, 'source', n, 'source.snapshot', 6000 + r() * 4000, 'temporary checkpoint taken', { startMsg: 'taking a temporary checkpoint', f: { checkpoint: 'hcimig-' + j.id + '-' + n, type: 'Production', vm: src.name } });
        ev(t + 200, 'source', n, 'api.hyperv', '', 'debug', 'PowerShell checkpoint → ok', { dur: 5200, f: { op: 'checkpoint', cmdlets: 'Checkpoint-VM, Get-VMSnapshot, Get-VMHardDiskDrive, Get-VHD', ok: true } });
      } else if (plat === 'vmware') {
        t = span(t, 'source', n, 'source.snapshot', 9000 + r() * 5000, 'temporary snapshot taken', { startMsg: 'taking a temporary snapshot', f: { snapshot: 'hcimig-' + j.id, quiesce: !!(p.final && j.freeze), cbt: false } });
        ev(t + 200, 'source', n, 'api.vsphere', '', 'debug', 'CreateSnapshot_Task → success', { dur: 8400, f: { method: 'CreateSnapshot_Task' } });
      } else if (win) {
        if (p.final && HC.core.netShut(j, src)) ev(t, 'source', n, 'source.net-shut', 'ok', 'info', 'this machine\'s network is shut for everything but hcimig: open connections are cut, remote control too. It opens by itself when the cutover does not happen', { dur: 900 });
        t = span(t, 'source', n, 'source.vss', 4000 + r() * 6000, 'one shadow copy set of all volumes, of one point in time, with the applications\' writers', { startMsg: 'making one shadow copy set of all volumes', f: { shadow: { mode: 'writers', volumes: disks.length > 1 ? ['C:', 'D:'] : ['C:'], writers: ['System Writer', 'Registry Writer', 'SqlServerWriter'] } } });
      } else {
        ev(t, 'source', n, 'source.open', 'ok', 'info', plat === 'image' ? 'image files opened' : 'disks opened for a live read', { dur: 40, f: defined({ disks: disks.length, late_moment: p.final && plat === 'linux' ? true : undefined }) });
      }
      var curDisk = running && j.progress ? j.progress.disk : -1, failDisk = p.error ? disks.length - 1 : -1;
      disks.forEach(function (d, di) {
        if (running && di > curDisk) return;
        var share = sec * 1000 * d.size / total, df = { disk: di, disk_name: d.name };
        ev(t, 'source', n, 'disk.open', 'ok', 'info', 'disk ' + (di + 1) + ' (' + d.name + ') opened', { dur: 30, f: Object.assign({ size: d.size, block_kb: 1024, workers: 4 }, df) });
        // the receiver streams its hashes while the sender compares
        span(t + 50, 'receiver', n, 'disk.hash', Math.min(share * 0.2, 400000) + 300, 'destination block hashes sent', { startMsg: 'reading destination disk ' + (di + 1) + ' hashes', sf: df,
          f: Object.assign({ blocks: Math.ceil(d.size / MB), known: n > 1 ? Math.ceil(d.size / MB) : 0, device: '/dev/sd' + 'abcdef'[di] }, df) });
        t += 100;
        var changedShare = Math.round((p.changed || 0) * d.size / total);
        ev(t, 'source', n, 'disk.send', 'start', 'info', 'comparing and sending disk ' + (di + 1) + ' (' + d.name + ')', { f: df });
        var steps = Math.min(6, Math.max(1, Math.floor(share / 30000)));
        var until = di === curDisk ? now - st - (t - st) : share;
        for (var s = 1; s <= steps; s++) {
          var pt = t + until * s / (steps + 1);
          ev(pt, 'source', n, 'disk.send', 'progress', 'debug', 'progress ' + Math.round(s * 100 / (steps + 1)) + '%', { f: Object.assign({ done: Math.round(d.size * s / (steps + 1)), total: d.size, rate: Math.round(d.size / Math.max(1, share / 1000)) }, df) });
        }
        if (di === curDisk) return;
        t += share;
        if (di === failDisk && p.stopped) {
          ev(t, 'source', n, 'disk.send', 'skip', 'info', 'stopped at a block boundary', { dur: share, f: df });
          return;
        }
        if (di === failDisk) {
          ev(t, 'source', n, 'disk.send', 'fail', 'error', 'reading the source disk failed', { dur: share, err: p.error.replace(/ \(what was copied is kept\)$/, ''), f: Object.assign({ offset: 51754352640, read_errors: 3, first_bad_offsets: '51754352640, 51754356736, 51754360832', retries: 20 }, df) });
          return;
        }
        ev(t, 'source', n, 'disk.send', 'ok', 'info', 'disk ' + (di + 1) + ' compared', { dur: share, f: Object.assign({ compared: d.size, changed: changedShare, wire: Math.round(changedShare * 0.37), rate: Math.round(d.size / Math.max(1, share / 1000)), read_errors: p.read_errors || 0 }, df) });
        ev(t + 400, 'receiver', n, 'disk.write', 'ok', 'info', 'disk ' + (di + 1) + ' written and flushed', { dur: 400, f: Object.assign({ written: changedShare, write_errors: 0 }, df) });
        t += 500;
      });
      if (running) return;
      if (p.stopped) {
        ev(t + 300, 'manager', n, 'pass.done', 'skip', 'info', 'copy ' + p.error + ' (what was copied is kept)', { f: { seconds: Math.round(sec) } });
        return;
      }
      if (p.error) {
        ev(t + 300, 'manager', n, 'pass.done', 'fail', 'error', 'the copy failed (what was copied is kept)', { err: p.error, f: { seconds: Math.round(sec) } });
        return;
      }
      if (plat === 'vmware') ev(t + 200, 'source', n, 'source.snapshot-remove', 'ok', 'info', 'temporary snapshot removed', { dur: 3100, f: p.stood });
      if (plat === 'hyperv') {
        ev(t + 100, 'source', n, 'hyperv.read', '', 'info', 'disk reads on the host', { f: { files: disks.length, read: p.compared } });
        ev(t + 200, 'source', n, 'source.snapshot-remove', 'ok', 'info', 'temporary checkpoint removed and merged', { dur: 4200, f: { checkpoint: 'hcimig-' + j.id + '-' + n } });
      }
      if (p.final && plat === 'linux') {
        // The end of a running Linux machine's final copy: what was written
        // meanwhile is read again until the copy shows one moment.
        var again = Math.min(p.changed || 0, 64 * MB), mom = { at: iso(t + 1500), exact: true, rounds: 2, again_bytes: again };
        ev(t, 'source', n, 'source.moment', 'start', 'info', '', { f: { disks: disks.length, room: 256 * MB, pause: !!j.freeze } });
        if (j.freeze) {
          mom.paused_ms = 640;
          ev(t + 1300, 'source', n, 'source.freeze', 'ok', 'info', 'writes on this machine paused', { dur: 120, f: { late: true, mounts: '/, /boot' } });
          ev(t + 1940, 'source', n, 'source.thaw', 'ok', 'info', 'writes on this machine go on', { dur: 30 });
        }
        ev(t + 1960, 'source', n, 'source.moment', 'ok', 'info', 'the copy shows this machine as it was at one moment', { dur: 1960, f: { moment: mom } });
        t += 2000;
      }
      if (relay) ev(t + 250, 'manager', n, 'relay', 'ok', 'info', 'relay session closed', { f: { bytes_to_receiver: p.wire, bytes_to_sender: Math.round(total / MB) * 32 } });
      if (p.final) {
        t = self.trailFinalize(ev, n, t + 500, j, m, win, p.finalized === false || failedStep === 'finalize.initramfs');
        var finOK = p.finalized !== false && (failedStep.indexOf('finalize') !== 0 || failedStep === 'finalize.starts'); // that one waits for a person after a finished adaptation
        ev(t + 200, 'receiver', n, 'log.flush', 'ok', 'info', 'trail sent to the manager before reporting the final pass', { dur: 180, f: { events: 412 } });
        ev(t + 600, 'manager', n, 'pass.done', finOK ? 'ok' : 'fail', finOK ? 'info' : 'error', finOK ? 'final pass done, guest adapted' : 'final pass done but adapting the guest failed', { err: finOK ? '' : 'finalize reported a failed step', f: { seconds: Math.round(sec), compared: p.compared, changed: p.changed, wire: p.wire } });
        if (!finOK) return;
        t += 1000;
        var rm = src.removal;
        if (rm && rm.state === 'unreachable') ev(t, 'manager', n, 'cleanup.agent', 'skip', 'warn', src.name + ' is not reporting in, so the hcimig agent could not be removed from it; run this on it: ' + rm.command, { f: { command: rm.command } });
        else if (rm) {
          ev(t, 'manager', n, 'cleanup.agent', 'start', 'info', 'the hcimig agent on ' + src.name + ' told to remove itself', { f: { program: src.agent_files.program } });
          if (rm.result) ev(t + 900, 'source', n, 'cleanup.agent', rm.state === 'refused' ? 'fail' : 'ok', rm.state === 'removed' ? 'info' : 'warn', rm.state === 'removed' ? 'hcimig removed from this machine' : rm.state === 'partial' ? 'hcimig removed from this machine, except what is listed' : 'hcimig not removed',
            { dur: 120, err: rm.state === 'refused' ? rm.detail : '', f: defined({ removed: rm.result.removed, left: rm.result.left, program: rm.result.program }) });
        }
        // A destination a person operates: the source is told first. One hcimig
        // operates: the new VM is switched first, the source is told only when
        // that worked, and the new VM is started when the source is off.
        if (j.shutdown_source && manual) ev(t + 1000, 'manager', n, 'power.source-off', 'ok', 'info', 'source told to shut down', { f: { source: src.name } });
        if (manual) {
          ev(t + 100, 'manager', n, 'boot.switch-to-disk', 'skip', 'info', 'manual destination: switch the boot order by hand', {});
          return;
        }
        ev(t + 100, 'manager', n, 'boot.switch-to-disk', 'start', 'info', 'powering off, removing the ISO, booting from disk 1', { f: { vmid: vmid } });
        api(t + 300, '/vapi/extjs/cluster/vm/' + vmid + '/status/stop', 200, 120, { method: 'POST' });
        if (failedStep === 'boot.switch-to-disk') {
          ev(t + 120400, 'manager', n, 'boot.switch-to-disk', 'fail', 'error', 'switching to disk boot failed', { dur: 120300, err: 'HCI task "power off" timed out after 120s', f: { vmid: vmid, upid: upid.replace('qmcreate', 'qmstop'), state: 'running' } });
          return;
        }
        api(t + 9000, '/vapi/extjs/cluster/vm/' + vmid + '/edit', 200, 260, { method: 'PUT', params: 'ide2 boot bootdisk' });
        ev(t + 9800, 'manager', n, 'boot.switch-to-disk', 'ok', 'info', 'VM boots from disk 1', { dur: 9700, f: { vmid: vmid, boot: 'cd', bootdisk: 'ide0', ide2: 'none' } });
        if (j.shutdown_source) ev(t + 20000, 'manager', n, 'power.source-off', 'ok', 'info', 'the source is off (it said so after 10s); the new VM was started then', { dur: 10000, f: { source: src.name } });
        if (j.start_destination) ev(t + (j.shutdown_source ? 31000 : 21000), 'manager', n, 'power.dest-on', 'ok', 'info', 'new VM started from its own disk', { dur: 11000, f: { vmid: vmid } });
      } else {
        ev(t + 300, 'manager', n, 'pass.done', 'ok', 'info', 'pass done', { f: { seconds: Math.round(sec), compared: p.compared, changed: p.changed, wire: p.wire, read_errors: p.read_errors || 0 } });
      }
    });
    if (j.interval_min > 0 && j.state !== 'done') ev(now - 400, 'manager', (j.passes || []).length, 'schedule', '', 'debug', 'next copy scheduled', { f: { interval_min: j.interval_min, next: j.next_sync } });
    out.sort(function (a, b) { return a.at - b.at; });
    var last = 0, seqs = {};
    return out.map(function (e) {
      var rt = Math.max(e.at, last + 1); last = rt;
      seqs[e.nid] = (seqs[e.nid] || 0) + 1;
      var nodeOff = (self.nodes[e.nid] && self.nodes[e.nid].clock_off_ms) || 0;
      var x = { t: iso(e.at - nodeOff - (e.role === 'receiver' ? 1300 : e.role === 'source' ? -400 : 0)), rt: iso(rt), seq: seqs[e.nid], node: e.node, nid: e.nid, role: e.role, job: e.job, pass: e.pass, step: e.step, level: e.level, msg: e.msg };
      ['ph', 'dur_ms', 'err', 'f'].forEach(function (k) { if (e[k] != null && e[k] !== '') x[k] = e[k]; });
      return x;
    });
  };
  // The guest adaptation, as finalize.sh reports it.
  W.trailFinalize = function (ev, n, t, j, m, win, fail) {
    var raw = function (line) { ev(t, 'receiver', n, 'finalize.output', '', 'debug', line); t += 40; };
    var sub = function (step, ms, msg, o) {
      o = o || {};
      raw('##hcimig step=' + step.replace('finalize.', '') + ' status=start');
      (o.lines || []).forEach(raw);
      t += ms;
      ev(t, 'receiver', n, step, o.err ? 'fail' : o.skip ? 'skip' : 'ok', o.err ? 'error' : o.warn ? 'warn' : 'info', msg, { dur: ms, err: o.err, f: o.f });
      raw('##hcimig step=' + step.replace('finalize.', '') + ' status=' + (o.err ? 'fail' : o.skip ? 'skip' : 'ok') + ' msg=' + msg);
    };
    var start = t, kern = /suse/i.test(m.os) ? '5.14.21-150500.55.36-default' : /centos|7\.9/i.test(m.os) ? '3.10.0-1160.el7.x86_64' : '5.14.0-427.el9.x86_64';
    ev(t, 'receiver', n, 'finalize', 'start', 'info', 'adapting the guest to the new hardware');
    raw('[finalize] source: ' + j.name + ' / ' + m.os + ' / ' + m.firmware + ', ' + (m.disks || []).length + ' disk(s)');
    sub('finalize.partitions', 2100, 'partition tables re-read', { f: { table: m.firmware === 'uefi' ? 'gpt' : 'mbr', gpt_backup_moved: m.firmware === 'uefi' } });
    sub('finalize.scan', 1400, 'filesystems found', { lines: ['[finalize] partitions found: /dev/sda1 /dev/sda2' + ((m.disks || []).length > 1 ? ' /dev/sdb1' : '')], f: { devices: '/dev/sda1 /dev/sda2', esp: m.firmware === 'uefi' } });
    if (win) {
      sub('finalize.detect', 900, 'Windows system volume found', { f: { os: m.os, volume: '/dev/sda2', controlset: 'ControlSet001' } });
      sub('finalize.mount', 2300, 'mounted read-write with ntfs3', { f: { device: '/dev/sda2', fs: 'ntfs' } });
      sub('finalize.registry', 3800, 'boot-start enabled for inbox storage drivers', { lines: ['[finalize] Windows: boot-start enabled for inbox storage drivers: atapi intelide pciide msahci storahci (ControlSet001)'], f: { drivers: 'atapi intelide pciide msahci storahci', backup: 'SYSTEM.hcimig-bak' } });
    } else {
      sub('finalize.detect', 700, 'Linux root found', { lines: ['[finalize] Linux root on /dev/sda2: ' + m.os], f: { distro: m.os, kernels: kern, initramfs_tool: 'dracut', bootloader: m.firmware === 'uefi' ? 'grub2-efi' : 'grub2', root: '/dev/sda2' } });
      sub('finalize.mount', 600, 'root and /boot mounted', { f: { root: '/dev/sda2', boot: '/dev/sda1' } });
      if (fail) {
        sub('finalize.initramfs', 48000, 'the initramfs was not rebuilt (tool: dracut); see the WARN lines', { lines: ['[finalize] WARN: dracut failed for kernel ' + kern + ': dracut-install: Failed to find module \'virtio_blk\'', '[finalize] WARN: the initramfs was not rebuilt. If the new VM does not find its root disk, start its rescue kernel entry'],
          err: 'dracut failed for kernel ' + kern + ': dracut-install: Failed to find module \'virtio_blk\' (exit 1)', f: { tool: 'dracut', kernel: kern, image: '/boot/initrd-' + kern, exit: 1 } });
      } else {
        sub('finalize.initramfs', 41000, 'initramfs rebuilt with dracut', { lines: ['[finalize] initramfs rebuilt with dracut: /boot/initramfs-' + kern + '.img'], f: { tool: 'dracut', kernel: kern, image: '/boot/initramfs-' + kern + '.img' } });
      }
      sub('finalize.fstab', 300, '1 line changed', { lines: ['[finalize] /etc/fstab: /dev/sda1 -> UUID=3f1c9a2e-77b0-4c1e-9d5a-0a8b2c4d6e01'], f: { before: '/dev/sda1 /boot xfs defaults 0 0', after: 'UUID=3f1c9a2e-77b0-4c1e-9d5a-0a8b2c4d6e01 /boot xfs defaults 0 0' } });
      sub('finalize.grub', 200, 'boot loader already uses UUID=', { skip: true, f: { files: '/etc/default/grub /boot/grub2/grub.cfg' } });
      sub('finalize.nics', 150, 'interface names pinned to the new MAC addresses', { f: { keep_mac: !!j.keep_mac } });
    }
    var gc = j.guest_cleanup;
    if (gc && gc.state !== 'kept') {
      sub('finalize.agent-cleanup', 260, gc.state === 'not-run' ? 'not reached' : 'copy of the hcimig agent: ' + (gc.removed || []).length + ' removed, ' + (gc.not_found || []).length + ' not found, 0 refused, ' + (gc.skipped || []).length + ' skipped',
        { lines: (gc.removed || []).map(function (x) { return '[finalize] agent cleanup: removed ' + x; }).concat((gc.skipped || []).map(function (x) { return '[finalize] agent cleanup: skipped ' + x; })), f: defined({ removed: gc.removed, skipped: gc.skipped }) });
    }
    if (m.firmware === 'uefi') sub('finalize.uefi', 700, 'fallback loader EFI/BOOT/BOOTX64.EFI installed', { f: { esp: '/dev/sda1', loader: win ? 'bootmgfw.efi' : 'shimx64.efi' } });
    sub('finalize.unmount', 1200, 'all guest filesystems unmounted', {});
    sub('finalize.cleanup', 400, 'volume groups and md arrays stopped', {});
    raw(fail ? '[finalize] finished with 2 warning(s) - read the WARN lines above before booting the VM' : '[finalize] finished: guest adapted, no warnings');
    ev(t, 'receiver', n, 'finalize', fail ? 'fail' : 'ok', fail ? 'error' : 'info', fail ? 'guest adaptation finished with a failed step' : 'guest adapted for the new hardware', { dur: t - start, err: fail ? 'finalize.initramfs failed' : '', f: { warnings: fail ? 2 : 0 } });
    return t;
  };
  W.trail = function (id, q) {
    var j = this.jobs[id];
    if (!j) throw fail('no such job', 404);
    var min = LEVELS[q.level] != null ? LEVELS[q.level] : 1, limit = parseInt(q.limit, 10) || 2000;
    var evs = this.trailEvents(j).filter(function (e) {
      return LEVELS[e.level] >= min && (!q.step || e.step === q.step || e.step.indexOf(q.step + '.') === 0) && (!q.since || e.rt > q.since);
    });
    var more = !q.since && evs.length > limit;
    if (more) evs = evs.slice(evs.length - limit);
    return { job: id, events: evs, more: more };
  };

  // What a program on such a machine works with, and no copy brings along.
  var KEY = [{ kind: 'licence-key', name: 'Sentinel HL (SafeNet Inc.)' }], PORT = [{ kind: 'port', name: 'ttyUSB0', on: 'FT232R USB UART', by: 'node' }];
  // An ordinary working day at one site: what a reviewer should see first.
  // seedStory below has every state there is (?demo=1&all=1).
  W.seedDay = function () {
    this.connections();
    delete this.conns['hci-cnx.lab.local']; delete this.conns['hci-new.lab.local'];
    for (var d in this.dests) { var p = this.dests[d].params; if (p && p.connection && !this.conns[p.connection]) delete this.dests[d]; }
    var a = this.agent.bind(this), J = this.job.bind(this);
    J(a('erp-db01', 'Windows Server 2019 Standard', 'windows', 'uefi', 8, 32, [80, 200], { machine: { attached: KEY, stand_ins: [{ kind: 'cluster', name: 'ERPCL', with: ['erp-db02'], addrs: ['10.20.4.50'] }] } }), { state: 'synced', interval: 30, shutdown: true, keepMac: true, ageMin: 400,
      passes: [[212, 190, 5040], [92, 1.6, 480], [28, 1.2, 420]] });
    J(a('fileserver', 'Windows Server 2016 Datacenter', 'windows', 'bios', 4, 16, [60, 1200], { offlineMin: 15 }), { state: 'synced', interval: 60, ageMin: 900,
      passes: [[700, 820, 20100], [80, 9.4, 1300]] }).versions = { states: 41, since: iso(this.now - 84 * 86400000) };
    a('mail-gw', 'CentOS Linux 7.9.2009', 'linux', 'bios', 2, 4, [60]);
    J(a('fin-hv', 'Windows Server 2019 Standard', 'hyperv', 'uefi', 4, 16, [100, 60], { vm: '5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e01', machine: { attached: [{ kind: 'file-encryption', name: 'Example File Guard', on: 'exguard' }], restart_wait_since: iso(this.now - 19 * 86400000) } }), { state: 'synced', interval: 60, ageMin: 600,
      passes: [[580, 74, 3100], [50, 0.9, 260]] });
    J(a('web01', 'Ubuntu 24.04.1 LTS', 'vmware', 'bios', 4, 8, [80, 200], { machine: { shutdown_needs: 'VMware Tools', limits: [{ of: 'cpu', max: 2000, unit: 'MHz' }, { of: 'disk', name: 'Hard disk 1', max: 500, unit: 'IOPS' }] } }), { owner: 'Web team', state: 'syncing', progressPct: 42, runningMin: 50, ageMin: 70 });
    // One with a card that gets all VLANs with their tags, as a firewall or a router has.
    var px = a('proxy01', 'Debian GNU/Linux 12 (64-bit)', 'vmware', 'bios', 2, 4, [40]);
    px.machine.nics.push({ name: 'Network adapter 2', mac: '00:50:56:8b:11:3d', addrs: [] });
    px.origin = this.onNets({ site: 'local', connection: 'vcenter.lab.local', platform: 'vsphere', datacenter: 'Datacenter', cluster: 'Cluster-A', host: 'esx-01', folder: 'Production' }, ['DMZ-VLAN40', 'DC-Trunk']);
    var pj = J(px, { state: 'synced', interval: 1440, daily: 30, ageMin: 1700, passes: [[1690, 18, 700], [1650, 0.6, 95], [1610, 0.5, 90]] });
    pj.origin = px.origin; pj.connection = px.origin.connection; this.sayNets(pj);
    J(a('ldap01', 'Oracle Linux Server 8.9', 'linux', 'bios', 2, 4, [40], { byHand: [{ what: 'ldap-web.service (java, port 8080)', fix: 'systemctl enable ldap-web.service', service: 'ldap-web.service' }, { what: 'ldap-sync.service', fix: 'systemctl enable ldap-sync.service', service: 'ldap-sync.service' }, { what: 'route to 10.40.0.0/16 through 192.168.20.254, set by hand', fix: 'add it to the network settings' }] }), { state: 'syncing', progressPct: 70, runningMin: 3, ageMin: 2000, okPassSim: true,
      passes: [[1900, 18, 700], [61, 0.4, 90]] });
    J(a('hr-app', 'Red Hat Enterprise Linux 9.4', 'linux', 'uefi', 4, 16, [100]), { state: 'provisioned', detail: 'waiting for the new VM to boot and report in', ageMin: 3 });
    // One that serves three networks through its one card.
    this.sayNets(J(this.onVLANs(a('kiosk-api', 'Alpine Linux 3.19', 'linux', 'bios', 1, 1, [8]), { 10: '10.20.10.1/24', 30: '10.20.30.1/24', 70: '10.20.70.1/24' }), { state: 'ready', interval: 60, nextMin: 42, ageMin: 15 }));
    J(a('legacy-2008', 'Windows Server 2008 R2 Enterprise', 'windows', 'bios', 2, 8, [60], { offlineMin: 2890 }), { state: 'done', ageMin: 5000, doneMin: 2900, shutdown: true, removal: 'removed', oldTools: [{ name: 'VMware Tools', version: '10.3.10.12406962', state: 'removed', first_start: true, exit: 0, seconds: 74, method: 'edited', why: 'uninstalled at the first start by the vendor\'s own uninstaller (status 0, 74 s); the cached installer was changed first so that it runs off VMware (the parts that ask the VMware host taken out)' }],
      detail: 'the new VM boots from its own disk (IDE disk); fixed IP settings: the new system sets them at its first start (Local Area Connection: 10.20.4.15/24 gw 10.20.4.1 dns 10.20.0.10,10.20.0.11), result in %SystemRoot%\\Temp\\hcimig-net.log',
      passes: [[4900, 41, 2600], [3000, 0.8, 200], [2905, 0.3, 140, true]] });
    J(a('intranet', 'Ubuntu 20.04.6 LTS', 'linux', 'bios', 2, 4, [40], { offlineMin: 6990 }), { state: 'done', ageMin: 9000, doneMin: 7000, removal: 'removed', oldTools: [{ name: 'open-vm-tools', version: '2:11.3.0-2ubuntu0~ubuntu20.04.7', state: 'removed', why: 'packages removed with the system\'s own dpkg: open-vm-tools' }], passes: [[8800, 22, 900], [7010, 0.2, 60, true]] });
  };

  W.seedStory = function () {
    this.connections();
    this.notices = [{ id: 'clock-destination', text: 'The clock of HCI "HCI Bangkok" is 4 min ahead of the manager\'s. New VMs start with it. Set a time server in HCI.',
      text_th: 'นาฬิกาของ HCI "HCI Bangkok" เร็วกว่าของ manager 4 นาที VM ใหม่จะเริ่มด้วยเวลานี้ ให้ตั้ง time server ใน HCI' }];
    this.hciFailedRecord();
    var a = this.agent.bind(this), J = this.job.bind(this);
    J(a('erp-db01', 'Windows Server 2019 Standard', 'windows', 'uefi', 8, 32, [80, 200], { older: true, updateWaits: 5400, machine: { attached: KEY } }), { state: 'synced', interval: 30, shutdown: true, keepMac: true, ageMin: 400,
      roles: [{ kind: 'sql-server', name: 'MSSQLSERVER', evidence: 'service MSSQLSERVER', stop: ['SQLSERVERAGENT', 'MSSQLSERVER'] }],
      passX: { 0: { unused: 61, unused_read: 1.2 }, 1: { written_during: 0.3 } }, passes: [[212, 190, 5040], [92, 1.6, 480], [28, 1.2, 420]] });
    J(a('web01', 'Ubuntu 24.04.1 LTS', 'vmware', 'bios', 4, 8, [80, 200], { machine: { host: 'esx-bkk-02', limits: [{ of: 'cpu', max: 2000, unit: 'MHz' }, { of: 'disk', name: 'Hard disk 1', max: 500, unit: 'IOPS' }] } }), { owner: 'Web team', state: 'syncing', progressPct: 42, runningMin: 50, ageMin: 70 });
    J(a('fin-hv', 'Windows Server 2019 Standard', 'hyperv', 'uefi', 4, 16, [100, 60], { vm: '5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e01' }), { state: 'synced', interval: 60, ageMin: 600,
      unreadable: 4, passes: [[580, 74, 3100], [50, 0.9, 260]] });
    J(a('fileserver', 'Windows Server 2016 Datacenter', 'windows', 'bios', 4, 16, [60, 1200], { offlineMin: 15, clockOff: 10 }), { state: 'synced', interval: 60, ageMin: 900,
      passX: { 0: { fs_free: 610 } }, passes: [[700, 820, 20100], [80, 9.4, 1300]] }).versions = { states: 41, since: iso(this.now - 84 * 86400000) };
    J(a('hr-app', 'Red Hat Enterprise Linux 9.4', 'linux', 'uefi', 4, 16, [100], { updating: 2 }), { state: 'provisioned', detail: 'waiting for the new VM to boot and report in', ageMin: 3 });
    // At another site, joined by a VPN; other machines were copied from there.
    Object.assign(a('mail-gw', 'CentOS Linux 7.9.2009', 'linux', 'bios', 2, 4, [60]), { round_ms: 14.2, far: { rate: 4.3e6 } }).machine.disks[0].free = 22 * GB;
    J(a('crm-app', 'Debian GNU/Linux 12 (bookworm)', 'linux', 'bios', 2, 8, [120]), { state: 'synced', dest: 'manual', interval: 0, freeze: false, ageMin: 1500,
      passes: [[1400, 64, 2100], [600, 2.2, 310]] });
    J(a('billing', 'Windows Server 2012 R2 Standard', 'windows', 'bios', 4, 12, [100, 300]), { state: 'failed', interval: 0, ageMin: 240,
      detail: 'PhysicalDrive1: the source disk stopped answering during the copy (at 48.2 GiB: what was read moments before can no longer be read: The device is not ready). The disk is gone, or a program removed the snapshot or shadow copy that it was read from. Nothing was replaced by zeros, and what was copied is kept',
      passes: [[100, 41, 3300, false, false, 'PhysicalDrive1: the source disk stopped answering during the copy (at 48.2 GiB: what was read moments before can no longer be read: The device is not ready). The disk is gone, or a program removed the snapshot or shadow copy that it was read from. Nothing was replaced by zeros, and what was copied is kept']], failedStep: 'disk.send' });
    // Finished machines, one per state of their Clean up block.
    J(a('legacy-2008', 'Windows Server 2008 R2 Enterprise', 'windows', 'bios', 2, 8, [60], { offlineMin: 2800 }), { state: 'done', dest: 'manual', ageMin: 5000, doneMin: 2900, removal: 'unreachable', guest: 'removed',
      passes: [[4900, 41, 2600], [3000, 0.8, 200], [2905, 0.3, 140, true]] });
    J(a('intranet', 'Ubuntu 20.04.6 LTS', 'linux', 'bios', 2, 4, [40], { offlineMin: 6990 }), { state: 'done', ageMin: 9000, doneMin: 7000, users: 'all', calls: 'all', web: 'all', clock: 'set', own: 'all', shutdown: true, removal: 'removed', passes: [[8800, 22, 900], [7010, 0.2, 60, true]] });
    J(a('old-crm', 'Rocky Linux 8.9 (Green Obsidian)', 'linux', 'bios', 2, 8, [60]), { state: 'done', ageMin: 4000, doneMin: 1500, keepAgent: true, check: 'look', passes: [[3900, 30, 1200], [1505, 0.2, 80, true]] });
    J(a('pay-gw', 'Debian GNU/Linux 11 (bullseye)', 'linux', 'bios', 2, 4, [30]), { state: 'done', ageMin: 4000, doneMin: 1400, guest: 'nothing', tools: 'waiting', passes: [[3900, 12, 600], [1405, 0.1, 60, true]] });
    var hr = a('hr-old', 'Windows Server 2016 Standard', 'windows', 'bios', 4, 8, [80]);
    hr.machine.disks[0].holds = [{ at: 'C:', size: 50 * GB, used: 31 * GB }, { at: 'D:', label: 'HR', size: 29 * GB, used: 18 * GB }];
    J(hr, { state: 'done', ageMin: 4000, doneMin: 1300, users: 'part', calls: 'part', desk: 'scans', activated: true, removal: 'partial', guest: 'partial', oldTools: [{ name: 'VMware Tools', version: '11.3.5.18557794', state: 'failed', first_start: true, exit: 1603, seconds: 212, method: 'edited', why: 'the vendor\'s uninstaller did not remove it (status 1603, 212 s). Its services stay disabled. Uninstall it at the new VM\'s console (Programs and Features); the uninstall\'s account is %SystemRoot%\\Temp\\hcimig-oldtools.log and the installer\'s own log %SystemRoot%\\hcimig-oldtools\\msiexec-uninstall.log' }], passes: [[3900, 40, 1900], [1305, 0.4, 120, true]] });
    J(a('mail-old', 'Ubuntu 18.04.6 LTS', 'linux', 'bios', 2, 4, [40]), { state: 'done', ageMin: 400, doneMin: 2, udp: 'back', clock: 'wait', own: 'wait', removal: 'removing', passes: [[390, 20, 900], [3, 0.1, 50, true]] });
    J(this.onVLANs(a('docs-srv', 'CentOS Linux 7.9.2009', 'linux', 'bios', 2, 4, [40]), { 40: '10.20.40.1/24', 41: '10.20.41.1/24' }), { state: 'done', ageMin: 4000, doneMin: 1200, udp: 'look', web: 'part', calls: 'look', clock: 'look', own: 'look', drives: '/srv/docs (27.9 GiB)', removal: 'refused', guest: 'not-run', passes: [[3900, 15, 700], [1205, 0.1, 60, true]] });
    J(a('files-old', 'Ubuntu 16.04.7 LTS', 'linux', 'bios', 2, 4, [40], { oldAgent: true }), { state: 'done', ageMin: 9000, doneMin: 8000, passes: [[8900, 20, 800], [8010, 0.1, 60, true]] });
    J(a('fin-secure', 'Microsoft Windows Server 2019 (64-bit)', 'vmware', 'uefi', 4, 8, [80]), { state: 'done', ageMin: 3000, doneMin: 900, notAdapted: 'bitlocker', detail: 'the new VM boots from its own disk (IDE disk)', passes: [[2900, 35, 1500], [905, 0.2, 70, true]] });
    J(a('vm-archive', 'Ubuntu 22.04.4 LTS', 'vmware', 'bios', 2, 4, [100]), { state: 'done', lostAddr: '192.0.2.77', ageMin: 3000, doneMin: 1000, passes: [[2900, 60, 2000], [1005, 0.3, 90, true]] });
    J(a('hv-test', 'Windows Server 2019 Standard', 'hyperv', 'uefi', 2, 4, [60], { vm: '5f1c2a90-6b1e-4c1a-9d10-0a1b2c3d4e04' }), { state: 'done', ageMin: 3000, doneMin: 900, shutdown: true, cameBack: 35, passes: [[2900, 30, 1400], [905, 0.2, 80, true]] });
    // Two that record the pictures of cameras: one waits to be set up, the other is copied, and its disk of recordings is
    // full and written over again and again.
    var cam = a('cctv-rec', 'Windows Server 2019 Standard', 'windows', 'uefi', 4, 16, [120, 7450, 200]);
    Object.assign(cam.machine.disks[1], { holds: [{ at: 'D:', label: 'Recordings', size: 7449 * GB, used: 7310 * GB }], shares: ['Export'] });
    Object.assign(cam.machine.disks[2], { holds: [{ at: 'E:', label: 'SQL', size: 199 * GB, used: 64 * GB }], not_empty: { why: 'data', who: 'SQL Server VMS', on: 'E:' } });
    var nvr = a('gate-nvr', 'Ubuntu 22.04.4 LTS', 'linux', 'bios', 4, 8, [60, 3726]);
    nvr.machine.disks[1].holds = [{ at: '/srv/rec', size: 3667 * GB, used: 3590 * GB }];
    J(nvr, { state: 'synced', freeze: true, interval: 720, ageMin: 3000, passes: [[2900, 3740, 61000], [1450, 340, 5600], [700, 352, 5800]] }).written_over = [{ disk: 'sdb', day: 690 * GB, copies: 2 }];
    var prn = a('print-srv', 'Windows Server 2022 Standard', 'windows', 'uefi', 2, 4, [80], { byHand: [{ what: 'a program in somebody\'s session (labels, connected to 192.168.20.71)', fix: 'give it a service of its own, or it starts again only when that person signs in', desk: 'labels' }], machine: { usb_disks: [{ index: 1, name: 'PhysicalDrive1', size: 3726 * GB, bus: 'usb', shares: ['Scan'] }] } });
    prn.used_by = 34; prn.machine.nics[0].dhcp = prn.remote; // the PCs print at an address that it has from DHCP
    J(prn, { state: 'new', ageMin: 6 });
    J(a('dev-box', 'Rocky Linux 9.3 (Blue Onyx)', 'linux', 'bios', 4, 8, [120, 40]), { state: 'provisioned', dest: 'manual', detail: 'waiting for you to create the VM and start it from the hcimig boot image', ageMin: 30 });
    this.receiver('hcimig-3f2a', [122, 42]);
    this.receiver('hcimig-91c0', [40]).usb_disks = [{ name: 'sdb', size: 3726 * GB }]; // a physical machine
    var lic = a('monitoring', 'Ubuntu 22.04.4 LTS', 'linux', 'bios', 2, 4, [50]); // and it gives out licences, by the address of its card
    J(lic, { state: 'ready', interval: 0, ageMin: 20, roles: [{ kind: 'licence-service', name: 'FlexNet', evidence: 'service flexnet.service', hosts: [{ kind: 'mac', value: lic.machine.nics[0].mac }] }] });
    J(a('queue-db', 'Ubuntu Linux (64-bit)', 'vmware', 'bios', 4, 8, [120], { machine: { host: 'esx-bkk-02' } }), { state: 'ready', interval: 30, ageMin: 6, queuedBehind: 'web01' });
    J(a('ldap01', 'Oracle Linux Server 8.9', 'linux', 'bios', 2, 4, [40]), { state: 'syncing', progressPct: 70, runningMin: 3, ageMin: 2000, okPassSim: true, link: { gives: true, rate: 310000, best: 2400000, held_ms: 95000 },
      passes: [[1900, 18, 700], [61, 0.4, 90]] });
    J(a('ad-dc02', 'Windows Server 2019 Standard', 'windows', 'bios', 2, 8, [60]), { state: 'cutover', progressPct: 63, runningMin: 2, ageMin: 3000, shutdown: true,
      passes: [[2900, 30, 1500], [33, 0.3, 80]] });
    J(a('wiki', 'Debian GNU/Linux 11 (bullseye)', 'linux', 'bios', 2, 4, [120]), { state: 'failed', noVm: true, ageMin: 12, dest: 'HCI Bangkok',
      detail: 'the new VM could not be created: datastore datastore-a has 96 GB free but the disks need up to 120 GB', failedStep: 'provision.check' });
    J(Object.assign(a('pos-db', 'SUSE Linux Enterprise Server 15 SP5', 'linux', 'uefi', 4, 16, [100]), { round_ms: 21.4, far: { rate: 4.3e6 } }), { state: 'failed', ageMin: 3000, shutdown: false,
      roles: [{ kind: 'postgresql', evidence: 'starts with the system: postgresql.service; running: postgres', stop: ['postgresql.service'] }],
      detail: 'everything is copied, but the copied system could not be prepared for the new VM: the log says why. Fix that and cut over again, or start the new VM from its own disk as it is',
      passes: [[2900, 45, 1800], [120, 1.1, 300], [20, 0.2, 140, true, true, '', 0, true]],
      log: ['WARN dracut: module virtio_blk not found for kernel 5.14.21-150500.55.36-default', 'finalize: initramfs rebuild FAILED (exit 1)'], failedStep: 'finalize.initramfs' });
    J(a('ticketing', 'Ubuntu 22.04.4 LTS', 'linux', 'bios', 4, 8, [80]), { state: 'failed', ageMin: 3000,
      detail: 'the new VM is ready but could not be switched to its own disk: HCI task "power off" timed out after 120s. Nothing was done to the source: it still runs, on the network, with hcimig on it',
      passes: [[2900, 38, 1500], [15, 0.2, 90, true]], failedStep: 'boot.switch-to-disk' });
    J(a('reports', 'Windows Server 2016 Standard', 'windows', 'bios', 4, 8, [100], { writes: ['histd', 'PlantHistorySvc'], machine: { attached: [{ kind: 'card-choice', name: 'PlantHistory\\Collector', on: 'Machines' }],
      nics: [{ name: 'Ethernet0', mac: '00:50:56:8b:11:2c', addrs: ['192.168.20.41/24'] }, { name: 'Machines', mac: '00:50:56:8b:11:2d', addrs: ['192.0.2.41/24'] }] } }), { state: 'synced', interval: 30, rcvOffline: 12, ageMin: 3000, worksWith: '192.168.20.71 (port 5672, orders), 203.0.113.40 (port 22, winscp)',
      passes: [[2900, 51, 2400], [40, 0.9, 180]] });
    J(a('kiosk-api', 'Alpine Linux 3.19', 'linux', 'bios', 1, 1, [8], { machine: { attached: PORT } }), { state: 'ready', interval: 60, nextMin: 42, ageMin: 15, moves: HQ, addrs: [{ address: '192.168.40.31/24', dns: ['192.168.40.53'] }] });
    J(a('erp-app02', 'Windows Server 2019 Standard', 'windows', 'uefi', 8, 16, [120]), { state: 'failed', noRcv: true, ageMin: 50, dest: 'HCI Bangkok',
      detail: 'the new VM was created but could not be started from the boot image: HCI task "power on" timed out after 120s', failedStep: 'provision.power-on' });
    a('old-scanner', 'Windows Server 2003 R2', 'image', 'bios', 1, 2, [20], { offlineMin: 180 });
    // A machine at another site (over the internet) whose pass lost its
    // connection: the manager tries again by itself.
    this.wanOn(true);
    var br = a('branch-pos', 'Ubuntu 22.04.4 LTS', 'linux', 'bios', 2, 4, [60]);
    br.wan = true; br.remote = '198.51.100.23';
    var rj = J(br, { state: 'failed', ageMin: 600, interval: 60, moves: HQ,
      passes: [[500, 12, 1900], [6, 0.3, 140, false, false, 'giving up after 21 attempts: read tcp 10.0.0.5:8444->198.51.100.23:51522: connection reset by peer']], failedStep: 'pass.done' });
    this.retryLater(rj, 2, 4);
  };
  // WAN switched on with a public address; connected: a remote machine has reported in.
  W.wanOn = function (connected) {
    var now = this.now;
    this.wan = { enabled: true, listen: ':8444', public_address: 'mgr.example.com:443', allow: [], connected: !!connected, last_remote: connected ? iso(now - 60000) : null };
    if (connected) this.codes = [
      { id: 'c' + (this.seq++), created: iso(now - 26 * 3600000), expires: iso(now - 2 * 3600000), max_uses: 1, uses: 1, for: 'linux', note: '', state: 'used', rejoin: false,
        used_by: [{ name: 'branch-pos', kind: 'agent', remote: '198.51.100.23', at: iso(now - 25 * 3600000) }] },
      { id: 'c' + (this.seq++), created: iso(now - 3600000), expires: iso(now + 23 * 3600000), max_uses: 1, uses: 0, for: 'windows', note: '', state: 'active', rejoin: false, used_by: [] },
      { id: 'c' + (this.seq++), created: iso(now - 40 * 3600000), expires: iso(now - 16 * 3600000), max_uses: 1, uses: 0, for: 'hyperv', note: '', state: 'expired', rejoin: false, used_by: [] }];
  };
  W.retryLater = function (j, n, inMin) {
    var at = Date.now() + inMin * 60000, d = new Date(at), p = function (x) { return (x < 10 ? '0' : '') + x; };
    j.retry_no = n; j.retry_max = 5; j.retry_at = iso(at);
    j.detail = 'connection lost \u2014 trying again at ' + p(d.getHours()) + ':' + p(d.getMinutes()) + ' (' + n + ' of 5)';
    this.jobLog(j, Date.now(), 'the copy failed: the connection was lost; ' + j.detail);
  };

  W.seedMany = function (count) {
    this.connections();
    this.wanOn(false);
    var r = rng(count * 7 + 3), self = this;
    var oses = [['Windows Server 2019 Standard', 'windows'], ['Windows Server 2016 Standard', 'windows'], ['Ubuntu 22.04.4 LTS', 'linux'], ['Red Hat Enterprise Linux 8.9', 'linux'], ['Ubuntu 24.04.1 LTS', 'vmware'], ['CentOS Linux 7.9.2009', 'linux'], ['Windows Server 2012 R2 Standard', 'windows']];
    var roles = ['web', 'app', 'db', 'file', 'erp', 'crm', 'hr', 'mail', 'dc', 'print', 'api', 'cache', 'mq', 'log', 'mon', 'build', 'git', 'wiki', 'pos', 'bi'];
    var states = [['done', 30], ['synced', 22], ['syncing', 10], ['ready', 6], ['provisioned', 5], ['new', 5], ['failed', 6], ['idle', 8], ['cutover', 2], ['offline', 6]];
    var sum = states.reduce(function (a, s) { return a + s[1]; }, 0);
    for (var i = 0; i < count; i++) {
      var pick = r() * sum, st = 'done';
      for (var k = 0; k < states.length; k++) { pick -= states[k][1]; if (pick <= 0) { st = states[k][0]; break; } }
      var os = oses[Math.floor(r() * oses.length)], name = roles[i % roles.length] + '-' + (i < 10 ? '0' : '') + i + (r() < 0.3 ? '-bkk' : '');
      var disks = [40 + Math.floor(r() * 8) * 20].concat(r() < 0.4 ? [100 + Math.floor(r() * 10) * 50] : []);
      var src = self.agent(name, os[0], os[1], r() < 0.3 ? 'uefi' : 'bios', 2 + Math.floor(r() * 4) * 2, 4 * (1 + Math.floor(r() * 8)), disks, { offlineMin: st === 'offline' ? 5 + Math.floor(r() * 50) : 0 });
      if (st === 'idle') continue;
      var age = 60 + Math.floor(r() * 20000);
      var o = { state: st === 'offline' ? 'synced' : st, ageMin: age, interval: [0, 30, 60, 240][Math.floor(r() * 4)], dest: r() < 0.15 ? 'manual' : 'HCI Bangkok' };
      if (o.state === 'synced' || o.state === 'done' || o.state === 'cutover') o.passes = [[age - 20, 20 + r() * 300, 900 + r() * 8000], [30 + r() * 200, r() * 4, 60 + r() * 500]];
      if (o.state === 'done') { o.passes.push([20, 0.2, 100, true]); o.doneMin = 10; }
      if (o.state === 'syncing' || o.state === 'cutover') { o.progressPct = Math.floor(r() * 95); o.runningMin = 1 + Math.floor(r() * 60); }
      if (o.state === 'failed') { o.detail = 'the source stopped reporting during the copy: check that it is on and that hcimig still runs on it (what was copied is kept)'; o.passes = [[100, 10 + r() * 40, 900, false, false, o.detail]]; o.failedStep = 'disk.send'; }
      if (o.state === 'provisioned') o.detail = 'waiting for the new VM to boot and report in';
      self.job(src, o);
    }
  };

  // ---------------------------------------------------- a big migration
  // ?demo=1&scale=5000: the size of a large customer, the same every time.
  // At 5000: 300 platform connections at 12 sites (one vCenter with 20,000
  // VMs, about 50,000 VMs in all, 500+ ESXi hosts), 100 Sangfor HCI
  // destinations, collectors at the remote sites, and machines in every
  // state (6% with a problem, 8% ready for cutover, 4% copying, 40% not
  // started, 40% done). Smaller numbers shrink everything in proportion.
  var SCALE_SITES = [['BKK-DC1', 'bkk1', 6], ['BKK-DC2', 'bkk2', 4], ['Chiang Mai', 'cnx', 2], ['Phuket', 'hkt', 1], ['Khon Kaen', 'kkc', 1], ['Rayong', 'ryg', 1],
    ['Chonburi', 'cbi', 1], ['Korat', 'nma', 1], ['Udon Thani', 'udn', 1], ['Hat Yai', 'hdy', 1], ['Phitsanulok', 'plk', 1], ['Surat Thani', 'urt', 1]];
  var SCALE_ROLES = ['web', 'app', 'db', 'file', 'erp', 'crm', 'hr', 'mail', 'dc', 'print', 'api', 'cache', 'mq', 'log', 'mon', 'build', 'git', 'wiki', 'pos', 'bi', 'sap', 'sql', 'citrix', 'k8s', 'jump'];
  var SCALE_GUESTS = [['Microsoft Windows Server 2019 (64-bit)', 'Windows Server 2019 Standard'], ['Microsoft Windows Server 2016 (64-bit)', 'Windows Server 2016 Standard'],
    ['Ubuntu Linux (64-bit)', 'Ubuntu 22.04.4 LTS'], ['Red Hat Enterprise Linux 8 (64-bit)', 'Red Hat Enterprise Linux 8.9'], ['CentOS 7 (64-bit)', 'CentOS Linux 7.9.2009'],
    ['Microsoft Windows Server 2012 (64-bit)', 'Windows Server 2012 R2 Standard'], ['Microsoft Windows Server 2022 (64-bit)', 'Windows Server 2022 Standard']];
  function pad(n, w) { n = String(n); while (n.length < w) n = '0' + n; return n; }
  // The i-th VM of a connection, the same on every call.
  W.scaleVM = function (c, i) {
    var m = c.scale, h = (m.seed * 2654435761 + i * 40503) >>> 0, g = SCALE_GUESTS[h % SCALE_GUESTS.length];
    var cl = m.clusters ? m.clusters[i % m.clusters.length] : null;
    return { ref: (c.kind === 'hyperv' ? '5f1c2a90-' + pad((h % 65536).toString(16), 4) + '-4c1a-9d10-' + pad(i.toString(16), 12) : c.kind === 'nutanix' ? '0005f3c1-' + pad(i.toString(16), 8) : 'vm-' + (1000 + i)),
      name: m.site + '-' + (cl ? cl.short + '-' : '') + SCALE_ROLES[(h >>> 5) % SCALE_ROLES.length] + '-' + pad((m.base || 0) + i, 5),
      power: h % 7 === 0 ? 'poweredOff' : 'poweredOn', guest: c.kind !== 'hyperv' ? g[0] : h % 7 === 0 ? 'Generation ' + (1 + h % 2) : g[1], os: g[1],
      cpus: 2 << (h % 3), memory_mb: 4096 * (1 + (h >>> 3) % 8), disk_bytes: (40 + ((h >>> 7) % 30) * 20) * GB, disks: 1 + (h >>> 11) % 3, snapshots: h % 23 === 0,
      origin: this.scaleOrigin(c, cl, h) };
  };
  // Where the VM is (docs B): site, connection, datacenter > cluster > host, folder, networks.
  W.scaleOrigin = function (c, cl, h) {
    var m = c.scale, role = SCALE_ROLES[(h >>> 5) % SCALE_ROLES.length], k = c.kind;
    var o = { site: c.collector ? c.collector.name : k === 'hyperv' ? c.name : 'local', connection: c.name, platform: k };
    if (k === 'vsphere') {
      o.datacenter = m.siteName; o.cluster = cl ? cl.name : ''; o.host = cl ? cl.hosts[(h >>> 9) % cl.hosts.length] : c.name;
      o.folder = (/^(erp|bi|pay)/.test(role) && h % 2 ? 'Finance' : ['Production', 'Test', 'Infrastructure'][h % 3]) + '/' + role; this.onNets(o, ['DPG-Servers-' + (100 + h % 7)].concat(h % 4 === 0 ? ['DPG-Backup-200'] : role === 'k8s' ? ['DC-Trunk'] : [])); o.datastores = [cl ? 'vsan-' + cl.name : 'datastore1'];
    } else if (k === 'nutanix') { o.cluster = 'PE-' + m.site + '-' + m.seed; o.host = 'ahv-' + m.site + '-' + m.seed + '-n' + (1 + h % 4); this.onNets(o, ['vlan' + (10 + h % 5)]); o.datastores = ['default-container']; }
    else if (k === 'hyperv') { o.host = c.name; this.onNets(o, ['LAN (VLAN ' + [20, 30, 40][h % 3] + ')']); }
    o.at = new Date(Date.now() - 42000).toISOString();
    return o;
  };
  W.seedScale = function (N) {
    var r = rng(N * 31 + 7), self = this, f = N / 5000;
    var many = function (n, min) { return Math.max(min || 1, Math.round(n * f)); };
    this.wanOn(true);
    this.scaleMode = true;
    var siteW = SCALE_SITES.reduce(function (a, s) { return a + s[2]; }, 0);
    var pickSite = function () { var x = r() * siteW; for (var i = 0; i < SCALE_SITES.length; i++) { x -= SCALE_SITES[i][2]; if (x <= 0) return SCALE_SITES[i]; } return SCALE_SITES[0]; };
    var seed = 1, pace = [], conns = [], siteNext = {};
    var collector = function (c, site, remote) {
      var name = 'hcimig-collector-' + site[1] + '-' + pad(seed, 3);
      var n = self.collectorNode(name, '10.' + (40 + SCALE_SITES.indexOf(site)) + '.0.' + (10 + seed % 200));
      n.version = W.VERSION; if (remote) { n.wan = true; n.remote = '203.0.113.' + (seed % 250); }
      c.collector = { name: name, state: 'ready', online: true, place: c.scale.clusters ? c.scale.clusters[0].name : c.name, datastore: 'datastore1', network: 'VM Network', vm_ref: 'vm-9' + seed, vms: 0, ips: [n.ips[0]], progress: 0, late: false, detail: '' };
    };
    var add = function (kind, site, vms, about, extra) {
      seed++;
      var host = kind === 'hyperv' ? 'HV-' + site[1].toUpperCase() + '-' + pad(seed, 3) : kind === 'nutanix' ? 'prism-' + site[1] + '-' + pad(seed, 2) + '.corp.local'
        : (extra && extra.vc ? 'vc-' : 'esx-') + site[1] + '-' + pad(seed, 3) + '.corp.local';
      var c = { name: host, kind: kind, url: kind === 'hyperv' ? '' : 'https://' + host, user: kind === 'vsphere' ? 'administrator@vsphere.local' : 'admin', about: about, unlocked: seed % 37 !== 0, sources: [],
        scale: { seed: seed, site: site[1], siteName: site[0], vms: vms, next: 0 } };
      if (extra && extra.clusters) {
        c.scale.clusters = [];
        for (var k = 0; k < extra.clusters; k++) {
          var cl = { name: site[0].replace(/\s/g, '') + '-Cluster' + pad(k + 1, 2), short: 'c' + pad(k + 1, 2), hosts: [] };
          for (var hh = 0; hh < extra.hosts; hh++) { cl.hosts.push('esx-' + site[1] + '-c' + pad(k + 1, 2) + 'n' + pad(hh + 1, 2) + '.corp.local'); }
          c.scale.clusters.push(cl);
        }
      }
      if (kind === 'hyperv') {
        var hn = self.hypervHost(host, '10.' + (40 + SCALE_SITES.indexOf(site)) + '.5.' + (seed % 250));
        hn.version = W.VERSION;
        c = Object.assign(self.conns[host], { scale: c.scale, unlocked: true });
        c.host.vms = vms;
        if (site[1].indexOf('bkk') !== 0) { hn.wan = true; hn.remote = '203.0.113.' + (seed % 250); }
      }
      // VM numbers run on across a site, so names do not repeat there.
      c.scale.base = siteNext[site[1]] || 0; siteNext[site[1]] = c.scale.base + vms;
      self.conns[host] = c; conns.push(c);
      if (kind === 'vsphere' && (extra && extra.vc || seed % 5 < 2)) collector(c, site, site[1].indexOf('bkk') !== 0);
      return c;
    };
    // The big vCenter, the other vCenters, standalone ESXi, Hyper-V, Nutanix.
    add('vsphere', SCALE_SITES[0], many(20000, 50), 'VMware vCenter Server 7.0.3 build-21477706', { vc: true, clusters: many(40, 2), hosts: 8 });
    for (var i = 0; i < many(17); i++) { var s = SCALE_SITES[i % SCALE_SITES.length]; add('vsphere', s, 300 + Math.floor(r() * 1200), 'VMware vCenter Server ' + ['7.0.3 build-21477706', '8.0.2 build-22617221', '6.7.0 build-19299595'][i % 3], { vc: true, clusters: 2 + i % 3, hosts: 4 + i % 5 }); }
    for (i = 0; i < many(150); i++) add('vsphere', pickSite(), 15 + Math.floor(r() * 45), 'VMware ESXi ' + ['6.5.0 build-4564106', '6.7.0 build-14320388', '7.0.3 build-20328353'][i % 3]);
    for (i = 0; i < many(100); i++) add('hyperv', pickSite(), 8 + Math.floor(r() * 32), 'Hyper-V on Windows Server ' + ['2016 Datacenter', '2019 Datacenter', '2022 Datacenter'][i % 3]);
    for (i = 0; i < many(30); i++) add('nutanix', pickSite(), 100 + Math.floor(r() * 300), 'Nutanix Prism Element 6.' + (5 + i % 4));
    // Every ESXi host: what the manager measured on the ones copies ran from.
    conns.forEach(function (c) {
      var hosts = c.scale.clusters ? [].concat.apply([], c.scale.clusters.map(function (x) { return x.hosts; })) : c.kind === 'vsphere' ? [c.name] : [];
      hosts.forEach(function (h, k) {
        var x = (c.scale.seed * 131 + k * 17) % 10, n = 1 + x % 3;
        pace.push(x < 6 ? { host: h.replace('.corp.local', ''), at_once: n, running: x < 3 ? n : 0, trying: x === 0, mb_s: 30 + x * 11, last: { kind: x % 2 && n > 1 ? 'kept' : 'back', n: n, tried: n + 1, mb_s: 30 + x * 11, before_mb_s: 40, slower: 1 + x / 3, at: iso(self.now - (10 + x * 7) * 60000) } }
          : { host: h.replace('.corp.local', ''), at_once: 1, running: 0, trying: false, mb_s: 0 });
      });
    });
    this.hostPace = pace;
    // 100 HCI clusters, one destination each; a few need a look.
    var dests = [];
    for (i = 0; i < many(100, 2); i++) {
      var ds = SCALE_SITES[i % SCALE_SITES.length], hn2 = 'hci-' + ds[1] + '-c' + pad(Math.floor(i / SCALE_SITES.length) + 1, 2) + '.corp.local';
      this.conns[hn2] = { name: hn2, kind: 'hci', url: 'https://' + hn2, user: 'admin', about: 'Sangfor HCI 6.' + (i % 5 === 0 ? '11.1' : '12.0'), unlocked: i % 41 !== 7, sources: [],
        scale: { seed: 9000 + i, nodes: 3 + i % 6, site: ds[1] } };
      var dn = 'HCI ' + ds[0] + ' C' + pad(Math.floor(i / SCALE_SITES.length) + 1, 2);
      this.dests[dn] = { name: dn, driver: 'hci', params: { connection: hn2, network: ['Production-VLAN20', 'Servers-VLAN110', 'App-VLAN120', 'DB-VLAN130'][i % 4], storage: i % 47 === 3 ? 'SSD-Tier' : 'VirtualDatastore' + (1 + i % 3), iso: 'hcimig-site.iso' } };
      dests.push(dn);
    }
    Object.keys(this.conns).forEach(function (k) { var c = self.conns[k]; if (c.kind !== 'hci' || c.unlocked) c.check = self.connReport(c); });
    Object.keys(this.dests).forEach(function (k) { var d = self.dests[k]; if (d.driver === 'hci') d.check = self.destReport(d, false, true); });
    // The machines: most from vSphere (a third from the big vCenter), the rest
    // from Hyper-V, Nutanix and agents on physical machines.
    var vs = conns.filter(function (c) { return c.kind === 'vsphere'; }), hv = conns.filter(function (c) { return c.kind === 'hyperv'; }), nx = conns.filter(function (c) { return c.kind === 'nutanix'; });
    var from = function () {
      var x = r();
      var list = x < 0.3 ? [conns[0]] : x < 0.8 ? vs : x < 0.88 ? hv : x < 0.95 ? nx : null;
      if (!list) return null;
      for (var t = 0; t < 20; t++) { var c = list[Math.floor(r() * list.length)]; if (c.scale.next < c.scale.vms) return c; }
      return conns[0];
    };
    var plan = [['problem', 6], ['ready', 8], ['copying', 4], ['new', 40], ['done', 40], ['other', 2]];
    var destOf = function (c) {
      var site = c ? c.scale.site : 'bkk1', same = dests.filter(function (d) { return self.dests[d].params.connection.indexOf('hci-' + site + '-') === 0; });
      var l = same.length ? same : dests;
      return l[Math.floor(r() * l.length)];
    };
    for (i = 0; i < N; i++) {
      var x = (i * 100 / N) % 100, kind = 'other', acc = 0;
      for (var p = 0; p < plan.length; p++) { acc += plan[p][1]; if (x < acc) { kind = plan[p][0]; break; } }
      var c = from(), vm, src;
      if (c) {
        vm = this.scaleVM(c, c.scale.next++);
        var plat = c.kind === 'hyperv' ? 'hyperv' : c.kind === 'nutanix' ? 'nutanix' : 'vmware';
        src = this.agent(vm.name, vm.os, plat, r() < 0.3 ? 'uefi' : 'bios', vm.cpus, vm.memory_mb / 1024, [Math.round(vm.disk_bytes / GB)].concat(vm.disks > 1 ? [200] : []),
          { offlineMin: kind === 'problem' && i % 3 === 1 ? 5 + i % 50 : 0,
            machine: i % 23 === 4 && /Windows/.test(vm.os) ? { restart_wait_since: iso(this.now - (2 + i % 40) * 86400000) } : i % 31 === 6 && plat === 'vmware' ? { shutdown_needs: 'VMware Tools' } : null });
        var via = c.kind === 'hyperv' ? c.name : c.collector ? c.collector.name : '';
        if (via) src.via = via; else delete src.via;
        src.origin = vm.origin; src.vm_ref = vm.ref; src.connection = c.name;
        if (i % 211 === 5) src.origin = Object.assign({}, vm.origin, { gone: true });
        c.sources.push({ vm: vm.ref, name: vm.name, running: true, error: '', via: via || undefined, added: true });
      } else {
        var os = SCALE_GUESTS[i % SCALE_GUESTS.length][1], win = /Windows/.test(os);
        src = this.agent(pickSite()[1] + '-phys-' + SCALE_ROLES[i % SCALE_ROLES.length] + '-' + pad(i, 4), os, win ? 'windows' : 'linux', 'bios', 4, 16, [100, 300],
          { offlineMin: kind === 'problem' && i % 3 === 1 ? 20 : 0, machine: i % 3 === 0 ? { attached: win ? KEY : PORT } : null });
      }
      if (kind === 'new') continue;
      var age = 60 + Math.floor(r() * 20000), o = { ageMin: age, interval: [0, 30, 60, 240][i % 4], dest: destOf(c) };
      if (kind === 'problem') {
        if (i % 3 === 1) { o.state = 'synced'; o.passes = [[age - 20, 50, 2000], [40, 1, 200]]; }
        else if (i % 3 === 2) { o.state = 'synced'; o.rcvOffline = 30 + i % 90; o.passes = [[age - 20, 50, 2000], [40, 1, 200]]; }
        else {
          o.state = 'failed';
          var gone = c ? 'the reader of this VM stopped reporting during the copy (what was copied is kept)' : 'the source stopped reporting during the copy: check that it is on and that hcimig still runs on it (what was copied is kept)'; // as away.go silentText
          o.detail = [gone, 'the new VM could not be created: datastore datastore-a has 96 GB free but the disks need up to 420 GB',
            'vmware: creating snapshot "hcimig-20260730T020000Z": vSphere fault NoPermission (missing privilege VirtualMachine.State.CreateSnapshot)', gone][i % 4];
          o.passes = [[100, 10 + r() * 40, 900, false, false, o.detail]]; o.failedStep = ['pass.done', 'provision.check', 'source.snapshot', 'pass.done'][i % 4];
          if (i % 4 === 1) { o.noVm = true; o.passes = []; }
        }
      } else if (kind === 'ready') { o.state = 'synced'; o.passes = [[age - 20, 20 + r() * 300, 900 + r() * 8000], [30 + r() * 200, r() * 4, 60 + r() * 500]]; }
      else if (kind === 'copying') {
        o.state = i % 7 === 0 ? 'cutover' : 'syncing'; o.progressPct = Math.floor(r() * 95); o.runningMin = 1 + Math.floor(r() * 60);
        if (i % 2) o.passes = [[age - 20, 20 + r() * 300, 900 + r() * 8000]];
      } else if (kind === 'done') {
        o.state = 'done'; o.passes = [[age - 20, 20 + r() * 300, 900 + r() * 8000], [30 + r() * 200, r() * 4, 60 + r() * 500], [20, 0.2, 100, true]]; o.doneMin = 10 + Math.floor(r() * 9000);
      } else { o.state = ['provisioned', 'ready', 'new'][i % 3]; if (o.state === 'provisioned') o.detail = 'waiting for the new VM to boot and report in'; }
      // A few VMs another manager is copying too (docs A).
      if (kind === 'problem' && i % 3 === 0 && i % 9 === 0) { o.detail = 'manager "Chiang Mai DR" (aaaa1111) is copying this VM: VM "' + src.name + '" has its snapshot "hcimig-maaaa1111-20261203T081500Z". Nothing was removed. If that manager is gone for good, take this machine over from it'; o.failedStep = 'source.snapshot'; o.passes = []; }
      var jj = this.job(src, o);
      if (src.origin) { jj.origin = src.origin; jj.source_ref = src.vm_ref; jj.connection = src.connection; }
    }
    Object.keys(this.conns).forEach(function (k) { var c = self.conns[k]; if (c.collector) c.collector.vms = c.sources.length; });
    // One collector at a far site is offline: every VM it reads is silent.
    var dark = conns.filter(function (c) { return c.collector && c.scale.site !== 'bkk1' && c.sources.length > 5; })[0];
    if (dark) Object.keys(this.nodes).forEach(function (k) { var n = self.nodes[k]; if (n.name === dark.collector.name || n.via === dark.collector.name) { n.online = false; n.last_seen = iso(self.now - 47 * 60000); } });
    // One destination is short of room for what waits to be created there.
    var full = this.dests[dests[1]];
    // Not sent with the destination (the manager has no such field): the summary's capacity reads it.
    if (full) Object.defineProperty(full, 'capacity_demo', { enumerable: false, writable: true, value: null });
    if (full) full.capacity_demo = { waiting: 40, fits: 12, note: '' };
  };
  // What /places lists for a connection of the big demo: its clusters and hosts.
  W.scalePlaces = function (c) {
    var ds = function (n, t, g) { return { name: n, type: t, free_bytes: g * GB }; };
    var net = function (n, v, d) { return { name: n, vms: v, distributed: !!d }; };
    var cls = c.scale.clusters || [{ name: c.name, hosts: [] }];
    var places = [];
    cls.forEach(function (cl, k) {
      places.push({ name: cl.name, datacenter: c.scale.siteName, cluster: !!c.scale.clusters, datastores: [ds('vsan-' + cl.name, 'vsan', 2000 + k * 37), ds('nfs-backup', 'NFS', 900)],
        networks: [net('DPG-Servers-' + (100 + k), 40, true), net('VM Network', 12)], default_datastore: 'vsan-' + cl.name, default_network: 'DPG-Servers-' + (100 + k), default_cpus: 4 });
      cl.hosts.forEach(function (h) { places.push({ name: h, datacenter: c.scale.siteName, cluster: false, datastores: [ds('local-' + h.split('.')[0], 'VMFS', 300)], networks: [net('VM Network', 4)], default_datastore: 'local-' + h.split('.')[0], default_network: 'VM Network', default_cpus: 4 }); });
    });
    return { default_place: places[0].name, places: places };
  };
  // What the networks of an HCI's edges hand to a card: the VLAN of the name; the default port group of an edge has
  // them all.
  W.edgeCarries = function (names) {
    var out = {};
    (names || DEMO_EDGES).forEach(function (n) { var m = /VLAN(\d+)$/.exec(n); out[n] = m ? { vlan: +m[1] } : n.indexOf('/') < 0 ? { vlan: 1, tagged: 'all' } : { vlan: 70 }; });
    return out;
  };
  // What an HCI cluster of the big demo offers: its own networks and datastores.
  W.scaleOptions = function (c) {
    var s = c.scale.seed, nets = [], sws = [], st = [];
    for (var i = 0; i < 20 + s % 180; i++) (i < 6 ? nets : sws).push(i < 6 ? ['Production', 'Servers', 'App', 'DB', 'DMZ', 'Migration'][i] + '-VLAN' + (20 + i * 10) : 'vs-' + SCALE_ROLES[i % SCALE_ROLES.length] + '-' + (100 + i));
    for (i = 0; i < 3 + s % 6; i++) st.push({ name: i < 3 ? 'VirtualDatastore' + (i + 1) : 'local-node' + (i - 2), free_gb: 400 + (s * 7 + i * 911) % 6000, shared: i < 3, kind: i < 3 ? 'virtual' : 'local', policies: i < 3 ? ['2_replica', '3_replica'] : undefined, policy: i < 3 ? '2_replica' : undefined });
    return { version: c.about.replace(/^Sangfor HCI /, ''), networks: nets.concat(sws), switches: sws, carries: this.edgeCarries(nets), storages: st, isos: ['hcimig-site.iso'] };
  };

  // ------------------------------------------------------------- the API
  W.state = function () {
    var self = this, now = Date.now();
    // One look-up of the collectors per call (a big demo has hundreds).
    this._colMap = {};
    Object.keys(this.nodes).forEach(function (k) { var n = self.nodes[k]; if (n.kind === 'collector' && !self._colMap[n.name]) self._colMap[n.name] = n; });
    try {
      var st = this.stateNow(now);
      // ?nolog=1: the state as a manager sends it without each job's log
      // (the log then comes only with the step timeline).
      if (this.opts.nolog) st.jobs.forEach(function (j) { delete j.log; });
      return st;
    } finally { this._colMap = null; }
  };
  W.stateNow = function (now) {
    var self = this;
    Object.keys(this.nodes).forEach(function (k) { var n = self.nodes[k]; if (n.online) n.last_seen = iso(now - 2000); });
    var byName = function (a, b) { return a.name < b.name ? -1 : a.name > b.name ? 1 : 0; };
    return clone({
      nodes: Object.keys(this.nodes).map(function (k) { var n = self.nodes[k]; return n.job_id || !n.machine ? n : Object.assign({}, n, { see_to: self.seeToOf(null, n.machine), bound_to_id: licencesOf(null, n.machine).filter(function (r) { return licenceID(r, n.machine); }).map(function (r) { return r.name; })[0], off: self.nodeOff(n) || undefined }); }).sort(byName),
      jobs: Object.keys(this.jobs).map(function (k) { var j = self.jobs[k], lc = self.lastCopyOf(j), old = self.oldNow(j); return Object.assign({}, j, lc && { last_copy: lc }, old && { old_now: old }, { source_off: self.srcOff(j), speed_now: self.speedNow(j) }, self.aheadOf(j)); }).sort(function (a, b) { return a.created < b.created ? -1 : 1; }),
      destinations: Object.keys(this.dests).map(function (k) { return self.dests[k]; }).sort(byName),
      connections: Object.keys(this.conns).map(function (k) { var v = self.collectorView(self.conns[k]); if (v.scale) { v = Object.assign({}, v); delete v.scale; } return v; }).sort(byName),
      platforms: PLATFORMS, hci_sources: this.hciSources || [],
      wan: { enabled: this.wan.enabled, running: this.wan.enabled, public_url: this.wan.enabled && this.wan.public_address ? 'https://' + this.wan.public_address + '#sha256=demo' : '' },
      manager_url: 'https://manager.demo.invalid:8443#sha256=demo', relay: 'manager.demo.invalid:7443', now: iso(now),
      report_in: this.reportIn || { of: 4, typical_seconds: 75, longest_seconds: 110 },
      adapt_in: this.adaptIn || { of: 5, typical_seconds: 48, longest_seconds: 95 },
      // What the manager found per host (only while it finds the number itself).
      host_pace: this.options.copies_per_host ? [] : (this.hostPace || [
        { host: 'esx-bkk-01', at_once: 2, running: 2, trying: false, mb_s: 96, last: { kind: 'kept', n: 2, tried: 2, mb_s: 96, before_mb_s: 52, slower: 1.1, at: iso(this.now - 25 * 60000) } },
        { host: 'esx-bkk-02', at_once: 1, running: 1, trying: false, mb_s: 47, last: { kind: 'back', n: 1, tried: 2, mb_s: 18, before_mb_s: 47, slower: 3.4, at: iso(this.now - 50 * 60000) }, next_try: iso(this.now + 40 * 60000) }]),
      options: Object.assign(this.checkOptions(), this.options.second_factor_required ? { second_factor_required: true } : null, { change_record: this.recordModes(), collector_auto_update: this.options.collector_auto_update, agent_auto_update: this.options.agent_auto_update, version: W.VERSION, skip_unused: this.options.skip_unused, track_changes: this.options.track_changes, guest_tools: this.options.guest_tools, remove_old_tools: this.options.remove_old_tools, restore_ip: this.options.restore_ip, address_check: this.options.address_check, copies_per_host: this.options.copies_per_host, copies_per_host_max: 4, keep_signins: this.options.keep_signins, signins_kept: this.options.keep_signins && this.auth.persistent, persistent: this.auth.persistent })
    });
  };
  // A connection as /api/state shows it: its collector with the builds.
  W.collectorView = function (c) {
    if (!c.collector || c.kind !== 'vsphere') return c;
    var v = Object.assign({}, c), col = v.collector = Object.assign({}, c.collector), n = this.collectorNodeOf(col.name);
    delete col._upd;
    col.manager_version = W.VERSION;
    if (n) col.version = n.version;
    var u = this.collectorUpdateView(c);
    if (u) col.update = u;
    return v;
  };
  // The manager's table of source routes and how far each is proven.
  var PLATFORMS = [
    { id: 'linux', support: 'tested', agentless: false }, { id: 'windows', support: 'tested', agentless: false },
    { id: 'image', support: 'tested', agentless: false }, { id: 'vmware', support: 'tested', agentless: true },
    { id: 'hyperv', support: 'tested', agentless: true }, { id: 'nutanix', support: 'tested', agentless: true }];
  function fail(msg, status, code) { var e = new Error(msg); e.status = status || 400; if (code) e.code = code; return e; }
  // Notifications and cutover hooks (notify.go, hooks.go): the manager's
  // answers in the same shape. The demo calls nothing and sends nothing.
  var TELL_CATS = ['problem', 'offline', 'platform', 'cutover-start', 'cutover-done', 'wave-done'], HOOK_POINTS = ['before-cutover', 'before-start', 'after-cutover'];
  function maskWhere(u) {
    var m = /^https:\/\/([^/?#]+)([^?#]*)/.exec(u), tail = m ? m[2].replace(/\/$/, '') : '';
    return m ? 'https://' + m[1] + (tail.length > 1 ? '/…' + tail.slice(-4) : '') : u;
  }
  W.tell = function () {
    return this.tellState || (this.tellState = { seq: 2, settings: { gather_seconds: 0, per_hour: 0, offline_minutes: 0 }, hooks: { global: {}, waves: {}, machines: {} },
      dests: [{ id: 'nd1', name: 'ops chat', kind: 'webhook', off: false, events: TELL_CATS.slice(), zone: '', created: iso(Date.now() - 86400e3), by: 'admin', has_secret: true, where: 'https:' + '//chat.demo.invalid/…k3Qz', fingerprint: '', address_kept: true,
        last: { at: iso(Date.now() - 3600e3), ok: true, kind: 'cutover.done', error: '' }, sent_last_hour: 1, held_back: 0 }] });
  };
  W.tellView = function () {
    var T = this.tell(), s = T.settings;
    return JSON.parse(JSON.stringify({ destinations: T.dests, settings: { gather_seconds: s.gather_seconds || 30, per_hour: s.per_hour || 30, offline_minutes: s.offline_minutes || 10, defaults: { gather_seconds: 30, per_hour: 30, offline_minutes: 10 } },
      categories: TELL_CATS, signins_kept: this.options.keep_signins !== false }));
  };
  W.hooksView = function (job) {
    var H = this.tell().hooks, self = this, j = job && this.jobs[job];
    var lv = function (set, extra) { var o = extra || {}; HOOK_POINTS.forEach(function (p) { o[p] = set[p] || null; }); return o; };
    var out = { global: lv(H.global), waves: {}, machines: {}, points: HOOK_POINTS, limits: { gate_default_seconds: 30, after_default_seconds: 10, max_seconds: 120 }, signins_kept: this.options.keep_signins !== false };
    Object.keys(H.waves).forEach(function (w) { out.waves[w] = lv(H.waves[w]); });
    Object.keys(H.machines).forEach(function (id) { out.machines[id] = lv(H.machines[id], { name: (self.jobs[id] || {}).name || id }); });
    if (j) {
      var eff = {};
      HOOK_POINTS.forEach(function (p) {
        var m = (H.machines[j.id] || {})[p], w = j.wave ? (H.waves[j.wave] || {})[p] : null, h = m || w || H.global[p], from = m ? 'machine' : w ? 'wave' : 'global';
        if (h) eff[p] = h.off ? { off: true, from: from } : Object.assign({ from: from }, h);
      });
      out.job = j.id; out.wave = j.wave || ''; out.effective = eff;
    }
    return JSON.parse(JSON.stringify(out));
  };
  W.hookLevel = function (scope, name, make) {
    var H = this.tell().hooks;
    if (scope === 'global') return H.global;
    if (scope === 'wave') { if (!this.waves || !this.waves[name]) throw fail('there is no wave called "' + name + '"'); return H.waves[name] || (make ? (H.waves[name] = {}) : {}); }
    if (scope === 'machine') { if (!this.jobs[name]) throw fail('no such job'); return H.machines[name] || (make ? (H.machines[name] = {}) : {}); }
    throw fail('scope: global, wave or machine');
  };
  W.tellHandle = function (p, q, method, body) {
    var T = this.tell(), m, who = (this.session && this.session.name) || 'admin';
    body = body || {};
    if (p === '/api/notifications' && method === 'GET') return this.tellView();
    if (p === '/api/notifications' && method === 'POST') {
      var st = body.settings, d = body.destination;
      if (st) ['gather_seconds', 'per_hour', 'offline_minutes'].forEach(function (k) { if (typeof st[k] === 'number') { if (st[k] < 0) throw fail(k + ': 0 (the default) or more'); T.settings[k] = st[k]; } });
      if (d) {
        var cur = d.id ? T.dests.filter(function (x) { return x.id === d.id; })[0] : null, fresh = !cur;
        if (d.id && !cur) throw fail('there is no such destination', 404);
        if (fresh) {
          if (['webhook', 'email', 'line'].indexOf(d.kind) < 0) throw fail('kind: webhook, email or line');
          cur = { id: 'nd' + (T.seq++), name: '', kind: d.kind, off: false, events: TELL_CATS.slice(), zone: '', created: iso(Date.now()), by: who, has_secret: false, fingerprint: '', last: null, sent_last_hour: 0, held_back: 0 };
          if (d.kind === 'webhook') Object.assign(cur, { where: '', address_kept: false }); else if (d.kind === 'line') Object.assign(cur, { to: [], month: null, events: ['problem', 'platform'] }); else Object.assign(cur, { host: '', port: 587, tls: 'starttls', user: '', from: '', to: [] });
        } else cur = Object.assign({}, cur);
        if (typeof d.name === 'string') cur.name = d.name.trim();
        if (!cur.name) throw fail('a destination needs a name');
        if (typeof d.off === 'boolean') cur.off = d.off;
        if (d.events) { if (d.events.some(function (c) { return TELL_CATS.indexOf(c) < 0; })) throw fail('events: any of ' + TELL_CATS.join(', ')); cur.events = (d.events.length ? d.events : TELL_CATS).slice(); }
        if (typeof d.fingerprint === 'string') { var fp = d.fingerprint.replace(/[:\s]/g, '').toLowerCase(); if (fp && !/^[0-9a-f]{64}$/.test(fp)) throw fail('the fingerprint is the SHA-256 of the certificate: 64 hex digits'); cur.fingerprint = fp; }
        if (cur.kind === 'webhook') {
          if (d.url) { if (!/^https:\/\/[^/@\s]+(\/\S*)?$/.test(d.url)) throw fail('the address must start with https://'); cur.where = maskWhere(d.url); cur.address_kept = true; }
          if (!cur.where) throw fail('a webhook needs its address (https://...)');
          if (typeof d.secret === 'string') cur.has_secret = !!d.secret;
        } else if (cur.kind === 'line') {
          if (/^[0-9a-f]{32}$/.test(d.token || '')) throw fail('this is the channel secret. The channel access token is on the tab "Messaging API" of the same channel');
          if (d.token) cur.has_secret = true;
          if (!cur.has_secret) throw fail('LINE needs the channel access token of the account that sends (LINE Developers console, the channel, tab "Messaging API")');
          if (d.to) cur.to = d.to.slice();
          if (!cur.to.length) throw fail('to: 1 to 20 ids of people or groups ("Your user ID" on the tab "Basic settings" of the channel is your own)');
          cur.to.forEach(function (id) { if (!/^[UCR][0-9a-f]{32}$/.test(id)) throw fail('to: "' + id + '" is not an id that LINE sends to. It is U (a group: C) and 32 characters: "Your user ID" on the tab "Basic settings" of the channel. A LINE ID or a phone number does not work'); });
        } else {
          ['host', 'tls', 'user', 'from'].forEach(function (k) { if (typeof d[k] === 'string') cur[k] = d[k].trim(); });
          if (d.port) cur.port = d.port;
          if (d.to) cur.to = d.to.slice();
          if (typeof d.password === 'string') cur.has_secret = !!d.password;
          if (!cur.host) throw fail('an email destination needs its SMTP relay (host)');
          if (!/^[^@\s]+@[^@\s]+$/.test(cur.from.replace(/^.*<|>$/g, ''))) throw fail('from: an email address');
          if (!cur.to.length) throw fail('to: at least one address');
          if (cur.tls === 'none' && cur.user && cur.has_secret) throw fail('a password is not sent over a connection that is not encrypted: choose STARTTLS or TLS, or leave user and password empty');
        }
        if (fresh) T.dests.push(cur); else T.dests[T.dests.map(function (x) { return x.id; }).indexOf(cur.id)] = cur;
      }
      this.changed();
      return this.tellView();
    }
    if ((m = /^\/api\/notifications\/([^/]+)(\/test)?$/.exec(p))) {
      var id = decodeURIComponent(m[1]), one = T.dests.filter(function (x) { return x.id === id; })[0];
      if (!one) throw fail('there is no such destination', 404);
      if (m[2] && method === 'POST') { one.last = { at: iso(Date.now()), ok: true, kind: 'test', error: '' }; if (one.kind === 'line') one.month = { at: one.last.at, used: ((one.month || {}).used || 0) + one.to.length, limit: 300 }; return Object.assign({}, one.last); }
      if (!m[2] && method === 'DELETE') { T.dests = T.dests.filter(function (x) { return x.id !== id; }); this.changed(); return this.tellView(); }
    }
    if (p === '/api/hooks' && method === 'GET') return this.hooksView(q.job);
    if (p === '/api/hooks' && method === 'POST') {
      if (HOOK_POINTS.indexOf(body.point) < 0) throw fail('point: one of ' + HOOK_POINTS.join(', '));
      var name = body.scope === 'global' ? '' : body.name, old = this.hookLevel(body.scope, name, false)[body.point], h;
      if (body.off) {
        if (body.scope === 'global') throw fail('"none here" is for a wave or a machine: remove the manager\'s own hook instead');
        h = { off: true, set: iso(Date.now()), by: who };
      } else {
        h = old && !old.off ? Object.assign({}, old) : { where: '', fingerprint: '', timeout_seconds: 0, on_silent: '', has_secret: false, address_kept: false };
        if (body.url) { if (!/^https:\/\/[^/@\s]+(\/\S*)?$/.test(body.url)) throw fail('the address must start with https://'); h.where = maskWhere(body.url); h.address_kept = true; }
        if (!h.where) throw fail('a hook needs its address (https://...)');
        if (typeof body.fingerprint === 'string') h.fingerprint = body.fingerprint.replace(/[:\s]/g, '').toLowerCase();
        if (typeof body.timeout_seconds === 'number') { if (body.timeout_seconds < 0 || body.timeout_seconds > 120) throw fail('timeout_seconds: 1 to 120'); h.timeout_seconds = body.timeout_seconds; }
        if (!h.timeout_seconds) h.timeout_seconds = body.point === 'after-cutover' ? 10 : 30;
        if (typeof body.on_silent === 'string') { if (body.on_silent === 'go' && body.point === 'after-cutover') throw fail('on_silent is for the two gates: nothing waits for the hook after the cutover'); h.on_silent = body.on_silent === 'go' ? 'go' : 'stop'; }
        if (body.point === 'after-cutover') h.on_silent = ''; else if (!h.on_silent) h.on_silent = 'stop';
        if (typeof body.secret === 'string') h.has_secret = !!body.secret;
        h.set = iso(Date.now()); h.by = who;
      }
      this.hookLevel(body.scope, name, true)[body.point] = h;
      this.changed();
      return this.hooksView('');
    }
    if (p === '/api/hooks' && method === 'DELETE') {
      var lv = this.hookLevel(q.scope, q.scope === 'global' ? '' : q.name, false);
      if (!lv[q.point]) throw fail('there is no such hook', 404);
      delete lv[q.point];
      this.changed();
      return this.hooksView('');
    }
    if (p === '/api/hooks/test' && method === 'POST') {
      var th = this.hookLevel(body.scope, body.scope === 'global' ? '' : body.name, false)[body.point];
      if (!th || th.off) throw fail('there is no such hook', 404);
      return { ok: true, status: 200, answer: '', error: '', took_ms: 42, where: th.where, delivery: 'demo' };
    }
    throw fail('GET, POST or DELETE', 405);
  };
  // GET /api/wan: the settings, the one firewall rule, who connected, the join codes.
  W.wanView = function () {
    var w = this.wan, self = this, hp = String(w.public_address || '').split(':');
    var rule = w.public_address ? { external_host: hp[0], external_port: +(hp[1] || 8444), internal_host: '10.0.0.5', internal_port: +(String(w.listen).split(':').pop() || 8444) } : null;
    if (rule && rule.external_host === rule.internal_host) rule.own = true;
    var remote = Object.keys(this.nodes).map(function (k) { return self.nodes[k]; }).filter(function (n) { return n.wan; })
      .map(function (n) { return { id: n.id, name: n.name, kind: n.kind, online: n.online, last_seen: n.last_seen, remote: n.remote }; });
    this.codes.forEach(function (c) { if (c.state === 'active' && Date.parse(c.expires) < Date.now()) c.state = 'expired'; });
    return clone({ enabled: w.enabled, listen: w.listen, public_address: w.public_address, allow: w.allow, new_vms: !!w.new_vms, running: w.enabled, error: '', own_address: '10.0.0.5:8444',
      public_url: w.enabled && w.public_address ? 'https://' + w.public_address + '#sha256=demo' : '', rule: rule, remote_nodes: remote,
      connected: w.connected, last_remote: w.last_remote, codes: this.codes.slice().reverse() });
  };
  W.newCode = function (forKind, rejoin) {
    if (!this.wan.enabled || !this.wan.public_address) throw fail('machines at other sites are not switched on: open Settings > Other sites and closed networks, switch it on and give the public address', 400, 'wan_off');
    var now = Date.now(), c = { id: 'c' + (this.seq++), created: iso(now), expires: iso(now + 24 * 3600000), max_uses: 1, uses: 0, for: forKind || 'other', note: '', state: 'active', rejoin: !!rejoin, used_by: [] };
    this.codes.push(c); this.changed();
    return c;
  };
  // As the manager (planheld.go): why a planned cutover, the machine's own or its
  // application group's, would not start as the machine is now.
  W.planHeldLook = function (j) {
    var g = (this.appGroups || {})[j.app_group], u = j.unreadable, why = '', card = '';
    var d = this.dests[j.destination], c = d && this.conns[(d.params || {}).connection];
    if ((j.cutover_plan || (g && g.cutover_plan)) && j.state !== 'done' && j.state !== 'cutover' && !j.then_cutover && !j.paused && !j.claimed)
      why = u && !u.accepted ? "parts of its source could not be read: decide that on the machine's page first" : this.cutoverHold(j);
    if (!why && (j.cutover_plan || (g && g.cutover_plan)) && j.state === 'synced' && c && c.unlocked === false) { card = c.name; why = 'hcimig has no sign-in that ' + card + " takes: sign in again on that connection's card"; }
    if (why) j.plan_held = why; else delete j.plan_held;
    if (card) j.plan_held_card = card; else delete j.plan_held_card;
  };
  W.changed = function () { var l = this.listeners, self = this; Object.keys(this.jobs).forEach(function (k) { self.planHeldLook(self.jobs[k]); }); setTimeout(function () { l.forEach(function (f) { f(); }); }, 0); };

  W.handle = function (path, o) {
    var self = this, method = o.method || 'GET', body = o.body || {};
    var url = path.split('?'), p = url[0], q = {};
    (url[1] || '').split('&').forEach(function (kv) { var x = kv.split('='); if (x[0]) q[x[0]] = decodeURIComponent(x[1] || ''); });
    var m;
    var au = this.auth;
    if (p === '/api/auth') return { password_set: au.password, setup: !au.password, persistent: au.persistent, signed_in: au.signedIn, min_length: 10 };
    if (p === '/api/login') {
      if (body.token != null && body.token !== '') { if (/wrong/.test(body.token)) throw fail('wrong admin token', 401); }
      else if (!au.password) throw fail('this manager has no password yet: set it up with the setup code', 409, 'setup');
      else if (!body.password || /wrong/.test(body.password)) throw fail('wrong password', 401);
      au.signedIn = true; return { ok: true };
    }
    if (p === '/api/setup') {
      if (au.password) throw fail('this manager already has a password: sign in with it', 409, 'already_set');
      if (String(body.password || '').length < 10) throw fail('the password needs at least 10 characters', 400, 'weak');
      if (!/^\d{8}$/.test(String(body.code || '')) || body.code === '00000000') throw fail('wrong setup code', 401, 'wrong_code');
      au.password = true; au.signedIn = true; return { ok: true };
    }
    if (!au.signedIn) throw fail('sign in first', 401);
    if (p === '/api/logout') { au.signedIn = false; return { ok: true }; }
    if (p === '/api/password') {
      if (!body.current || /wrong/.test(body.current)) throw fail('the current password is not right', 400, 'wrong_current');
      if (String(body.new || '').length < 10) throw fail('the password needs at least 10 characters', 400, 'weak');
      return { ok: true, signed_out: 1 };
    }
    if (p === '/api/tls') {
      if (method === 'DELETE') { this.tls = { custom: false }; return clone(this.tls); }
      if (method === 'POST') {
        if (!/BEGIN CERTIFICATE/.test(body.cert || '')) throw fail('the certificate is not in PEM form (it starts with -----BEGIN CERTIFICATE-----)');
        if (!/PRIVATE KEY/.test(body.key || '')) throw fail('the private key is not in PEM form (it starts with -----BEGIN ... PRIVATE KEY-----); an encrypted key must be decrypted first');
        if (/EXPIRED/.test(body.cert)) throw fail('the certificate expired on 2025-06-30');
        if (/OTHER/.test(body.key)) throw fail('the private key does not belong to this certificate');
        this.tls = { custom: true, names: ['hcimig.corp.example', '10.0.0.5'], not_after: iso(Date.now() + 300 * 86400000), self_signed: false, expired: false };
        return clone(this.tls);
      }
      return clone(this.tls);
    }
    if (p === '/api/state') return this.state();
    if (p === '/api/enroll') {
      var base = 'https://manager.demo.invalid:8443', u = base + '#sha256=demo';
      // Round 11: the commands carry an install code made for the caller.
      var valid = q.valid || '24h', life = { '24h': 24, '7d': 168, '30d': 720 }[valid];
      if (!life) throw fail('valid is one of 24h, 7d, 30d', 400);
      var ic = { id: 'ic' + valid, expires: iso(Date.now() + life * 3600e3), valid: valid, valid_choices: ['24h', '7d', '30d'], uses: 0, account: '' };
      return Object.assign({ manager_url: u, iso: base + '/dl/site.iso', install_code: ic, hyperv_code: { id: 'hvc1', expires: iso(Date.now() + 24 * 3600e3) } }, demoCommands(base, u, 'DEMO-CODE-' + valid.toUpperCase(), false));
    }
    if (/^\/api\/(notifications|hooks)(\/|$)/.test(p)) return this.tellHandle(p, q, method, body);
    if (p === '/api/report-settings') {
      var rs = this.reportSettings || (this.reportSettings = { customer: '', logo: '', project: '', prepared_by: '', remark: '', sign: [], tests: false });
      if (method === 'POST') {
        if (body && typeof body.customer === 'string') { if (body.customer.trim().length > 120) throw fail('the name is too long (120 characters at most, one line)'); rs.customer = body.customer.trim(); }
        if (body && typeof body.logo === 'string') { if (body.logo && !/^data:image\/(png|jpeg);base64,/.test(body.logo)) throw fail('the picture must be a PNG or a JPEG file'); rs.logo = body.logo; }
        ['project', 'prepared_by', 'remark'].forEach(function (k) { if (body && typeof body[k] === 'string') rs[k] = body[k].trim(); });
        if (body && Array.isArray(body.sign)) { var sg = body.sign.map(function (s) { return String(s).trim(); }).filter(Boolean); if (sg.length > 7) throw fail(sg.length + ' signature lines: at most 7'); rs.sign = sg; }
        if (body && typeof body.tests === 'boolean') rs.tests = body.tests;
      }
      return Object.assign({}, rs, { sign: rs.sign.slice() });
    }
    if (p === '/api/times/ask') return this.timesAsk(body);
    if (p === '/api/times') { if (method === 'POST') this.setTimes(body); return this.timesNow(); }
    if (p === '/api/options') {
      if (method === 'POST' && typeof body.agent_auto_update === 'boolean') { this.options.agent_auto_update = body.agent_auto_update; this.changed(); }
      if (method === 'POST' && typeof body.collector_auto_update === 'boolean') { this.options.collector_auto_update = body.collector_auto_update; this.changed(); }
      if (method === 'POST' && typeof body.keep_signins === 'boolean') { this.options.keep_signins = body.keep_signins; this.changed(); }
      if (method === 'POST' && typeof body.skip_unused === 'boolean') { this.options.skip_unused = body.skip_unused; this.changed(); }
      if (method === 'POST' && typeof body.track_changes === 'boolean') { this.options.track_changes = body.track_changes; this.changed(); }
      if (method === 'POST' && typeof body.guest_tools === 'boolean') { this.options.guest_tools = body.guest_tools; this.changed(); }
      if (method === 'POST' && typeof body.remove_old_tools === 'boolean') { this.options.remove_old_tools = body.remove_old_tools; this.changed(); }
      if (method === 'POST' && typeof body.restore_ip === 'boolean') { this.options.restore_ip = body.restore_ip; this.changed(); }
      if (method === 'POST' && typeof body.address_check === 'boolean') { this.options.address_check = body.address_check; this.changed(); }
      if (method === 'POST' && typeof body.answer_look === 'boolean') { this.options.answer_look = body.answer_look; this.changed(); }
      if (method === 'POST' && typeof body.windows_live_copies === 'boolean') { this.options.windows_live_copies = body.windows_live_copies; this.changed(); }
      if (method === 'POST' && typeof body.check_tell_minutes === 'number') {
        if (body.check_tell_minutes < 0 || body.check_tell_minutes > 1440) throw fail('check_tell_minutes: 0 (the manager finds it) to 1440');
        this.options.check_tell_minutes = body.check_tell_minutes; this.changed();
      }
      if (method === 'POST' && typeof body.copies_per_host === 'number') { this.options.copies_per_host = body.copies_per_host; this.changed(); }
      if (method === 'POST' && body.change_record) {
        var cr = this.options.change_record = Object.assign({}, this.options.change_record);
        Object.keys(body.change_record).forEach(function (k) {
          var v = body.change_record[k];
          if (!W.REC_MECHS[k] || ['off', 'checked', 'trusted', 'default'].indexOf(v) < 0) throw fail('change_record: unknown kind or mode');
          if (v === 'default') delete cr[k]; else cr[k] = v;
        });
        this.changed();
      }
      if (p === '/api/options') return Object.assign({ change_record: this.recordModes() }, this.checkOptions(), { collector_auto_update: this.options.collector_auto_update, agent_auto_update: this.options.agent_auto_update, version: W.VERSION, skip_unused: this.options.skip_unused, track_changes: this.options.track_changes, guest_tools: this.options.guest_tools, remove_old_tools: this.options.remove_old_tools, restore_ip: this.options.restore_ip, address_check: this.options.address_check, copies_per_host: this.options.copies_per_host, copies_per_host_max: 4, keep_signins: this.options.keep_signins, signins_kept: this.options.keep_signins && this.auth.persistent, persistent: this.auth.persistent });
    }
    if ((m = /^\/api\/connections\/([^/]+)\/collector\/update$/.exec(p)) && method === 'POST') {
      var uc = this.conns[decodeURIComponent(m[1])];
      if (!uc || !uc.collector) throw fail('this connection has no collector', 404);
      if (!uc.unlocked) throw fail('sign in to this connection again: this manager does not have its password any more');
      if (uc.collector._upd && uc.collector._upd.state === 'running') throw fail('the collector is already being updated');
      var ub = this.collectorBusy(uc.collector);
      // Round 7: wait (done when the copies end), force (interrupt them).
      if (ub && !body.interrupt && !body.force) {
        if (body.wait) { uc.collector.pending = { action: 'update', asked: iso(Date.now()), why: '1 copies run through it (' + ub + ')' }; this.changed(); return { ok: true, pending: true }; }
        var be = fail('1 copy runs through this collector (' + ub + '): it is updated when they end', 409, 'busy'); be.job = ub; be.jobs = [ub]; throw be;
      }
      delete uc.collector.pending;
      this.updateCollector(uc, false);
      return { ok: true };
    }
    if (p === '/api/wan' && method === 'GET') return this.wanView();
    if (p === '/api/wan' && method === 'POST') {
      var addr = String(body.public_address || '').trim();
      if (addr && !/^[A-Za-z0-9.-]+(:\d{1,5})?$/.test(addr)) throw fail('public address: use host or host:port, for example mgr.example.com:443');
      (body.allow || []).forEach(function (x) { if (!/^\d{1,3}(\.\d{1,3}){3}(\/\d{1,2})?$/.test(x)) throw fail('allow-list: "' + x + '" is not an IP address or a CIDR range'); });
      this.wan.enabled = !!body.enabled; this.wan.public_address = addr; this.wan.allow = body.allow || [];
      if (body.new_vms != null) this.wan.new_vms = !!body.new_vms;
      if (body.listen) this.wan.listen = body.listen;
      this.changed(); return this.wanView();
    }
    if (p === '/api/wan/codes' && method === 'POST') {
      var nc = this.newCode(body.for), pub = 'https://' + this.wan.public_address, pu = pub + '#sha256=demo', code = 'hj1-demo' + nc.id + '-xxxxx-xxxxx-xxxxx';
      return Object.assign({ id: nc.id, code: code, expires: nc.expires, max_uses: 1, public_url: pu }, demoCommands(pub, pu, code, true));
    }
    if ((m = /^\/api\/wan\/codes\/([^/]+)$/.exec(p)) && method === 'DELETE') {
      var rc = this.codes.filter(function (c) { return c.id === decodeURIComponent(m[1]); })[0];
      if (!rc) throw fail('no such join code', 404);
      rc.state = 'revoked'; this.changed(); return { ok: true };
    }
    if (p === '/api/jobs' && method === 'POST') return this.createJob(body);
    if ((m = /^\/api\/jobs\/([^/]+)\/trail$/.exec(p)) && method === 'GET') return this.trail(decodeURIComponent(m[1]), q);
    if ((m = /^\/api\/jobs\/([^/]+)\/vm-state$/.exec(p)) && method === 'GET') {
      var vj = this.jobs[decodeURIComponent(m[1])];
      if (!vj) throw fail('no such job', 404);
      if (!vj.vm || this.isManual(vj)) return { power: '', can_start: false };
      return { power: vj._power || (vj.state !== 'done' ? 'running' : vj.start_destination ? 'running' : 'stopped'), can_start: true };
    }
    if ((m = /^\/api\/jobs\/([^/]+)\/used-by$/.exec(p)) && method === 'GET') {
      var uj = this.jobs[decodeURIComponent(m[1])], gone = [];
      if (!uj) throw fail('no such job', 404);
      if (uj.users && uj.users.back < uj.users.of) {
        for (var un = 0; un < 23; un++) gone.push({ addr: '198.51.100.' + (20 + un), network: '198.51.100.0/24', ports: [443] });
        gone.push({ addr: '192.0.2.131', network: '192.0.2.0/24', ports: [443] }, { addr: '192.0.2.140', name: 'print-01', network: '192.0.2.0/24', ports: [443, 445] });
      }
      return Object.assign({ of: 0, back: 0 }, uj.users, { missing: gone });
    }
    if ((m = /^\/api\/jobs\/([^/]+)\/calls$/.exec(p)) && method === 'GET') {
      var cj = this.jobs[decodeURIComponent(m[1])], net = function (c) { return Object.assign({ network: c.addr.replace(/\d+$/, '0/24'), hours: 160 }, c); };
      if (!cj) throw fail('no such job', 404);
      return Object.assign({ of: 0, back: 0 }, cj.calls, { watched: 168, calls: (cj.calls ? [net({ addr: '192.168.20.12', port: 389, by: 'sssd', reached: true })] : []).concat(cj.calls && cj.calls.back < cj.calls.of ? cj._missed.map(function (c) { return net(Object.assign({ missing: true }, c)); }) : []) });
    }
    if ((m = /^\/api\/jobs\/([^/]+)\/([^/]+)$/.exec(p)) && method === 'POST') { return Object.assign({ ok: true }, this.action(decodeURIComponent(m[1]), m[2], q.arg)); }
    if (p === '/api/destinations' && method === 'POST') {
      if (!body.name || !body.driver) throw fail('name and driver are required');
      if ((body.params || {}).copy_range && !/^[\d.]+(-[\d.]+)?\/\d+$/.test(body.params.copy_range)) throw fail('enter the addresses as first-last/length of the network, such as 198.51.100.200-198.51.100.220/24', 400, 'copy_network');
      var nd = this.dests[body.name] = { name: body.name, driver: body.driver, params: body.params || {} };
      if (nd.driver !== 'hci') { this.changed(); return { ok: true }; }
      nd.checking = true; this.changed();
      var me2 = this;
      setTimeout(function () { nd.check = me2.destReport(nd, false, false); nd.checking = false; me2.changed(); }, 1200);
      setTimeout(function () { if (me2.dests[nd.name] === nd) { nd.check = me2.destReport(nd, false, true); me2.changed(); } }, 4000);
      return { ok: true, checking: true };
    }
    if ((m = /^\/api\/destinations\/([^/]+)$/.exec(p)) && method === 'DELETE') {
      // As the manager: refused while machines not cut over, a rule or a
      // wave still send machines there. Nothing on the platform changes.
      var dn = decodeURIComponent(m[1]);
      if (!this.dests[dn]) throw fail('no such destination', 404);
      var open = Object.keys(this.jobs).map(function (k) { return self.jobs[k]; }).filter(function (j) { return j.state !== 'done' && j.destination === dn; });
      var why = [];
      if (open.length) why.push(open.length + ' machine(s) not cut over go there (' + open.slice(0, 5).map(function (j) { return j.name; }).join(', ') + (open.length > 5 ? ' and ' + (open.length - 5) + ' more' : '') + '): change where they go, or remove them');
      var rl = ((this.mappings || {}).rules || []).filter(function (r) { return (r.target || {}).destination === dn; }).map(function (r) { return 'rule ' + r.name; });
      if (rl.length) why.push('the mapping rules send machines there (' + rl.join(', ') + '): change the rules');
      var wl = Object.keys(this.waves || {}).filter(function (k) { return (self.waves[k].target || {}).destination === dn; });
      if (wl.length) why.push('wave ' + wl.join(', ') + ' sends its machines there: change the wave');
      if (why.length) throw fail('destination ' + dn + ' is still in use: ' + why.join('; ') + '. Then remove it', 409);
      delete this.dests[dn]; this.changed();
      return { ok: true };
    }
    if ((m = /^\/api\/destinations\/([^/]+)\/rename$/.exec(p)) && method === 'POST') {
      // As the manager: everything that names the destination moves with it.
      var ro = decodeURIComponent(m[1]), rt = String(body.to || '').trim(), rd = this.dests[ro];
      if (!rd) throw fail('no such destination', 404);
      if (!rt) throw fail('a destination needs a name');
      if (rt.length > 64) throw fail('a destination\'s name has at most 64 characters');
      if (/[\/?#"\\]/.test(rt)) throw fail('a destination\'s name has no / ? # " or \\');
      if (rt === ro) return { name: rt, was: ro, machines: 0 };
      var clash = Object.keys(this.dests).filter(function (k) { return k !== ro && k.toLowerCase() === rt.toLowerCase(); })[0];
      if (clash) throw fail('there is already a destination called "' + clash + '"', 409);
      delete this.dests[ro]; rd.name = rt; this.dests[rt] = rd;
      var moved = 0;
      Object.keys(this.jobs).forEach(function (k) {
        var j = self.jobs[k], hit = j.destination === ro;
        if (hit) j.destination = rt;
        if (j.target && j.target.destination === ro) { j.target.destination = rt; hit = true; }
        if (hit) moved++;
      });
      ((this.mappings || {}).rules || []).forEach(function (r) { if (r.target && r.target.destination === ro) r.target.destination = rt; });
      var dfl = (this.mappings || {}).defaults || {};
      Object.keys(dfl).forEach(function (k) { if (dfl[k] && dfl[k].destination === ro) dfl[k].destination = rt; });
      Object.keys(this.waves || {}).forEach(function (k) { var wt = self.waves[k].target; if (wt && wt.destination === ro) wt.destination = rt; });
      var accts = this.accounts || {};
      Object.keys(accts).forEach(function (k) { var ds = ((accts[k] || {}).scope || {}).destinations || []; for (var i = 0; i < ds.length; i++) if (ds[i] === ro) ds[i] = rt; });
      this._rowsClean = false; this.changed();
      return { name: rt, was: ro, machines: moved };
    }
    if ((m = /^\/api\/destinations\/([^/]+)\/check$/.exec(p))) {
      var dd = this.dests[decodeURIComponent(m[1])];
      if (!dd) throw fail('no such destination', 404);
      if (method === 'GET') return { report: dd.check || null, checking: !!dd.checking };
      dd.check = this.destReport(dd, !!body.deep, true); this.changed(); return { report: dd.check };
    }
    if ((m = /^\/api\/nodes\/([^/]+)\/uninstall$/.exec(p)) && method === 'POST') return this.uninstall(decodeURIComponent(m[1]), q.forget === '1');
    if ((m = /^\/api\/nodes\/(.+)$/.exec(p)) && method === 'DELETE') {
      var n = this.nodes[decodeURIComponent(m[1])];
      if (!n) throw fail('no such node', 404);
      if (n.job_id && this.jobs[n.job_id]) throw fail('this node belongs to a job; delete the job first');
      // A VM read through its platform: its reader is stopped with it.
      var fc = n.connection && n.vm_ref ? this.conns[n.connection] : null, stopped = false;
      if (fc && fc.kind !== 'hci') { stopped = true; (this.readersStopped || (this.readersStopped = [])).push(n.connection + '/' + n.vm_ref); if (fc.collector && fc.collector.vms > 0) fc.collector.vms--; }
      delete this.nodes[n.id]; this.changed(); return stopped ? { ok: true, reader_stopped: true } : { ok: true };
    }
    if (p === '/api/connections' && method === 'POST') {
      var url2 = String(body.url || '').trim();
      if (url2 && url2.indexOf('://') < 0) url2 = 'https://' + url2;
      var name = body.name || url2.replace(/^https?:\/\//, '');
      if (!url2 || !body.user || !body.password) throw fail('address, user name and password are required');
      if (body.password === 'wrong') throw fail('could not sign in to ' + url2 + ': 401 Unauthorized: incorrect user name or password');
      // As the manager: an SCP's address in the HCI form (its certificate says SCP).
      if (body.kind === 'hci' && /scp/i.test(url2)) { var sc = fail(body.url + ' is a Sangfor SCP, not an HCI (its certificate says CN=SCP,OU=SCP,O=SANGFOR). Add it with "Add an SCP": SCP signs in with an access key and secret key made in SCP.', 400, 'is_scp'); sc.url = body.url; throw sc; }
      if (body.kind === 'nutanix' && body.password === 'unavailable') { var na = fail('Nutanix AHV is not available in this build of hcimig yet', 501); na.code = 'not_available'; throw na; }
      var c = this.conns[name] || { name: name, kind: body.kind || 'vsphere', url: url2, user: body.user, sources: [] };
      c.unlocked = true; c.user = body.user; delete c.sign_in_refused; // a new sign-in the platform took
      c.about = c.about || (c.kind === 'hci' ? 'Sangfor HCI 6.12.0' : c.kind === 'nutanix' ? 'Nutanix Prism Element 6.8' : 'VMware ESXi 7.0.3 build-20328353');
      this.conns[name] = c; c.checking = true; this.changed();
      var me = this;
      setTimeout(function () { c.check = me.connReport(c); c.checking = false; me.changed(); }, 1200);
      return { name: name, about: c.about, checking: true };
    }
    if ((m = /^\/api\/connections\/([^/]+)(?:\/([\w-]+))?$/.exec(p))) {
      var cn = decodeURIComponent(m[1]), conn = this.conns[cn];
      if (!conn) throw fail('no such connection', 404);
      if (!m[2] && method === 'DELETE' && conn.kind === 'hyperv') return this.removeHost(conn);
      if (!m[2] && method === 'DELETE' && conn.kind === 'hci' && (this.hciSources || []).some(function (x) { return x.url === conn.url && x.state !== 'restored'; })) {
        throw fail('hcimig started the VM ' + this.hciSources.filter(function (x) { return x.url === conn.url && x.state !== 'restored'; })[0].name + ' on this HCI from the boot image and has not put it back yet: put it back first (Add a machine, Sangfor HCI VM)');
      }
      if (!m[2] && method === 'DELETE' && conn.kind === 'scp') {
        var sd = Object.keys(this.dests).filter(function (k) { return self.dests[k].driver === 'scp' && (self.dests[k].params || {}).connection === cn; });
        if (sd.length) throw fail('SCP ' + cn + ' is still in use: destination ' + sd.join(', ') + ' makes its VMs through this SCP: remove it first. Then remove it', 409);
        var pj = Object.keys(this.jobs).map(function (k) { return self.jobs[k]; }).filter(function (j) { return j.state !== 'done' && j.target && j.target.pool && j.target.scp === cn; });
        if (pj.length) throw fail('SCP ' + cn + ' is still in use: ' + pj.length + ' machine(s) not cut over go there (' + pj.slice(0, 5).map(function (j) { return j.name; }).join(', ') + '): change where they go, or remove them. Then remove it', 409);
        if (this.scp) delete this.scp[cn];
      }
      if (!m[2] && method === 'DELETE') { delete this.conns[cn]; this.changed(); return { ok: true }; }
      if (!conn.unlocked) throw fail('sign in to this connection again: this manager does not have its password any more');
      if (m[2] === 'check' && method === 'GET') return { report: conn.check || null, checking: !!conn.checking };
      if (m[2] === 'encrypted-only' && method === 'POST') { conn.encrypted_only = !!body.on; this.changed(); return { name: cn, encrypted_only: conn.encrypted_only }; }
      if (m[2] === 'certificate' && method === 'POST') {
        if (!conn.certificate_changed || body.accept !== conn.certificate_changed.sha256) throw fail('the server shows another certificate now: look again', 409);
        var ch = conn.certificate_changed;
        conn.certificate = { sha256: ch.sha256, by: 'accepted', at: iso(Date.now()), ca: ch.ca, subject: ch.subject, issuer: ch.issuer, not_after: ch.not_after };
        delete conn.certificate_changed; this.changed(); return conn.certificate;
      }
      if (m[2] === 'check' && method === 'POST') { conn.check = this.connReport(conn, !!body.deep, body.vm && (this.vmList().concat(this.hvVMs()).filter(function (v) { return v.ref === body.vm; })[0] || { name: body.vm }).name); this.changed(); return { report: conn.check }; }
      if (m[2] === 'options' && conn.scale) return this.scaleOptions(conn);
      if (m[2] === 'options') return { version: '6.12.0', networks: DEMO_EDGES.concat(DEMO_SWITCHES), switches: DEMO_SWITCHES.slice(), carries: this.edgeCarries(),
        storages: [{ name: 'datastore-a', free_gb: 3120, shared: true, kind: 'virtual', policies: ['2_replica', '3_replica', '2_replica_high_performance'], policy: '2_replica' }, { name: 'SSD-Tier', free_gb: 880, shared: true, kind: 'virtual', policies: ['3_replica'], policy: '3_replica' }, { name: 'SAN-LUN01', free_gb: 9200, shared: true, kind: 'iscsi' }, { name: 'local-node2', free_gb: 410, shared: false, kind: 'local' }],
        isos: cn === 'hci-new.lab.local' ? ['ubuntu-22.04-live-server-amd64.iso', 'Windows_Server_2019.iso'] : ['hcimig-site.iso', 'ubuntu-22.04-live-server-amd64.iso'] };
      if (m[2] === 'vms') {
        if (conn.scale && conn.kind !== 'hci') { var sv = []; for (var vi = 0; vi < conn.scale.vms; vi++) { var vv = this.scaleVM(conn, vi); delete vv.os; sv.push(vv); } return conn.kind === 'hyperv' ? { vms: sv, listed_at: iso(Date.now() - 5000), list_error: '' } : { vms: sv }; }
        if (conn.kind === 'hyperv') return { vms: this.hvVMs(), listed_at: iso(Date.now() - 5000), list_error: '' };
        if (conn.kind === 'hci') return { vms: this.hciVMs() };
        return { vms: conn.kind === 'nutanix' ? this.nxVMs() : this.vmList() };
      }
      if (m[2] === 'detach' && method === 'POST' && conn.kind === 'hci') return this.hciPutBack(conn, q.vm);
      if (m[2] === 'detach' && method === 'POST') {
        conn.sources = conn.sources.filter(function (s) { return s.vm !== q.vm; });
        this.changed(); return { ok: true };
      }
      if (m[2] === 'places' && method === 'GET') return conn.scale ? this.scalePlaces(conn) : this.places(cn);
      if (m[2] === 'collector' && method === 'POST') {
        if (conn.collector && !(conn.collector.state === 'failed' && !conn.collector.vm_ref)) throw fail('this connection already has the collector ' + conn.collector.name);
        if (body.remote) {
          var cc = this.newCode('collector', true), res = this.deployCollector(conn, body);
          res.join_expires = cc.expires;
          return res;
        }
        return this.deployCollector(conn, body);
      }
      if (m[2] === 'collector' && method === 'DELETE') {
        var col = conn.collector;
        if (!col) throw fail('this connection has no collector');
        var rb = this.collectorBusy(col);
        if (rb && !q.force) {
          if (q.wait) { col.pending = { action: 'remove', asked: iso(Date.now()), why: '1 copies run through it (' + rb + ')' }; this.changed(); return { ok: true, pending: true }; }
          var re = fail('1 copy runs through this collector (' + rb + '): it is removed when they end', 409, 'busy'); re.job = rb; re.jobs = [rb]; throw re;
        }
        delete col.pending;
        col.state = 'removing'; col.step = 'stopping-readers';
        setTimeout(function () { if (conn.collector === col) { col.step = 'deleting-vm'; self.changed(); } }, 600);
        setTimeout(function () {
          if (conn.collector !== col) return;
          delete conn.collector;
          conn.sources = conn.sources.filter(function (s) { return !s.via; });
          Object.keys(self.nodes).forEach(function (k) { if (self.nodes[k].kind === 'collector' && self.nodes[k].name === col.name) delete self.nodes[k]; });
          self.changed();
        }, 1200);
        this.changed(); return { ok: true };
      }
      if (m[2] === 'attach' && method === 'POST' && conn.kind === 'hci') return this.hciAttach(conn, q);
      if (m[2] === 'attach' && method === 'POST') {
        if (conn.sources.some(function (s) { return s.vm === q.vm && (s.running || s.added); })) throw fail('this VM is already added');
        var via = conn.kind === 'hyperv' ? conn.name : conn.collector && conn.collector.state === 'ready' && conn.collector.online ? conn.collector.name : '';
        conn.sources.push({ vm: q.vm, name: q.name, running: true, error: '', via: via || undefined, added: !!via || undefined });
        var plat = conn.kind === 'hyperv' ? 'hyperv' : conn.kind === 'nutanix' ? 'nutanix' : 'vmware';
        var list = conn.scale ? (function () { var o = []; for (var vi = 0; vi < conn.scale.vms; vi++) o.push(self.scaleVM(conn, vi)); return o; })() : plat === 'hyperv' ? this.hvVMs() : plat === 'nutanix' ? this.nxVMs() : this.vmList();
        setTimeout(function () {
          var v = list.filter(function (x) { return x.ref === q.vm; })[0] || { name: q.name, guest: 'Other Linux (64-bit)', disk_bytes: 40 * GB, cpus: 2, memory_mb: 4096 };
          var os = plat === 'hyperv' ? (/dc|sql|fin/.test(v.name) ? 'Windows Server 2019 Standard' : 'Ubuntu 22.04.4 LTS') : v.guest;
          var n = self.agent(q.name || v.name, os, plat, plat === 'hyperv' && !/Generation 1/.test(v.guest) && v.name !== 'backup-proxy' ? 'uefi' : 'bios', v.cpus, Math.max(1, v.memory_mb / 1024), [Math.round(v.disk_bytes / GB)]);
          n.connection = conn.name;
          if (via) n.via = via; else delete n.via;
          self.changed();
        }, 2000);
        this.changed(); return { ok: true };
      }
    }
    throw fail('demo: ' + method + ' ' + p + ' is not simulated', 404);
  };
  // POST /api/nodes/<id>/uninstall: the agent removes itself, reports, exits.
  W.uninstall = function (id, forget) {
    var n = this.nodes[id], self = this;
    if (!n) throw fail('no such node', 404);
    if (!n.agent_files) throw fail('nothing was installed on this machine: it is read without an agent (or the agent is too old to remove itself)');
    var j = this.jobs[n.job_id];
    if (forget && j) throw fail('this source belongs to a migration; remove the agent from the machine page');
    if (j && (j.state === 'syncing' || j.state === 'cutover')) throw fail('a copy of ' + j.name + ' is running; remove the agent after it has finished');
    if (!n.online) { var e = fail('the agent on ' + n.name + ' is not reporting in: run this on that machine instead: ' + n.uninstall_command); e.command = n.uninstall_command; throw e; }
    n.removal = { state: 'removing', at: iso(Date.now()), command: n.uninstall_command, forget: forget };
    setTimeout(function () {
      if (forget && !self.jobs[n.job_id]) delete self.nodes[n.id];
      else {
        var af = n.agent_files;
        n.removal = { state: 'removed', at: iso(Date.now()), command: n.uninstall_command, result: { state: 'removed', removed: [af.program, af.spool].concat(af.dirs), program: af.os === 'windows' ? 'after-exit' : 'removed' } };
        n.online = false; n.last_seen = iso(Date.now());
      }
      self.changed();
    }, 1500);
    this.changed();
    return { ok: true };
  };
  // DELETE on a Hyper-V host: refused during a copy through it; otherwise its
  // readers stop and the host agent removes itself (or, silent, it is
  // forgotten at once and the command to run there comes back).
  W.removeHost = function (conn) {
    var self = this, host = null;
    Object.keys(this.nodes).forEach(function (k) { var n = self.nodes[k]; if (n.kind === 'hyperv-host' && n.name === conn.name) host = n; });
    for (var k in this.jobs) {
      var j = this.jobs[k], s = this.nodes[j.source_node];
      if (s && s.via === conn.name && (j.state === 'syncing' || j.state === 'cutover')) throw fail('a copy of ' + j.name + ' is running through the host agent on ' + conn.name + '; remove it after the copy has finished');
    }
    var command = "& 'C:\\Users\\Administrator\\hcimig.exe' agent --uninstall";
    if (!host || !host.online) {
      delete this.conns[conn.name];
      if (host) delete this.nodes[host.id];
      this.changed();
      return { ok: true, removing: false, command: command };
    }
    conn.removing = true;
    setTimeout(function () { delete self.conns[conn.name]; delete self.nodes[host.id]; self.changed(); }, 2500);
    this.changed();
    return { ok: true, removing: true, command: '' };
  };
  W.vmList = function () {
    var g = ['Microsoft Windows Server 2019 (64-bit)', 'Ubuntu Linux (64-bit)', 'Red Hat Enterprise Linux 8 (64-bit)', 'CentOS 7 (64-bit)', 'Microsoft Windows Server 2016 (64-bit)'];
    var names = ['app-frontend', 'billing-db', 'citrix-sf01', 'jump-host', 'k8s-worker-03', 'nas-gateway', 'pbx', 'sap-router', 'sql-reporting', 'web01'];
    return names.map(function (n, i) {
      return { ref: 'vm-' + (1201 + i * 13), name: n, power: i % 4 === 3 ? 'poweredOff' : 'poweredOn', guest: g[i % g.length], cpus: 2 + (i % 3) * 2, memory_mb: 4096 * (1 + i % 4), disk_bytes: (40 + i * 35) * GB, disks: 1 + (i % 2), snapshots: i === 5,
        networks: [['DMZ-VLAN40'], ['Databases'], ['Servers-VLAN20'], ['Servers-VLAN20', 'DMZ-VLAN40'], ['Servers-VLAN20', 'DC-Trunk'], ['Servers-VLAN20'], ['Voice'], ['Servers-VLAN20', 'DMZ-VLAN40'], ['Databases'], ['DMZ-VLAN40']][i] };
    });
  };

  W.createJob = function (b) {
    var n = this.nodes[b.source_node];
    if (!n || n.kind !== 'agent' || !n.machine) throw fail('pick an enrolled source');
    for (var k in this.jobs) if (this.jobs[k].source_node === n.id && this.jobs[k].state !== 'done') throw fail('source "' + n.name + '" already has job "' + this.jobs[k].name + '"', 409);
    var dest = b.destination || 'manual';
    if (!this.dests[dest]) throw fail('destination "' + dest + '" is not configured');
    // Software RAID as plain disks (the default where the reader offers it).
    var plan = n.machine.plain && (n.machine.plain.changes || []).length && !b.raid_as_is ? n.machine.plain : null;
    var from = withUSB(plan || n.machine, b.disks), every = from.disks.concat(from.usb_disks || []); from = from.disks;
    if (b.disks && b.disks.length) {
      // As the manager (disksleft.go, chosenDisksExist): every disk asked for must be there; the refusal names them.
      var have = every.map(function (d) { return String(d.name).toLowerCase(); });
      var missing = b.disks.filter(function (w) { return have.indexOf(String(w).toLowerCase()) < 0; });
      if (missing.length) {
        var names = every.map(function (d) { return '"' + d.name + '" (' + HC.core.size(d.size) + ')'; });
        throw fail((missing.length < b.disks.length ? 'a selected disk does not exist on the source' : 'none of the selected disks exist on the source') +
          ': asked for ' + missing.map(function (w) { return '"' + w + '"'; }).join(', ') + '; the source has ' + (names.join(', ') || 'none') + '. Give the disks by these names');
      }
    }
    pickEmpty({ disks: from }, b.disks, b.empty_disks || []);
    var j = this.job(n, { state: 'new', name: b.name || n.name, dest: dest, interval: b.interval_min || 0, keepMac: b.keep_mac, keepUuid: b.keep_uuid, freeze: b.freeze, shutdown: b.shutdown_source, after: b.source_after, start: b.start_destination, limit: b.limit_mbps, times: b.times, path: b.path, ageMin: 0, keepAgent: b.keep_agent, disks: b.disks });
    j.created = iso(Date.now());
    if (this.session && this.session.name) j.account = this.session.name; // the named account that set it up ('' = admin)
    if (b.params) j.params = b.params;
    if (Date.parse(b.first_copy_at || '') > Date.now()) j.first_copy_at = b.first_copy_at;
    this.offToo(j, b.off_stays_off);
    if (j.params && j.params.tpm) { if (j.params.tpm === 'on') j.spec.tpm = true; else delete j.spec.tpm; }
    if (b.auto_start && !this.isManual(j)) { j.auto_start = true; j._autoAt = Date.now() + 1500; }
    if (b.raid_as_is) j.raid_as_is = true;
    // The cards the new VM gets one for, as the manager (cards.go).
    var key = function (x) { return String(x.mac || '').toLowerCase() + ' ' + x.name; }, nics = n.machine.nics || [];
    var left = nics.map(function (x, i) { return b.cards && b.cards.length ? b.cards.indexOf(key(x)) < 0 && b.cards.indexOf(x.name) < 0 : !!x.left_out; });
    if (left.some(Boolean) && !left.every(Boolean)) {
      if (b.cards) j.cards = b.cards;
      j.cards_left = nics.filter(function (x, i) { return left[i]; }).map(key);
      j.spec.nics = j.spec.nics.filter(function (x, i) { return !left[i]; });
    }
    if (plan) {
      j.plain_disks = true; j.plain_dropped = plan.dropped || [];
      j.plain_changes = plan.changes.filter(function (c) { return !(b.disks && b.disks.length) || b.disks.indexOf(c.disk) >= 0; });
      j.spec.disk_mb = from.map(function (d) { return Math.ceil(d.size / MB); });
    }
    if (b.disks && b.disks.length) { j.disks = b.disks; j.spec.disk_mb = from.filter(function (d) { return b.disks.indexOf(d.name) >= 0; }).map(function (d) { return Math.ceil(d.size / MB); }); }
    if ((b.empty_disks || []).length) this.setEmpty(j, b.empty_disks, true);
    this.changed();
    return { id: j.id };
  };

  // The record of what changed (round 9): per kind of source, as
  // GET /api/options change_record.
  // The records of each kind and what they were tested with: as the manager's
  // table (platform.go), whose sentences the texts have.
  W.REC_MECHS = { vmware: ['write-tracking', 'unchanged-check'], hyperv: ['write-tracking'], nutanix: ['write-tracking'], scp: ['write-tracking'], linux: ['write-tracking'], 'linux-old': ['write-tracking'], windows: ['write-tracking'], image: ['unchanged-check'] };
  // The one that has run on no real system yet is off until a person switches it on, the others are trusted (trust.go, recordDefault).
  W.recProven = function (k) { return k !== 'linux-old'; };
  W.recDefault = function (k) { return W.recProven(k) ? 'trusted' : 'off'; };
  W.recordModes = function () {
    var self = this, out = {};
    Object.keys(W.REC_MECHS).forEach(function (k) {
      var set = (self.options.change_record || {})[k], run = W.recProven(k), def = W.recDefault(k);
      out[k] = { mode: set || def, default: def, set: !!set, mechs: W.REC_MECHS[k].map(function (m) { return { id: m, name: k + ': ' + m, proven: run, note: HC.i18n.dicts.en['rec.tested.' + k + '.' + m] }; }) };
    });
    return out;
  };
  W.recKind = function (j) {
    var n = this.nodes[j.source_node] || {}, p = ((n.machine || {}).platform) || '';
    return p === 'vsphere' ? 'vmware' : p === 'hyperv' ? 'hyperv' : p === 'nutanix' ? 'nutanix' : /windows/i.test(n.os || (n.machine || {}).os || '') ? 'windows' : n.via ? 'vmware' : 'linux';
  };
  W.recHow = { vmware: 'VMware changed-block tracking', hyperv: 'Hyper-V resilient change tracking', nutanix: 'Nutanix changed regions', linux: 'the kernel\'s block trace (managed agent)', windows: 'the disk I/O event trace of Windows (ETW, managed agent)', image: 'the kernel\'s write counters of the hcimig image' };
  W.recordOf = function (j) {
    var k = this.recKind(j), mode = ((j.params || {}).change_record) || ((this.options.change_record || {})[k]) || W.recDefault(k);
    return { kind: k, mode: mode, how: W.recHow[k], proven: W.recProven(k) };
  };
  W.shortCutover = function (j) {
    if (!j || j.state === 'done') return null;
    var r = this.recordOf(j);
    if (j.record_wrong) return { short: false, how: r.how, why: 'the change record of ' + r.how + ' missed ' + j.record_wrong.missed + ' block(s) on ' + String(j.record_wrong.at).slice(0, 10) + ': ' + (this.recordMissOpen(j) ? 'not repaired yet, the next copy sends them' : 'repaired') + '; short cutovers are off for this machine, every copy compares the whole disks', proven: false, record: r.mode, missed: this.recordMissOpen(j) ? j.record_wrong.missed : 0 };
    if (j.tracking_fail && j.tracking_fail.dead) return { short: false, how: r.how, why: 'the source platform does not answer what was written since a copy (' + j.tracking_fail.error + '): every copy, and the final copy of a cutover, compares the whole disks', record: r.mode };
    if (r.mode === 'off') return { short: false, how: r.how, why: 'the source\'s record of what changed is switched off for this kind of source (Settings) or this machine: every copy compares the whole disks', proven: false, record: 'off' };
    return { short: true, how: r.how, why: r.mode === 'checked' ? 'the record of what changed is set to checked: each copy also compares a random sample outside what it reports, and before the cutover hcimig compares the whole disk while the machine keeps running' : '', proven: r.proven, record: r.mode };
  };
  // Not repaired yet: the copy that found it has not ended well.
  W.recordMissOpen = function (j) {
    var w = j && j.record_wrong;
    return !!(w && j.state !== 'done' && w.repaired === false);
  };
  W.recordWrongSeed = function () {
    var self = this, js = Object.keys(this.jobs).map(function (k) { return self.jobs[k]; });
    var j = js.filter(function (x) { return x.state === 'synced'; })[0] || js.filter(function (x) { return x.state !== 'done' && x.state !== 'cutover' && x.passes.some(function (p) { return p.ok; }); })[0];
    if (!j) return;
    var r = this.recordOf(j), at = Date.now() - 3 * 3600e3;
    j.record_wrong = { at: iso(at), pass: j.passes.length - 1, kind: r.kind, mech: 'writes', how: r.how, mode: r.mode, audit: false, repaired: true, missed: 12, platform: '', agent: '', version: W.VERSION,
      disks: [{ disk: 0, size: 64 * 1073741824, missed: 12, missed_at: [1048576, 2097152], areas: 3, sampled: 4096 }] };
    this.jobLog(j, at, 'the change record of ' + r.how + ' missed 12 block(s) (found by the random sample): repaired; short cutovers are off for this machine');
    this.changed();
  };
  // elsewhereSeed: a site's line got another address, and its server asks from there to
  // go on as the source of j (manager/elsewhere.go).
  W.elsewhereSeed = function (j) {
    var at = Date.now() - 4 * 60000, n = this.nodes[j.source_node];
    Object.assign(n, { online: false, last_seen: iso(at - 26 * 60000), remote: '203.0.113.9' });
    j.source_elsewhere = { at: iso(at), from: '198.51.100.7', was: n.remote, name: n.name, ips: ['192.168.1.20'] };
    this.jobLog(j, at, 'a machine with the source\'s network card reports from 192.168.1.20 (reported through 198.51.100.7), before it was 203.0.113.9, and nothing it says of itself shows that it is the source: a person has to say whether it is');
    this.changed();
  };
  // claimSeed: a second machine reported as the new VM of a synced job; the
  // manager refused it and paused the job (round 11, cause vm-claimed).
  W.claimSeed = function () {
    var self = this, j = Object.keys(this.jobs).map(function (k) { return self.jobs[k]; }).filter(function (x) { return x.state === 'synced' && !x.record_wrong; })[0];
    if (!j) return;
    var at = Date.now() - 25 * 60000;
    j.claimed = { at: iso(at), from: '192.0.2.77', name: j.name + '-clone' };
    j.next_sync = '0001-01-01T00:00:00Z';
    this.jobLog(j, at, 'a second machine (' + j.name + '-clone, 192.0.2.77) reported as the new VM: refused; the job is paused until a person chooses');
    this.changed();
  };
  // madeWith: as the manager, what the new VM was made with.
  W.madeWith = function (j, at) {
    var d = this.dests[j.destination], p = (d && d.params) || {}, tg = j.target || {};
    if (!d || d.driver === 'manual') return { at: iso(at) };
    var net = p.network_name || p.network || '';
    return { at: iso(at), storage: tg.datastore || p.storage_name || p.storage || '', networks: ((j.spec || {}).nics || []).map(function (n, i) { return (!tg.pool && tg.cards && tg.cards[i] && tg.cards[i].network) || net; }) };
  };
  // As the manager (roles.go): what the machine was found to be, for the
  // Cut over dialog, and what holds the cutover of a domain controller.
  var ROLE_LABEL = { 'domain-controller': 'domain controller', exchange: 'Exchange server', 'failover-cluster': 'Windows failover cluster node', postgresql: 'PostgreSQL', mysql: 'MySQL / MariaDB', oracle: 'Oracle Database', mongodb: 'MongoDB', redis: 'Redis / Valkey', 'dfs-replication': 'DFS Replication', etcd: 'etcd', 'dhcp-server': 'DHCP server', 'certificate-authority': 'certificate authority', 'file-server': 'file server', 'vm-host': 'Hyper-V host' };
  var DC_WHY = 'this machine is a domain controller, and as set up its source keeps running on the network until after the final copy: the new VM would start with a state the other domain controllers have moved past (USN rollback). Choose that the source is shut down, or taken off the network, at the cutover where its platform does that before the final copy, or confirm that you want to go on as it is (accept-role domain-controller)';
  W.roleLabel = function (r) { return r.kind === 'sql-server' ? (r.name === 'MSSQLSERVER' ? 'SQL Server (default instance)' : 'SQL Server (instance ' + r.name + ')') : r.kind === 'sap' ? 'SAP (' + r.name + ')' : r.kind === 'licence-service' ? 'licence service (' + r.name + ')' : r.kind === 'iscsi' ? 'iSCSI client (' + r.name + ')' : r.kind === 'database' ? r.name : ROLE_LABEL[r.kind] || r.kind; };
  W.isDC = function (j) { return ((j.guest_roles || {}).roles || []).some(function (r) { return r.kind === 'domain-controller'; }); };
  W.dcOffFirst = function (j, after) {
    var src = this.nodes[j.source_node];
    return HC.core.shutdownFirst(j, src, after) || HC.core.disconnectFirst(j, src, after);
  };
  // As the manager (roles.go, dcStop): what the agent can stop to make it safe.
  W.dcStop = function (j) {
    if (!HC.core.stopsServices(this.nodes[j.source_node])) return [];
    return ((j.guest_roles || {}).roles || []).filter(function (r) { return r.kind === 'domain-controller'; }).map(function (r) { return r.stop || []; })[0] || [];
  };
  W.dcHold = function (j) {
    var src = this.nodes[j.source_node], m = (src && src.machine) || {};
    if (!this.isDC(j) || j.role_ack || m.boot_image || this.dcOffFirst(j, HC.core.sourceAfter(j))) return '';
    var stop = this.dcStop(j), named = HC.core.stopServices(j, this.nodes[j.source_node]).map(function (n) { return n.toLowerCase(); });
    if (stop.length && named.indexOf(stop[0].toLowerCase()) >= 0 && ['shutdown', 'disconnect'].indexOf(HC.core.sourceAfter(j)) >= 0) return '';
    return DC_WHY;
  };
  // As the manager (shadowlive.go): the last copy of a Windows machine read
  // volumes without a shadow copy.
  W.liveHoldOf = function (j) {
    var l = j.shadow_live, src = this.nodes[j.source_node], m = (src && src.machine) || {};
    if (!l || m.boot_image) return null;
    var h = { holds: !l.accepted_at, why: 'the last copy of this machine read ' + (l.volumes || []).join('; ') + ' while Windows was running, without a shadow copy. Make another copy that reads them from a shadow copy, migrate the machine powered off from the boot image, or confirm that you want to go on as it is (accept-live yes)', volumes: l.volumes || [], at: l.at, accepted: !!l.accepted_at };
    if (h.volumes.length && h.volumes.every(function (v) { return v.indexOf('takes only NTFS and ReFS volumes') >= 0; })) h.no_shadow = true;
    if (l.accepted_at) { h.accepted_at = l.accepted_at; h.accepted_by = l.accepted_by || 'admin'; }
    return h;
  };
  // As the manager (onemoment.go): a final copy of this running machine would
  // not show one moment, or the last one did not.
  W.momentHoldOf = function (j) {
    var o = j.one_moment, src = this.nodes[j.source_node], m = (src && src.machine) || {}, needs = pauseNeeds(j);
    if (!o || o.used || (j.freeze && !o.paused && !needs) || (m.platform !== 'linux' && !HC.core.winAgent(src)) || m.boot_image) return null;
    var tried = !(o.disks || []).length, h = { holds: j.freeze && needs ? !o.pause_at : !tried && !o.accepted_at, tried: tried || undefined, paused: o.paused, why: o.why, at: o.at, accepted: !!o.accepted_at };
    if (o.accepted_at) { h.accepted_at = o.accepted_at; h.accepted_by = o.accepted_by || 'admin'; }
    if (needs) { h.pause_needs_s = needs; h.pause_max = o.pause_max; h.pause_accepted = !!o.pause_at || undefined; }
    return h;
  };
  // pauseNeeds: the shortest copy after the first, where its agent ends a pause
  // of the writes sooner; 0: it does not.
  function pauseNeeds(j) {
    var o = j.one_moment, took = 0;
    if (!o || !(o.disks || []).length || !o.pause_max) return 0;
    j.passes.filter(function (p) { return p.ok && !p.final; }).slice(1).forEach(function (p) { if (!p.unchanged && (!took || p.seconds < took)) took = p.seconds; });
    return took > o.pause_max * 60 ? took : 0;
  }
  // As the manager (emptydisks.go): disks that are to be new and empty hold what the new VM needs (empty_needed).
  var NEEDED = { start: 'the machine starts from it', paging: 'the page file or swap file of the system lies on it', data: 'data of a database lies on it' };
  function notEmptyText(l) {
    return l.map(function (n) { return 'disk ' + n.disk + ' cannot be new and empty on the new VM: ' + NEEDED[n.why] + (n.who ? ': ' + n.who : '') + (n.on ? ' (' + n.on + ')' : ''); }).join('. ') + '. Choose to copy it';
  }
  W.emptyHoldOf = function (j) {
    var need = j.empty_needed || [], disks = ((this.nodes[j.source_node] || {}).machine || {}).disks || [];
    if (!need.length || j.state === 'cutover' || j.state === 'done') return undefined;
    var size = disks.reduce(function (s, d) { return s + (need.some(function (n) { return n.disk === d.name; }) ? d.size : 0); }, 0);
    return { why: notEmptyText(need), disks: need, size: size, seconds: Math.round(size / 180e6) };
  };
  // pickEmpty: the disks of a new VM; it refuses names of disks that cannot be new and empty.
  function pickEmpty(m, pick, names) {
    var disks = m.disks.filter(function (d) { return !(pick || []).length || pick.indexOf(d.name) >= 0; });
    var bad = names.map(function (x) { var d = disks.filter(function (y) { return y.name === x; })[0], n = d && (d === disks[0] ? { why: 'start' } : d.not_empty); return n && Object.assign({ disk: x }, n); }).filter(Boolean);
    if (bad.length) throw fail(notEmptyText(bad));
    return disks;
  }
  // setEmpty: which disks of j its new VM gets new and empty. first: at its set-up.
  W.setEmpty = function (j, names, first) {
    var disks = pickEmpty(this.nodes[j.source_node].machine, j.disks, names), was = j.empty_disks || [];
    if (!first && j.state === 'syncing') throw fail('empty_disks: a copy of this machine is running. Change this when it has ended, or stop the copy first');
    j.disks = disks.map(function (d) { return d.name; });
    var said = function (l) { return disks.filter(function (d) { return l.indexOf(d.name) >= 0; }).map(function (d) { return d.name + ' (' + HC.core.size(d.size) + ')'; }).join(', '); };
    var on = names.filter(function (x) { return was.indexOf(x) < 0; }), off = was.filter(function (x) { return names.indexOf(x) < 0; });
    var shares = disks.reduce(function (l, d) { return on.indexOf(d.name) >= 0 ? l.concat(d.shares || []) : l; }, []);
    if (on.length) this.jobLog(j, Date.now(), 'as chosen, the new VM gets ' + said(on) + ' new and empty: what is on it now is not copied' + (first ? '' : ' any more') + '. Its folders have to be made again by the program that uses it' +
      (shares.length ? ', and after the cutover by hand those that others reach over the network: ' + shares.join(', ') : ''));
    if (off.length) this.jobLog(j, Date.now(), said(off) + ' is copied, from the next copy on');
    j.empty_disks = names.length ? names : undefined;
    j.empty_needed = (j.empty_needed || []).filter(function (n) { return names.indexOf(n.disk) >= 0; });
  };
  // As the manager (staybehind.go): disks this machine uses that no copy has.
  W.stayHoldOf = function (j) {
    var src = this.nodes[j.source_node], l = ((src && src.machine) || {}).stay_behind || [], a = j.stay_behind;
    if (!l.length) return null;
    var ok = !!a && l.every(function (d) { return (a.disks || []).indexOf(d.name) >= 0; });
    var h = { holds: !ok, why: l.map(function (d) { return d.name + ' on ' + d.on; }).join(', ') + ': this machine uses them, and they cannot be copied the way it is read. The new VM would start without them. To bring them along, migrate the machine with the agent inside it, which reads every disk its system has. If the new VM does not need them, or gets their data another way, say that they stay behind on purpose (accept-stay-behind yes)', disks: l, accepted: ok };
    if (ok) { h.accepted_at = a.accepted_at; h.accepted_by = a.accepted_by || 'admin'; }
    return h;
  };
  W.cutoverHold = function (j) {
    var h = this.liveHoldOf(j), o = this.momentHoldOf(j), s = this.stayHoldOf(j), e = this.emptyHoldOf(j);
    return (e && e.why) || this.dcHold(j) || (h && h.holds ? h.why : '') || (s && s.holds ? s.why : '') || (o && o.holds && j.freeze && o.pause_needs_s ? "this machine's writes are to be paused for its final copy, and as they are not recorded, for as long as that copy reads. Its copies so far took longer than the " + o.pause_max + ' minutes after which its agent ends a pause: the final copy would not be used. Install its agent again with a longer --freeze-max and make one more copy; or migrate it powered off from the boot image; or say that the pause is to be tried anyway (accept-live pause)' : '') || (o && o.holds ? 'this machine is read while it runs, and ' + o.why + '. Parts of its final copy would be older than others, which can damage a file system or a database without any sign of it. Have its writes paused for the final copy, or migrate it powered off from the boot image; or say that you want to go on as it is (accept-live yes)' : '');
  };
  // As the manager (standin.go): who does the work of a machine while it is off.
  function standRows(m) {
    return (m.stand_ins || []).slice(0, 1).map(function (s) {
      var at = (s.addrs || []).join(', '), who = (s.with || []).join(', ') || 'another server', c = s.kind === 'cluster';
      return { kind: 'stand-in-' + s.kind, name: s.name, label: c ? 'cluster ' + s.name : 'shared address ' + at, evidence: '', with: s.with, addrs: s.addrs, shared_disks: s.disks,
        note: c ? 'while the source is off, its work moves to ' + who + ' (cluster ' + s.name + '). That is normal: the new VM catches up by itself' + (at ? '. The source is in charge now (' + at + '): move its roles to another node before the cutover' : '')
          : 'while the source is off, its shared address (' + at + ') moves to ' + who + '. That is normal: nothing to do' };
    });
  }
  W.startByHand = function (j) {
    var l = handStarts((this.nodes[j.source_node] || {}).machine || {});
    return l.length ? { services: l, off: (j.params || {}).start_by_hand === 'off' || undefined } : undefined;
  };
  W.cutoverRoles = function (j) {
    var self = this, src = this.nodes[j.source_node], m = (src && src.machine) || {}, hold;
    var roles = ((j.guest_roles || {}).roles || []).map(function (r) {
      var c = { kind: r.kind, label: self.roleLabel(r), evidence: r.evidence, note: self.roleLabel(r) + ' (' + r.evidence + ')' };
      if (r.name) c.name = r.name;
      if (r.stop && r.stop.length) c.stop = r.stop;
      ['partners', 'link', 'state', 'old_tables', 'with', 'takes_over'].forEach(function (k) { if (r[k]) c[k] = r[k]; });
      var card = r.kind === 'licence-service' && licenceCard(r, m);
      var byID = r.kind === 'licence-service' && licenceID(r, m);
      if (card && j.keep_mac || byID && j.keep_uuid) return null; // nothing is left to do
      if (byID) c.bound = 'id';
      if (card) Object.assign(c, { bound: 'card', card: card.name, mac: card.mac });
      if (r.kind === 'domain-controller' && !m.boot_image) {
        hold = { kind: r.kind, holds: !!self.dcHold(j), why: DC_WHY, safe_after: ['shutdown', 'disconnect'].filter(function (a) { return self.dcOffFirst(j, a); }), accepted: !!j.role_ack };
        if (self.dcStop(j).length) hold.safe_stop = self.dcStop(j);
        if (j.role_ack) hold.accepted_at = j.role_ack.at;
      }
      return c;
    });
    roles = standRows(m).concat(roles.filter(Boolean));
    if (byHand(m)) roles.push({ kind: 'by-hand', label: byHand(m), evidence: '', note: byHand(m) });
    var prog = namesOf(programs(m));
    behindByKind(m).forEach(function (x) { roles.push({ kind: 'attached', name: x.kind, label: x.names, evidence: '', note: CUT[x.kind].replace('%s', x.names) }); });
    if (prog) roles.push({ kind: 'program', label: prog, evidence: '', note: HANGS.program.replace('%s', prog) });
    var far = apart(src || {}, (j.guest_roles || {}).roles);
    if (far) roles.push({ kind: 'far', label: far + ' ms', evidence: '', note: 'a ping from the source\'s site to the new VM takes ' + far + ' ms. Programs that stay there and use this machine\'s database or shared folders directly get slower. Try one first: "Checked before starting" on this machine\'s page says how' });
    // Whom it connects to regularly (callsahead.go): another address is not known there, and two machines would do the same work.
    var to = (((j.target || {}).cards) || []).map(function (c) { return c.ip; }).concat((j.new_addrs || []).map(function (c) { return (c.address || '').split('/')[0]; })).filter(function (ip) { return ip && ((src || {}).ips || []).indexOf(ip) < 0; }).join(', ');
    if (j._worksWith && to) roles.push({ kind: 'new-address', name: to, label: j._worksWith, evidence: '', note: W.newAddress(to, j._worksWith) });
    if (j._worksWith) roles.push({ kind: 'works-with', label: j._worksWith, evidence: '', note: 'left running, the source works on with ' + j._worksWith + ' beside the new VM: what one fetches, the other never gets, and scheduled jobs run twice. Shut it down, disconnect it, or stop those programs on it' });
    return { roles: roles, hold: hold };
  };
  W.newAddress = function (to, who) { return 'the new VM gets another IP address: ' + to + '. The machines it connects to, or a firewall on the way, may have to allow it before the cutover: ' + who; };
  // The first names of a list, as the manager says them.
  function someNames(l) { return { names: l.slice(0, 3), n: l.length }; }
  // dueJobs: what these machines start by themselves (manager/duejobs.go): at(t): the jobs that a cutover at that time
  // cuts into; free(from, to): the next time without one.
  W.dueJobs = function (js) {
    var self = this, HOUR = 3600000, all = [], out = { all: [] }, own = [], on = [];
    js.forEach(function (j) {
      var n = self.nodes[j.source_node] || {}, m = n.machine || {};
      if (j.state === 'done' || j.state === 'cutover' || m.boot_image || self.srcOff(j)) return;
      ((m.scheduled || {}).jobs || []).forEach(function (s) {
        out.all.push(s.name);
        if (s.elsewhere) { if (own.indexOf(s.name) < 0) own.push(s.name); on.push(j.name); }
        (s.times || []).forEach(function (x) { x.at.forEach(function (min) { all.push({ name: s.name, machine: js.length > 1 ? j.name : undefined, min: min, took_s: s.took_s }); }); });
      });
    });
    if (own.length) { out.own = { programs: own }; if (js.length > 1) out.own.machines = someNames(on.sort()); }
    out.at = function (t) {
      var l = [];
      all.forEach(function (x) {
        for (var k = -1; k < 2; k++) {
          var d = new Date(t); d.setHours(0, x.min + k * 1440, 0, 0);
          if (+d < t + HOUR / 2 && +d + (x.took_s * 1000 || HOUR) > t) l.push({ name: x.name, machine: x.machine, at: iso(+d), took_s: x.took_s });
        }
      });
      l.sort(function (a, b) { return a.at < b.at ? -1 : a.at > b.at ? 1 : (a.machine || '') < (b.machine || '') ? -1 : 1; });
      return l.length ? { jobs: l.slice(0, 3), more: Math.max(0, l.length - 3) || undefined } : undefined;
    };
    out.near = function (at, from, to) {
      var step = HOUR / 4, first = Math.ceil(Math.max(at, from) / step) * step, t;
      for (t = first; t <= to; t += step) if (!out.at(t)) return t;
      for (t = Math.floor(Math.min(first, to) / step) * step; t >= from; t -= step) if (!out.at(t)) return t;
      return 0;
    };
    return out;
  };
  W.cutoverCheck = function (j) {
    var lp = j.passes.filter(function (p) { return p.ok; }).pop(), r = this.recordOf(j), notNow = '', cr = this.cutoverRoles(j), due = this.dueJobs([j]);
    if (j.state === 'done' || j.state === 'cutover') notNow = 'the cutover has started or is over';
    else if (j.state === 'syncing') notNow = 'a copy is running';
    else if (j.state !== 'synced' && j.state !== 'ready' && j.state !== 'failed') notNow = 'the machine is not copied and ready (it is ' + this.stateWords(j.state) + ')';
    var size = (j.progress && j.progress.total_size) || 64 * 1073741824, cmp = r.mode === 'checked' && !j.record_wrong;
    var fc = Object.assign({}, this.forecastOf(j), { how: r.how, record: r.mode, record_proven: r.proven, compare_first: cmp, compare_seconds: cmp ? Math.round(size / 180e6) : 0 });
    if (lp) { var end = Date.parse(lp.start) + (lp.seconds || 0) * 1000; fc.last_copy_at = iso(end); fc.last_copy_age_s = Math.max(0, Math.round((Date.now() - end) / 1000)); }
    // As the manager: a machine going into a pool, SCP is asked here.
    var scpAsked = !!(j.target && j.target.pool && !(j.scp && j.scp.state === 'done')), scpNo = scpAsked && j.scp_refuse ? j.scp_refuse : '';
    if (scpNo && !notNow) notNow = 'SCP would not take the new VM: ' + scpNo;
    return { job: j.id, can: !notNow, not_now: notNow, scp_asked: scpAsked || undefined, scp: scpNo || undefined, steps: notNow ? [] : (cmp ? ['compare', 'final'] : ['final']), forecast: fc, short_cutover: this.shortCutover(j),
      record: { mode: r.mode, from: (j.params || {}).change_record ? 'job' : (this.options.change_record || {})[r.kind] ? 'settings' : 'default', proven: r.proven, kind: r.kind, note: '' }, record_wrong: j.record_wrong || null, unreadable: j.unreadable || null,
      roles: cr.roles, role_hold: cr.hold, live_hold: this.liveHoldOf(j) || undefined, moment_hold: this.momentHoldOf(j) || undefined, stay_hold: this.stayHoldOf(j) || undefined, address_taken: ((j.addr_ahead || {}).taken || []).length ? j.addr_ahead : undefined, empty_hold: this.emptyHoldOf(j),
      restart_wait_since: this.restartWait(j) || undefined, shutdown_needs: this.shutdownNeeds(j) || undefined, pair: this.pairView(j),
      start_by_hand: this.startByHand(j), due: due.at(Date.now()), scheduled: due.all[0] && someNames(due.all), own_times: due.own,
      keep_mac_for: this.aheadOf(j).keep_mac_for, keep_uuid_for: this.aheadOf(j).keep_uuid_for, gets_uuid: this.aheadOf(j).gets_uuid, addresses: (this.addressesOf(j) || []).filter(function (c) { return c.address || c.other_network || (c.gone || []).length > (c.dhcp ? 1 : 0); }), new_address: this.apartAhead(j) || undefined, not_adapted: j.no_system ? '?' : NOT_ADAPTABLE.test(((this.nodes[j.source_node] || {}).machine || {}).os || '') ? this.nodes[j.source_node].machine.os : undefined };
  };
  // As the manager (restartwait.go): what a person can still put right on a source before its cutover.
  W.restartWait = function (j) {
    return j.state === 'cutover' || j.state === 'done' || this.srcOff(j) ? null : ((this.nodes[j.source_node] || {}).machine || {}).restart_wait_since || null;
  };
  W.shutdownNeeds = function (j) {
    return j.state === 'cutover' || j.state === 'done' || this.srcOff(j) || (j.source_after || (j.shutdown_source ? 'shutdown' : 'keep')) !== 'shutdown' ? '' : ((this.nodes[j.source_node] || {}).machine || {}).shutdown_needs || '';
  };
  W.putRight = function (js) {
    var some = function (l) { return l.length ? { count: l.length, names: l.map(function (j) { return j.name; }).sort().slice(0, 10) } : null; };
    var leases = js.filter(function (j) { var k = this.aheadOf(j).keep_mac_for; return k && k.why === 'dhcp' && !k.on && k.by === 'settings'; }, this);
    return { dhcp: leases.length ? Object.assign(some(leases), { ids: leases.map(function (j) { return j.id; }) }) : null, restart_waits: some(js.filter(this.restartWait, this)), shutdown_needs: some(js.filter(this.shutdownNeeds, this)),
      attached: some(js.filter(function (j) { return this.hangsOn(j, (this.nodes[j.source_node] || {}).machine || {}); }, this)),
      other_start: some(js.filter(function (j) { return j.other_start && j.state !== 'cutover' && j.state !== 'done'; })), same_name: some(js.filter(this.sameNameOf, this)) };
  };
  // As the manager (takeback.go): a stop where no copy runs takes back what
  // waits and would start by itself.
  W.takeBack = function (j, retried) {
    var cut = !!j.cutover_ordered, waits = ['queued_at', 'source_wait', 'collector_wait', 'reader_wait'].filter(function (k) { return j[k]; });
    if (!cut && !waits.length && retried) return { took_back: ['retry'], said: 'the copy is not tried again by itself' };
    if (!cut && !waits.length) {
      throw Object.assign(fail('no copy is running or waiting on this machine, and no cutover of it waits to begin'), { nothing: true });
    }
    j.detail = (cut ? 'the cutover ordered at ' + iso(j.cutover_ordered).slice(11, 16) + ' UTC' : 'the copy that waited') + ' is taken back' + (j.cutover_waits ? '. It waited: ' + j.cutover_waits : '') + (cut ? '. Nothing was done to the source' : '');
    if (cut && j.cutover_plan === j.cutover_ordered) { delete j.cutover_plan; delete j.plan_wait; }
    waits.concat(['cutover_ordered', 'cutover_waits', 'cutover_waits_for', 'then_cutover', 'queued_behind', 'queue_for', 'queue_pos', 'queue_len', 'queue_until']).forEach(function (k) { delete j[k]; });
    this.jobLog(j, Date.now(), 'stopped by a person before it had begun: ' + j.detail);
    this.changed();
    return { took_back: (cut ? ['cutover'] : []).concat(waits.length ? ['copy'] : []), said: j.detail };
  };
  // The orders that end a pending automatic retry (retry.go), and what stands again when an order is refused.
  W.ENDS_RETRY = ['sync', 'start', 'verify', 'reset-tracking', 'cutover', 'provision', 'bind', 'claim-recreate', 'boot', 'source-off', 'start-vm', 'go-back', 'stop', 'stop-retry', 'pause', 'delete'];
  W.action = function (id, action, arg) {
    var j = this.jobs[id], was = j && { state: j.state, detail: j.detail, paused: j.paused, retry_at: j.retry_at, retry_no: j.retry_no, retry_max: j.retry_max };
    try {
      return this.order(id, action, arg);
    } catch (e) {
      if (j && j.state === was.state && (was.retry_at && !j.retry_at || was.paused && !j.paused)) {
        Object.assign(j, was);
        this.jobLog(j, Date.now(), 'that order was refused (' + e.message + '): ' + (was.retry_at ? 'the machine is tried again by itself as before' : 'the machine stays paused'));
      }
      throw e;
    }
  };
  W.order = function (id, action, arg) {
    var j = this.jobs[id], self = this;
    if (!j) throw fail('no such job', 404);
    if (action === 'rename') {
      var nm = String(arg || '').trim();
      if (!nm) throw fail('give the new VM\'s name');
      if (j.vm && j.vm.id) throw fail('the new VM exists already as ' + (j.vm.name || j.name) + ': rename it on the platform');
      if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over');
      this.jobLog(j, Date.now(), 'the new VM will be called ' + nm + ' (was ' + j.name + ')');
      j.name = nm; this.changed(); return;
    }
    if (action === 'change-record') {
      if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started');
      if (['off', 'checked', 'trusted', 'default'].indexOf(arg) < 0) throw fail('mode: off, checked, trusted or default');
      j.params = Object.assign({}, j.params); if (arg === 'default') delete j.params.change_record; else j.params.change_record = arg;
      this.changed(); return;
    }
    var lp = j.passes[j.passes.length - 1], retried = !!j.retry_at;
    if (j.retry_at && W.ENDS_RETRY.indexOf(action) >= 0) {
      delete j.retry_at; delete j.retry_no; delete j.retry_max;
      if (j.state === 'failed') j.detail = 'it is not tried again by itself any more: a person chose something else';
      this.jobLog(j, Date.now(), 'it is not tried again by itself any more: a person chose ' + action);
    }
    switch (action) {
      case 'update-agent': {
        const src = this.nodes[j.source_node], u = src && src.updating;
        if (!u) throw fail('the agent on ' + j.name + ' is not older than this manager');
        src.version = W.VERSION;
        delete src.updating;
        j.record_lost = { at: iso(this.now), source: true };
        this.jobLog(j, Date.now(), 'a person ordered the update of the agent from ' + u.from + ' to ' + u.to + ': its record of what was written ends with it, so the next copy reads and compares every disk');
        break;
      }
      case 'reset-tracking':
        if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over');
        if (!j.tracking_fail) throw fail('only the change tracking of a VMware VM that is read through vSphere can be reset');
        delete j.tracking_fail;
        return this.action(id, 'sync', '');
      case 'verify':
        // The copy that compares every block (round 6).
        if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over');
        if (['ready', 'synced', 'failed'].indexOf(j.state) < 0) throw fail('no copy can start now: this machine is ' + this.stateWords(j.state));
        j.rehash_next = true;
        this.jobLog(j, Date.now(), 'a person asked for a copy that re-reads the new VM\'s disks and compares every block with the source');
        this.changed();
        return this.orderCopy(j);
        break;
      case 'stop-retry':
        break;
      case 'accept-unreadable':
        if (!j.unreadable) throw fail('no part of this source was left unread');
        j.unreadable.accepted = arg === 'yes'; j.unreadable.accepted_at = j.unreadable.accepted ? iso(Date.now()) : undefined;
        this.jobLog(j, Date.now(), j.unreadable.accepted ? 'a person accepted zeros where the source could not be read: the next final pass goes on' : 'zeros no longer accepted: a cutover is refused while parts cannot be read');
        break;
      case 'accept-role':
        // As the manager: a person's word to cut over a domain controller as it is.
        if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over');
        if (arg === 'domain-controller') {
          if (!this.isDC(j)) throw fail('this machine was not found to be a domain controller: there is nothing to confirm');
          j.role_ack = { kind: arg, at: iso(Date.now()) };
          this.jobLog(j, Date.now(), 'a person chose to cut over this domain controller although its source is not shut down or taken off the network before the final copy. That is right only for the only domain controller of its domain, or one that no longer replicates');
        } else if (arg === 'off' || arg === 'no') {
          if (j.role_ack) this.jobLog(j, Date.now(), 'the word to cut over this domain controller as it is was taken back');
          delete j.role_ack;
        } else throw fail('arg: "domain-controller" (go on with this domain controller as it is) or "off"');
        break;
      case 'accept-live':
        if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over');
        if (arg === 'yes' && j.one_moment && (!j.shadow_live || j.shadow_live.accepted_at)) {
          j.one_moment.accepted_at = iso(Date.now()); j.one_moment.accepted_by = 'admin';
          this.jobLog(j, Date.now(), 'a person chose to cut over this machine although its final copy may not be of one point in time (' + j.one_moment.why + ')');
        } else if (arg === 'pause') {
          if (!pauseNeeds(j)) throw fail("nothing says that a pause of this machine's writes would end before its final copy does: there is nothing to confirm");
          j.one_moment.pause_at = iso(Date.now()); j.one_moment.pause_by = 'admin';
          this.jobLog(j, Date.now(), "a person chose to have this machine's writes paused for its final copy although no copy of it was through within the " + j.one_moment.pause_max + ' minutes after which its agent ends a pause');
        } else if (arg === 'yes') {
          if (!j.shadow_live) throw fail('the last copy of this machine read every volume from a shadow copy, or its writes are recorded: there is nothing to confirm');
          j.shadow_live.accepted_at = iso(Date.now()); j.shadow_live.accepted_by = 'admin';
          this.jobLog(j, Date.now(), 'a person chose to cut over this machine although its last copy read volumes while Windows was running, without a shadow copy');
        } else if (arg === 'no' || arg === 'off') {
          [j.shadow_live, j.one_moment].filter(Boolean).forEach(function (x) { ['accepted_at', 'accepted_by', 'pause_at', 'pause_by'].forEach(function (k) { delete x[k]; }); });
        } else throw fail('arg: "yes" (go on with the volumes read without a shadow copy) or "no"');
        break;
      case 'accept-address':
        if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over');
        if (arg === 'yes') {
          if (!((j.addr_ahead || {}).taken || []).length) throw fail('no other machine is known to have an IP address that the new VM is to get: there is nothing to accept');
          j.addr_ahead.accepted_at = iso(Date.now()); j.addr_ahead.accepted_by = 'admin';
        } else if (arg === 'no' || arg === 'off') { if (j.addr_ahead) { delete j.addr_ahead.accepted_at; delete j.addr_ahead.accepted_by; } }
        else throw fail('arg: "yes" (cut over although another machine has an IP address that the new VM is to get) or "no"');
        break;
      case 'accept-stay-behind':
        if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over');
        if (arg === 'yes') {
          var sb = this.stayHoldOf(j);
          if (!sb) throw fail('every disk this machine uses is copied: there is nothing to confirm');
          j.stay_behind = { disks: sb.disks.map(function (d) { return d.name; }), accepted_at: iso(Date.now()), accepted_by: 'admin' };
          this.jobLog(j, Date.now(), 'a person chose to leave behind ' + j.stay_behind.disks.join(', ') + ': the new VM starts without them');
        } else if (arg === 'no' || arg === 'off') delete j.stay_behind;
        else throw fail('arg: "yes" (the disks that cannot be copied stay behind on purpose) or "no"');
        break;
      case 'start-from-copy': {
        // As the manager (fromcopy.go): only when no final copy can be made, and on a person's word.
        const c = this.lastCopyOf(j), rcv = this.nodes[j.receiver], src = this.nodes[j.source_node], day = function (x) { return x.slice(0, 16).replace('T', ' ') + ' UTC'; };
        if (!j.passes.some(function (p) { return p.ok; })) throw fail('no copy of this machine has ended well yet: there is nothing on the new VM to start from');
        if (!c) throw fail('the source reports in, and its last copy ended well: cut over instead. The final copy brings over what was written there since ' + day(j.passes.filter(function (p) { return p.ok; }).pop().start));
        if (!rcv || !rcv.online) throw fail('the new VM is not reporting in. Start it from the hcimig boot image again (on this machine\'s page), and give this order when it reports: what was copied is kept on its disks');
        if (this.isDC(j) && !j.role_ack) throw fail('this machine is a domain controller, and its last copy is an old state of the directory');
        const when = c.data_to ? 'between ' + day(c.data_at) + ' and ' + day(c.data_to) : 'at ' + day(c.data_at);
        if (c.mixed && arg !== 'mixed') throw fail('a copy that began at ' + day(c.mixed) + ' broke off after it had changed some of the new VM\'s disks');
        if (arg !== 'yes' && arg !== 'mixed') throw fail('this needs your word ("yes"): the new VM is started as the source was ' + when + '. What was written there after that is lost');
        j.passes.push({ start: iso(Date.now()), seconds: 0, final: true, from_copy: true, ok: false, compared: 0, changed: 0, wire: 0, read_errors: 0, finalized: false });
        j.from_copy = Object.assign({ at: iso(Date.now()), by: 'admin' }, c, src && src.online ? {} : { gone: true });
        j.state = 'cutover'; j.adapting = true; j._copyAt = Date.now() + 6000; delete j.next_sync; delete j.cutover_plan;
        j.detail = 'starting from the last copy: the copied system is prepared for the new VM. Nothing is read from the source';
        this.jobLog(j, Date.now(), 'CUTOVER started without a final copy, as ordered: the new VM is started from the last copy that ended well, as the source was ' + when + '. What was written on the source after that is not on it');
        break;
      }
      case 'mark-checked': {
        const c = j.check || { state: 'pending', since: iso(Date.now()), rows: [] }; // one that an older version cut over has none
        if (j.state !== 'done') throw fail('only a machine that is cut over can be marked as checked; this one is ' + ({ synced: 'copied and waiting for its cutover', failed: 'stopped with an error' }[j.state] || j.state));
        if (c.state === 'checked') throw fail(c.person ? 'this machine is marked as checked already' : 'this machine is checked: there is nothing to mark');
        const note = String(arg || '').trim().replace(/\s+/g, ' ');
        if (Array.from(note).length > 500) throw fail('the note has ' + Array.from(note).length + ' characters: at most 500');
        const word = { by: 'admin', at: iso(Date.now()), was: c.state, rows: (c.rows || []).filter(function (r) { return r.state === 'look'; }).map(function (r) { return r.key; }) };
        if (note) word.note = note;
        if (c.why) word.why = c.why;
        j.check = Object.assign({}, c, { state: 'checked', at: iso(Date.now()), closed: true, person: word });
        delete j.check.why; delete j.check.waits;
        this.jobLog(j, Date.now(), 'admin looked at the new VM and says that it is in order' + (note ? ': ' + note : '') + (word.why ? '. Until then: ' + word.why : ''));
        break;
      }
      case 'accept-clock':
        if (!HC.core.clockAsk(j)) throw fail('this machine\'s first copy does not wait for a word on the clock of its host');
        var asked = this.orderCopy(j);
        j.host_clock = Object.assign({}, j.host_clock, { accepted_at: iso(Date.now()), accepted_by: 'admin' });
        this.jobLog(j, Date.now(), 'a person chose to copy although the clock of the VM\'s host ' + j.host_clock.host + ' differs from the reader\'s');
        this.changed();
        return asked;
      case 'source-take': {
        var se = j.source_elsewhere, sn = this.nodes[j.source_node];
        if (!se) throw fail('no machine asks from another network to go on as this migration\'s source any more');
        if (sn && sn.online) throw fail('the source reports in, so the machine at ' + se.from + ' is another one');
        this.jobLog(j, Date.now(), 'a person said that the machine at ' + se.ips.join(', ') + ' (reported through ' + se.from + ') is this migration\'s source: it is taken when it asks again, within about half a minute');
        delete j.source_elsewhere;
        if (sn) Object.assign(sn, { online: true, last_seen: iso(Date.now()), remote: se.from });
        break;
      }
      case 'claim-take':
        if (!j.claimed) throw fail('no second machine claims this new VM');
        if ((this.nodes[j.receiver] || {}).online) throw fail('the first new VM still reports in, so the machine at ' + j.claimed.from + ' is another one');
        // As the manager: bound with its next report, with what was copied.
        this.jobLog(j, Date.now(), 'a person said that the machine at ' + j.claimed.from + ' is this migration\'s new VM, restarted: it is taken with its next report');
        if (this.nodes[j.receiver]) Object.assign(this.nodes[j.receiver], { online: true, last_seen: iso(Date.now()), remote: j.claimed.from });
        delete j.claimed;
        break;
      case 'claim-keep':
        if (!j.claimed) throw fail('no second machine claims this new VM');
        if (!(this.nodes[j.receiver] || {}).online) throw fail('there is no running new VM to keep');
        this.jobLog(j, Date.now(), 'a person kept the new VM that reported first; ' + j.claimed.from + ' stays refused');
        delete j.claimed;
        break;
      case 'claim-recreate':
        if (!j.claimed) throw fail('no second machine claims this new VM');
        if (this.isManual(j)) throw fail('the new VM was made by hand: the manager cannot create it again');
        this.jobLog(j, Date.now(), 'a person asked for the new VM to be created again (new MAC addresses)');
        delete j.claimed;
        j.state = 'new'; j.passes = []; j.vm = null; delete j.made; j.detail = 'the new VM is created again';
        break;
      case 'old-off': {
        // As the manager (oldoff.go): the source of a machine that is cut over is shut down.
        const on = this.oldNow(j);
        if (j.state !== 'done') throw fail('the source can be shut down here once this machine is cut over: until then it is the one at work');
        if (!on) throw fail('hcimig no longer knows this source: shut it down on its own platform');
        if (on.state === 'off' || on.state === 'going') throw Object.assign(fail(on.state === 'off' ? 'the source is off already' : 'the source is being shut down already'), { nothing: true });
        if (on.cannot_shut) throw fail(on.cannot_shut);
        j.old_vm = Object.assign({}, j.old_vm, { order: { at: iso(Date.now()), by: 'admin' } }); delete j.old_vm.failed;
        this.jobLog(j, Date.now(), 'admin ordered the source to be shut down: the new VM has taken its place');
        j._oldAt = Date.now() + 4000;
        break;
      }
      case 'cut-power':
        // As the manager (offwait.go): the source was told to shut down and is still on.
        if (!j.source_shutting) throw fail('the source is not being shut down now: hcimig does not cut its power');
        if (!(this.nodes[j.source_node] || {}).online) throw fail('the source cannot be switched off from here: its reader is not reporting in. Switch it off on its own platform');
        j.source_shutting.cut_ordered = iso(Date.now()); delete j.source_shutting.cut_failed;
        this.jobLog(j, Date.now(), 'a person ordered the power of the source to be cut: it was told to shut down at ' + j.source_shutting.since.slice(11, 16) + ' UTC and is still on');
        j._offAt = Date.now() + 2000;
        break;
      case 'stop':
        if (j.state === 'failed' && (j.source_hold || j.hook_hold || j.start_refused)) {
          // As the manager: the cutover that waited is given up, and the
          // new VM is put back to wait for copies.
          delete j.source_hold; delete j.hook_hold; delete j.start_refused; delete j.vm_cards_off; delete j.failed_step;
          if (lp) lp.given_up = true;
          j.state = 'synced'; j.detail = 'the cutover that waited for a person was given up: the new VM was not started. The source was told to start again';
          this.jobLog(j, Date.now(), j.detail);
          break;
        }
        if (j.state === 'done' && j.scp && j.scp.state === 'failed' && j.scp.pending) {
          j.scp.pending = false; if (lp) lp.given_up = true;
          j.state = 'failed'; j.failed_step = 'scp.place'; j.detail = 'the cutover was given up by a person after its hand-over to SCP had failed: the new VM was not started. Nothing was done to the source';
          this.jobLog(j, Date.now(), j.detail);
          break;
        }
        if (j.state !== 'syncing' && j.state !== 'cutover') return this.takeBack(j, retried);
        if (j.adapting) throw fail('the copy cannot be stopped now: the copied system is being prepared to start on the new VM, and half of that would leave a system that does not start. It takes a few minutes; then the cutover goes on or can be given up');
        if (j.stopping) break;
        j.stopping = { at: iso(Date.now()), pass: j.passes.length };
        j.detail = 'stopping: waiting for the source to confirm';
        this.jobLog(j, Date.now(), 'stop asked by the operator: the source ends copy ' + j.passes.length + ' and releases what it holds, and the new VM ends it too');
        setTimeout(function () {
          if (!j.stopping) return;
          var pass = j.passes[j.passes.length - 1], p = j.progress || {};
          pass.seconds = (Date.now() - Date.parse(pass.start)) / 1000; pass.ok = false; pass.stopped = true; pass.error = 'stopped by the operator';
          pass.compared = p.total_done || 0; pass.changed = p.sent_bytes || 0; pass.wire = p.wire_bytes || 0;
          j.progress = null; delete j._speed; delete j.stopping; delete j.source_shutting; delete j._offAt;
          j.state = j.passes.some(function (x) { return x !== pass && x.ok && !x.final; }) ? 'synced' : 'ready';
          j.detail = pass.final ? 'the cutover was stopped before anything was switched: the source keeps running. What was copied is kept'
            : 'the copy was stopped by a person. What was copied is kept: the next copy reads what changed since the last good copy (everything, where the source keeps no record of its changes) and sends only what the new VM does not have';
          self.jobLog(j, Date.now(), 'copy stopped by the operator; the source confirmed and released the snapshot it held');
          self.changed();
        }, 1500);
        break;
      case 'tidy-source':
        // As the manager: the reader looks again; a snapshot that is gone ends the note.
        if (!j.source_left) throw fail('nothing of hcimig is known to be left on this source');
        this.jobLog(j, Date.now(), j.source_left.names + ' is no longer on the source VM (' + (arg === 'gone' ? 'on a person\'s word' : 'its reader found nothing of it any more, or removed it') + ')');
        delete j.source_left;
        break;
      case 'remove-half-made':
        // As the manager: deleted on the platform (or taken as gone on a person's word), then the VM can be made again.
        if (!j.half_made_vm || j.vm) throw fail('this machine has no half-made VM on record');
        if (arg && arg !== 'gone') throw fail('remove-half-made: no argument, or "gone" when it was deleted by hand');
        if (!arg && j._halfStuck) throw fail('the half-made VM was not deleted: cannot tell whether VM ' + j.half_made_vm + ' is still on HCI: listing the VMs of this HCI: timeout');
        this.jobLog(j, Date.now(), arg === 'gone' ? 'the half-made VM (id ' + j.half_made_vm + ') is no longer on HCI, on a person\'s word: nothing was deleted by hcimig. The new VM can be created again'
          : 'the half-made VM (id ' + j.half_made_vm + ', named "' + j.name + '") was deleted on HCI, with its empty disks. The new VM can be created again');
        delete j.half_made_vm; delete j._halfStuck;
        j.detail = String(j.detail || '').replace(/\. (HCI|SCP|the platform) may have kept a half-made VM.*$/, '');
        break;
      case 'provision':
        if (j.state !== 'new' && j.state !== 'failed') throw fail('job is ' + j.state);
        if (j.vm && !this.isManual(j)) throw fail('this machine has its new VM already (' + (j.vm.name || j.name) + ', id ' + j.vm.id + '). To have it report in again, start it from the boot image again. For another VM, remove the machine together with this one and set it up anew');
        if (j.half_made_vm && !j.vm) throw fail('the last try may have left a half-made VM (id ' + j.half_made_vm + ', named "' + j.name + '") on HCI: delete it first (Delete the half-made VM on the machine\'s page; action remove-half-made), then create the VM again');
        if (/wiki/.test(j.name) && !this.retried) { this.retried = true; throw fail('destination check failed: datastore datastore-a has 96 GB free but the disks need up to 120 GB'); }
        j.vm = { id: 'vm-' + (5000 + this.seq++), name: j.name, macs: this.isManual(j) ? [] : ['fe:fc:fe:aa:' + (this.seq % 89 + 10) + ':01'] }; j.made = this.madeWith(j, Date.now());
        j.state = 'provisioned';
        if (!this.isManual(j)) j.provisioned_at = iso(Date.now());
        if (this.isManual(j)) {
          j.detail = 'waiting for you to create the VM and start it from the hcimig boot image';
          this.jobLog(j, Date.now(), 'manual destination. Create a VM named "' + j.name + '" with ' + j.spec.cpus + ' CPU, ' + j.spec.memory_mb + ' MB memory; start it from hcimig-site.iso');
        } else {
          j.detail = 'waiting for the new VM to boot and report in';
          this.jobLog(j, Date.now(), 'VM "' + j.name + '" created on ' + j.destination + ' and started from the hcimig boot image');
          j._bootAt = Date.now() + 6000;
        }
        break;
      case 'bind':
        var r = this.nodes[arg];
        if (!r || r.kind !== 'receiver') throw fail('no such new VM');
        if (!HC.core.fits(j.spec, r)) throw fail('that VM\'s disks are too small or too few for this source');
        this.bind(j, r);
        break;
      case 'sync': case 'cutover':
        if (action === 'cutover' && this.cutoverHold(j)) throw fail(this.cutoverHold(j));
        var noCopies = action === 'sync' && arg !== 'now' && ['ready', 'synced', 'failed'].indexOf(j.state) >= 0 && this.noCopies(j, Date.now());
        if (noCopies) { this.waitTimes(j, noCopies, Date.now()); this.changed(); return { queued: true, queue_for: j.queue_for, queue_until: j.queue_until }; }
        if (action === 'cutover' && this.pairWaits(j)) return { cutover_waits: j.cutover_waits };
        if (action === 'cutover') this.startPass(j, true); else { this.changed(); return this.orderCopy(j); }
        break;
      case 'settings':
        // As the manager: only what is given, checked first, until the cutover starts.
        var ch; try { ch = typeof arg === 'object' && arg ? JSON.parse(JSON.stringify(arg)) : JSON.parse(arg); } catch (e) { ch = null; }
        if (!ch || typeof ch !== 'object' || !Object.keys(ch).length) throw fail('settings: give a JSON object with what changes, e.g. {"limit_mbps": 200, "path": "relay"}');
        if (j.state === 'cutover' || j.state === 'done' || j.then_cutover) throw fail('the cutover has started or is over: these settings cannot change any more');
        if ('path' in ch && ['auto', 'direct', 'relay'].indexOf(ch.path) < 0) throw fail('path: auto, direct or relay');
        if ('limit_mbps' in ch && !(ch.limit_mbps >= 0 && ch.limit_mbps <= 100000 && Math.floor(ch.limit_mbps) === ch.limit_mbps)) throw fail('limit_mbps: a whole number of Mbit/s, 0 for no limit');
        if ('keep_mac' in ch && !!ch.keep_mac !== !!j.keep_mac && j.vm && this.isManual(j)) throw fail('keep_mac: the new VM was made by hand with its cards: set their MAC addresses on the platform');
        if ('keep_uuid' in ch && !!ch.keep_uuid !== !!j.keep_uuid) {
          if (this.isManual(j)) throw fail('keep_uuid: hcimig gives a new VM the hardware id of its source only where it makes that VM itself, on Sangfor HCI or through SCP');
          if (j.vm && (this.dests[j.destination] || {}).driver === 'scp') throw fail('keep_uuid: the new VM exists already, and SCP gives a hardware id only to a VM that it is making. Remove this migration together with its new VM, then set the machine up again');
        }
        Object.keys(ch).forEach(function (k) {
          if (['times', 'first_copy_at', 'limit_mbps', 'path', 'freeze', 'start_destination', 'keep_agent', 'keep_mac', 'keep_uuid', 'virtio', 'cpus', 'memory_mb', 'nutanix_pd', 'pause_hold', 'stop_services', 'shadow_set', 'tpm', 'display', 'copy_priority', 'no_compress', 'pair_wait', 'start_by_hand', 'empty_disks'].indexOf(k) < 0) throw fail('settings: "' + k + '" cannot be changed here');
        });
        if ('start_destination' in ch) delete j.source_found_off; // a person chose
        if ('virtio' in ch) { j.params = j.params || {}; if (ch.virtio) delete j.params.virtio; else j.params.virtio = 'off'; delete ch.virtio; }
        // A Linux agent only: the pause kept until the source is off the network (job param).
        if ('pause_hold' in ch) {
          var hn = this.nodes[j.source_node];
          if (ch.pause_hold && (!hn || !hn.machine || hn.machine.platform !== 'linux' || hn.machine.boot_image)) throw fail('pause_hold: only for a Linux machine with the hcimig agent on its own system');
          j.params = Object.assign({}, j.params); j.params.pause_hold = ch.pause_hold ? 'on' : 'off'; delete ch.pause_hold;
        }
        // Asked for where nothing can be paused: not set (as the manager).
        if (ch.freeze && !canPauseSrc(this.nodes[j.source_node])) delete ch.freeze;
        // An agent on its own system: services stopped before the final copy;
        // a Windows agent only: the shadow copy set of all volumes (job params).
        if ('stop_services' in ch) {
          var wn = this.nodes[j.source_node], names = [], seen = {}, wm = (wn && wn.machine) || {};
          HC.core.svcNames(Array.isArray(ch.stop_services) ? ch.stop_services.join(',') : ch.stop_services, wn).forEach(function (n) {
            if (!HC.core.svcName(n, wn)) throw fail('stop_services: "' + n + '" is not a service\'s name: give ' + (wm.platform === 'linux' ? 'the name systemctl shows, such as postgresql@14-main' : 'the name "sc query" shows after SERVICE_NAME, such as MSSQLSERVER or MSSQL$PAYROLL'));
            if (!seen[n.toLowerCase()]) { seen[n.toLowerCase()] = 1; names.push(n); }
          });
          if (names.length > 20) throw fail('stop_services: at most 20 services');
          if (names.length && wm.platform === 'linux' && !wm.boot_image && (wn.knows || []).indexOf('services-back') < 0) throw fail('stop_services: the hcimig agent on this machine is older than this setting for Linux: update it first (hcimig updates an installed agent by itself)');
          if (names.length && ((wm.platform !== 'windows' && wm.platform !== 'linux') || wm.boot_image)) throw fail('stop_services: only for a machine with the hcimig agent on its own system (a VM read through its platform is shut down or disconnected before the final copy instead: source_after)');
          j.params = Object.assign({}, j.params); if (names.length) j.params.stop_services = names.join(','); else delete j.params.stop_services; delete ch.stop_services;
        }
        if ('shadow_set' in ch) { j.params = Object.assign({}, j.params); if (ch.shadow_set) delete j.params.shadow_set; else j.params.shadow_set = 'off'; delete ch.shadow_set; }
        if ('pair_wait' in ch) { this.pairSet(j, ch.pair_wait); delete ch.pair_wait; }
        if ('empty_disks' in ch) { this.setEmpty(j, ch.empty_disks); delete ch.empty_disks; }
        if ('start_by_hand' in ch) { j.params = Object.assign({}, j.params); if (ch.start_by_hand) delete j.params.start_by_hand; else j.params.start_by_hand = 'off'; delete ch.start_by_hand; }
        // How fast its copies go, and when (a limit and a priority are the older words for it), and
        // when its first copy starts.
        if ('copy_priority' in ch && ch.copy_priority !== 'low' && ch.copy_priority !== 'normal') throw fail('copy_priority: low or normal');
        if ('times' in ch && ('limit_mbps' in ch || 'copy_priority' in ch)) throw fail('times: it says the limit and the priority too, so give it without limit_mbps and copy_priority');
        if (ch.first_copy_at && j.passes.length) throw fail('first_copy_at: its first copy has begun already');
        if (Date.parse(ch.first_copy_at || '') > Date.now()) j.first_copy_at = ch.first_copy_at; else if ('first_copy_at' in ch) delete j.first_copy_at;
        this.giveTimes(j, ch);
        if (ch.first_copy_at && j.state === 'ready' && !j.queued_at && this.noCopies(j, Date.now())) this.waitTimes(j, this.noCopies(j, Date.now()), Date.now());
        ['times', 'first_copy_at', 'limit_mbps', 'copy_priority'].forEach(function (k) { delete ch[k]; });
        // A Nutanix VM only: tracking through a protection domain (job param).
        if ('nutanix_pd' in ch) {
          var sn = this.nodes[j.source_node];
          if (!sn || !sn.machine || sn.machine.platform !== 'nutanix') throw fail('nutanix_pd: only for a VM read from a Nutanix AHV cluster');
          if (['auto', 'existing', 'off'].indexOf(ch.nutanix_pd) < 0) throw fail('nutanix_pd: auto, existing or off');
          j.params = Object.assign({}, j.params); if (ch.nutanix_pd !== 'auto') j.params.nutanix_pd = ch.nutanix_pd; else delete j.params.nutanix_pd; delete ch.nutanix_pd;
        }
        // The new VM's TPM 2.0: until it is made (job param).
        if ('display' in ch) {
          if (['auto', 'cirrus', 'std', 'qxl', 'vmware'].indexOf(ch.display) < 0) throw fail('display: auto, cirrus, std, qxl or vmware');
          j.params = Object.assign({}, j.params); if (ch.display === 'auto') delete j.params.display; else j.params.display = ch.display;
          delete ch.display;
        }
        if ('tpm' in ch) {
          if (['source', 'on', 'off'].indexOf(ch.tpm) < 0) throw fail('tpm: source, on or off');
          if (ch.tpm !== ((j.params || {}).tpm || 'source')) {
            if (j.vm) throw fail('tpm: the new VM is already made: turn its TPM on or off on the platform (Sangfor HCI: Enable TPM 2.0, with the VM powered off), or make the new VM again (Change where it goes)');
            var tn = this.nodes[j.source_node], tt = ((tn && tn.machine) || {}).tpm;
            j.params = Object.assign({}, j.params); if (ch.tpm !== 'source') j.params.tpm = ch.tpm; else delete j.params.tpm;
            if (j.spec) { if (ch.tpm === 'on' || (ch.tpm === 'source' && (tt === '2.0' || tt === '1.2'))) j.spec.tpm = true; else delete j.spec.tpm; }
          }
          delete ch.tpm;
        }
        // The size: until the new VM is made.
        ['cpus', 'memory_mb'].forEach(function (k) {
          if (!(k in ch)) return;
          if (j.vm && ch[k] !== j.spec[k]) throw fail(k + ': the new VM is already made: change it on the platform after the cutover, or make the new VM again (Change where it goes)');
          j.spec[k] = k === 'memory_mb' ? Math.ceil(ch[k] / 512) * 512 : W.evenCpus(ch[k]); delete ch[k];
        });
        Object.assign(j, ch);
        this.jobLog(j, Date.now(), 'settings changed, from the next copy: ' + Object.keys(ch).map(function (k) { return k + ' ' + ch[k]; }).join('; '));
        break;
      case 'test-start':
        if (arg && arg !== 'isolated') throw fail('arg: empty, or "isolated" (the test VM\'s network cannot reach production: asked for a domain controller)');
        if (this.isDC(j) && arg !== 'isolated') throw fail('this machine is a domain controller: a test copy of it that reaches the other domain controllers, or their clients, damages the directory. hcimig starts the test VM without its network. Confirm that the test VM stays off every network that production can reach (test-start with arg isolated)');
        if (j.test) throw fail('this machine has a test VM already (' + j.test.vm.name + '): end that test first');
        if (j.state !== 'synced') throw fail('a test start needs a finished copy and no copy running (the job is ' + j.state + '): run a copy, then try again');
        if (!j.vm) throw fail('this machine has no new VM on a platform');
        j.test = { state: 'running', started: iso(Date.now()), running_at: iso(Date.now()), data_as_of: iso(Date.now() - 20 * 60000), vm: { id: 'demo-test', name: j.vm.name + '-test' } };
        this.jobLog(j, Date.now(), 'the test VM "' + j.test.vm.name + '" runs: it was started from its own disk with its network cards disconnected. The source was not touched and the migration goes on');
        break;
      case 'test-end':
        if (!j.test) throw fail('this machine has no test VM');
        this.jobLog(j, Date.now(), 'the test ended: the test VM "' + j.test.vm.name + '" was powered off and removed. The new VM and the source were not touched');
        delete j.test;
        break;
      case 'go-back':
        // As the manager (goback.go): the machine's name typed, the new VM
        // powered off first, then the source the way it was taken off.
        if (j.state !== 'done') throw fail('there is no finished cutover to go back from');
        if (!this.nodes[j.source_node]) throw fail('this machine\'s source was removed from hcimig: there is nothing it could bring back');
        if (String(arg || '').replace(/ domain-controller$/, '') !== j.name) throw fail('going back changes machines in use: type the machine\'s name (' + j.name + ') to confirm');
        var after = j.source_after || (j.shutdown_source ? 'shutdown' : 'keep'), manual = this.isManual(j);
        var bk = { at: iso(Date.now()), by: (this.session && this.session.name) || 'admin',
          vm: manual ? 'hcimig does not operate the destination ' + j.destination + ' and did not power the new VM off: whoever went back was told to shut it down first' : 'the new VM "' + ((j.vm && j.vm.name) || j.name) + '" was powered off through its platform (not deleted; its disks are as they were at that moment)',
          source: after === 'keep' ? 'Nothing was done to the source at the cutover: it is as it was. Check that its application answers and that nothing else took its IP address' : after === 'shutdown' ? 'The source VM is started again through its platform (the log says whether that worked)' : 'The source\'s network cards that were disconnected (1) are connected again through its platform (the log says whether that worked)',
          check: j.check ? j.check.state : undefined, why: j.check ? j.check.why : undefined };
        if (this.offByAgent(j)) {
          bk.by_hand = true;
          bk.source = after === 'shutdown' ? 'The source is still off: it was shut down from inside, and hcimig cannot start a machine that is off. Start it yourself'
            : 'The source is still off the network: its network cards were disabled from inside for the cutover. Enable them on its console (Windows: in Network Connections, ncpa.cpl, or with Enable-NetAdapter -Name *, which Windows 7 and Server 2008 R2 do not have; Linux with NetworkManager: nmcli networking on, a restart does not do it; another Linux: restart it)';
        }
        j.back = bk; delete j.check; delete j.tools; delete j.tools_seen; delete j.tools_since;
        j.state = 'failed'; j.failed_step = 'cutover.go-back';
        j.detail = 'went back after the cutover: ' + bk.vm + '. ' + bk.source + '. To cut over again later: start the new VM from the boot image again (on this page), then copy and cut over; the next copy compares everything and sends only what differs. Until then, what was written on the new VM since the cutover is on its disks only. The next copy overwrites it: save what is still needed of it first';
        if (j.passes && j.passes.length) j.passes[j.passes.length - 1].given_up = true;
        this.jobLog(j, Date.now(), 'going back was chosen by ' + bk.by + ': ' + j.detail);
        break;
      case 'reimage':
        if (!j.vm || j.state === 'syncing' || j.state === 'cutover' || j.state === 'done') throw fail('the new VM cannot be restarted now: this machine is ' + this.stateWords(j.state));
        if (j.claimed && !(this.nodes[j.receiver] || {}).online) delete j.claimed; // hcimig restarted it: it knows the VM by itself
        if (this.nodes[j.receiver]) this.nodes[j.receiver].version = W.VERSION;
        this.jobLog(j, Date.now(), 'the new VM "' + j.vm.name + '" was restarted from the current boot image; it reports in by itself');
        // As the manager: one that never reported in is waited for again.
        if (j.state === 'failed' && !j.receiver) { j.state = 'provisioned'; j.detail = 'waiting for the new VM to boot and report in'; delete j.failed_step; }
        if (j.state === 'provisioned') j.provisioned_at = iso(Date.now());
        j.reimaged = (j.reimaged || 0) + 1;
        if (j.back && j.failed_step === 'cutover.go-back') { j.back.reimaged = iso(Date.now()); if (this.nodes[j.receiver]) this.nodes[j.receiver].online = true; }
        break;
      case 'start-vm':
        if (j.state !== 'done' || !j.vm) throw fail('the new VM can be started here once the migration is finished');
        j._power = 'running'; this.jobLog(j, Date.now(), 'the new VM "' + j.vm.name + '" was started from the console');
        if (j.check && j.check.state === 'off') j.check = this.demoCheck(j, { check: 'pending' }, Date.now());
        break;
      case 'see-why': {
        const at = Date.now(), up = ((j.check || {}).rows || []).filter(function (r) { return r.key === 'up' && r.state === 'checked'; })[0];
        if (j.state !== 'done') throw fail('only a new VM that is cut over can be looked at; this machine is ' + this.stateWords(j.state));
        if (j.no_start && j.no_start.state !== 'over') throw fail('hcimig is looking at the new VM already');
        if (up) throw fail('the new VM\'s system is up: ' + up.text);
        j.no_start = { state: 'asks', at: iso(at), since: iso(at), started: (j.check || {}).since, detail: 'hcimig asks once more whether its system is up. Nothing was changed yet' };
        if (this.isManual(j)) Object.assign(j.no_start, { state: 'waits', hand: true, detail: 'hcimig does not operate this platform. Switch the new machine off, start it from its hcimig boot image and wait: hcimig reads its disks and says here what it found' });
        else j._whyAt = at + 1500;
        this.jobLog(j, at, 'a person has hcimig look why the new VM does not start: it is powered off, started from the boot image, which reads its disks and writes nothing to them, and gets its own disk back');
        break;
      }
      case 'see-why-end':
        if (!j.no_start || j.no_start.state === 'over') throw fail('hcimig is not looking at this machine\'s new VM');
        Object.assign(j.no_start, { state: 'back', end: 'ended', why: 'a person ended it', since: iso(Date.now()), detail: 'the new VM gets its own disk back and is started' });
        j._whyAt = Date.now() + 1500;
        break;
      case 'source-after':
        if (['', 'keep', 'disconnect', 'shutdown'].indexOf(arg || '') < 0) throw this.err(400, 'the source at cutover: keep, disconnect or shutdown');
        j.source_after = arg || ''; j.shutdown_source = arg === 'shutdown';
        j.wave_gave = (j.wave_gave || []).filter(function (x) { return x !== 'source_after'; }); // a person's choice for this machine
        if (!arg && j.wave && this.waves && this.waves[j.wave] && this.waveGive) this.waveGive(j, this.waves[j.wave]);
        break;
      case 'cutover-at':
        if (arg && arg !== 'off' && this.cutoverHold(j)) throw fail(this.cutoverHold(j));
        if (!arg || arg === 'off') { delete j.cutover_plan; delete j.plan_wait; delete j.plan_missed; } else { j.cutover_plan = arg; delete j.plan_wait; delete j.plan_missed; }
        break;
      case 'interval':
        j.interval_min = parseInt(arg, 10) || 0;
        if (j.daily && j.interval_min !== 1440) j.daily.off = true;
        if (j.interval_min > 0) this.nextCopy(j);
        break;
      case 'boot':
        if (!lp || !lp.final) throw fail('nothing was copied yet: the new VM has no system to start from. Run a copy, then cut over');
        if (j.source_hold && j.source_hold.later) throw fail('other IP settings were chosen for the new VM since its system was prepared. Cut over again: that sets them');
        if (j.source_hold && j.source_hold.why === 'address') {
          // As the manager (addrcheck.go): the cutover waits before the
          // switch because an address of the source answered.
          var hw = (j.source_hold.addrs || []).map(function (x) { return x.ip + ' answers from ' + x.mac + (x.source ? ' (the source itself)' : ' (another machine, not the source)'); }).join('; ');
          if (arg === 'cards-off' && j.source_hold.cards_off) j.vm_cards_off = { at: iso(Date.now()), runs: true };
          if (arg === 'look') {
            // In the demo the machine that answered is gone by now.
            this.jobLog(j, Date.now(), 'the new VM looked again on its network: nobody answers any more; the cutover that waited for this goes on');
          } else if (arg === 'cards-off') {
            if (!j.source_hold.cards_off) throw fail('hcimig cannot start a VM without its network on this destination: take the other machine off the network, then choose Look again and start');
            this.jobLog(j, Date.now(), 'a person started the new VM without its network, because ' + hw + ' on its network. Choose Connect the network when that machine is off the network');
          } else if (!arg) {
            this.jobLog(j, Date.now(), 'a person started the new VM although ' + hw + ' on its network');
          } else throw fail('start the new VM of a cutover that waits for its address: look, cards-off or nothing, not "' + arg + '"');
          delete j.source_hold;
          this.finishCutover(j);
          break;
        }
        if (j.source_hold && j.source_hold.why === 'adapt') {
          // As the manager (adaptcheck.go): on a person's word only.
          if (arg) throw fail('this cutover waits because the copied system may not start on the new VM: start the new VM anyway (no argument), or cut over again, not "' + arg + '"');
          this.jobLog(j, Date.now(), 'a person let the cutover go on although the copied system may not start on the new VM (' + (j.source_hold.reason || '') + ')');
          delete j.source_hold;
          this.finishCutover(j);
          break;
        }
        if (arg === 'cards-off' && j.source_hold) {
          // As the manager (srcgone.go): it runs without its network, and
          // the cutover goes on waiting for its source.
          if (!j.source_hold.cards_off) throw fail('hcimig cannot start this new VM without its network: start it when the source is off');
          j.vm_cards_off = { at: iso(Date.now()), cards: ['net0'], runs: true }; delete j.source_hold.cards_off;
          j.detail = 'the new VM runs without its network: the source is not confirmed off, and the two must not be on the network together. Check the source (shut it down yourself if it is still on), then connect the network';
          this.jobLog(j, Date.now(), 'a person started the new VM without its network (net0): its system comes up and reaches nobody. The network is connected when the source is off');
          this.changed();
          return;
        }
        if (arg === 'look' || arg === 'cards-off') throw fail('this cutover does not wait for an IP address of the source');
        if (j.source_hold) {
          this.jobLog(j, Date.now(), 'a person started the new VM although ' + (j.source_hold.why === 'services' ? 'the source had not confirmed that the services stopped on it for the final copy stay stopped (' + (j.source_hold.services || []).join(', ') + ')' : 'hcimig could not confirm that the source is off'));
          delete j.source_hold;
        }
        if (j.hook_hold) {
          this.jobLog(j, Date.now(), arg === 'without-hook' ? 'a person started the new VM although the cutover hook before the start had not agreed'
            : 'the cutover hook before the new VM is started (' + j.hook_hold.where + ', set for all machines) agreed: HTTP 200');
          delete j.hook_hold;
        }
        delete j.start_refused;
        if (!lp.finalized) this.jobLog(j, Date.now(), 'a person started the new VM although the copied system could not be prepared for the new VM (everything is copied; the adaptation failed). It may not find its disks or its network');
        this.finishCutover(j);
        break;
      case 'connect-cards':
        if (!j.vm_cards_off) throw fail('hcimig did not disconnect the network cards of this new VM');
        delete j.vm_cards_off;
        this.jobLog(j, Date.now(), 'the network cards of the new VM are connected (net0)');
        if (!j.source_hold) break;
        this.jobLog(j, Date.now(), 'a person had the new VM\'s network cards connected although hcimig could not confirm that the source is off');
        delete j.source_hold;
        this.finishCutover(j);
        break;
      case 'source-off':
        // As the manager: tell the source again, then start the new VM.
        if (!j.source_hold) throw fail('this machine does not wait for its source to go off');
        if (j.source_hold.why === 'adapt') throw fail('this cutover waits because the copied system may not start on the new VM, not for the source to go off. Start the new VM anyway, or cut over again');
        if (j.source_hold.why === 'address') throw fail('this cutover waits because an IP address of the source is in use on the new VM\'s network, not for the source to go off. Take the machine that answers off the network, then choose Look again and start');
        if (!j.source_hold.again) throw fail('the source cannot be told from here: it is not reporting in, or hcimig was removed from it. Shut it down or take it off the network yourself, then start the new VM');
        delete j.source_hold; delete j.vm_cards_off; this.jobLog(j, Date.now(), 'the source is off (its platform said so after 4s); the new VM was started then');
        this.finishCutover(j);
        break;
      case 'delete':
        if (j.state === 'syncing' || j.state === 'cutover') throw fail('a copy of this machine is running: stop it first, or wait until it ends');
        if (arg === 'with-vm') {
          // As the manager: only the VM hcimig made, never a finished one.
          if (j.state === 'done') throw fail('this migration is finished: its new VM is the machine in use now, and hcimig does not delete it. Remove the machine from the list without it');
          if (j.vm && (this.dests[j.destination] || {}).driver === 'manual') throw fail('hcimig does not operate this destination: remove the machine without its new VM, and delete the VM on the platform');
          if (j.vm) { (this.removedVMs || (this.removedVMs = [])).push(j.vm.name); if (j.receiver) delete this.nodes[j.receiver]; }
        } else if (arg) throw fail('delete: no argument, or "with-vm" to delete the new VM hcimig made as well');
        Object.keys(this.nodes).forEach(function (k) {
          var n = self.nodes[k];
          if (n.job_id !== j.id) return;
          n.job_id = '';
          if (n.reader_ended && n.machine && n.machine.boot_image) delete self.nodes[k]; // its VM was put back
        });
        delete this.jobs[id];
        break;
      default: throw fail('there is no call /api/jobs/' + id + '/' + action, 404);
    }
    if (j.state !== 'failed') delete j.failed_step;
    this.changed();
  };
  W.bind = function (j, r) {
    j.receiver = r.id; r.job_id = j.id; j.state = 'ready'; j.detail = '';
    this.jobLog(j, Date.now(), 'destination VM "' + r.name + '" (' + r.ips.join(', ') + ') is up and bound to this job');
  };
  // As the manager (stateWords).
  W.stateWords = function (s) {
    return { 'new': 'not set up yet: it has no new VM', provisioned: 'waiting for its new VM to report in', ready: 'ready for its first copy', syncing: 'copying', synced: 'copied and waiting for its cutover', cutover: 'in its cutover', done: 'cut over already', failed: 'stopped with an error' }[s] || s;
  };

  // away: why no copy of j can run now, and that it waits for that (as the manager's silentline.go).
  W.away = function (j) { return !(this.nodes[j.source_node] || {}).online ? 'the source is not reporting in' : !(this.nodes[j.receiver] || {}).online ? 'the new VM is not reporting in' : ''; };
  W.waitsBack = function (j, why) { ['queued_at', 'queued_behind', 'queue_for', 'queue_until'].forEach(function (k) { delete j[k]; }); j.source_wait = j.source_wait || iso(Date.now()); j.detail = 'waits: ' + why + '; this copy starts by itself when it is back'; };
  // orderCopy: the copy that a person asked for. While its machine is away it waits for it.
  W.orderCopy = function (j) {
    var why = ['ready', 'synced', 'failed'].indexOf(j.state) >= 0 && this.nodes[j.receiver] && !j.source_hold && !j.hook_hold && !j.start_refused ? this.away(j) : '';
    if (!why) return this.startPass(j, false);
    this.waitsBack(j, why);
    return { copy_waits: why };
  };
  W.startPass = function (j, final) {
    if (['ready', 'synced', 'failed'].indexOf(j.state) < 0) throw fail('no copy can start now: this machine is ' + this.stateWords(j.state));
    var src = this.nodes[j.source_node], rcv = this.nodes[j.receiver];
    if (!rcv && !j.vm) throw fail('this machine has no new VM yet');
    if (!rcv || !rcv.online) throw fail('the new VM is not reporting in: check that it is on and was started from the hcimig boot image');
    if (!src || !src.online) throw fail('the source is not reporting in: check that it is on and that hcimig runs on it');
    var total = src.machine.disks.reduce(function (a, d) { return a + d.size; }, 0);
    var first = !j.passes.some(function (p) { return p.ok && !p.final; });
    j.state = final ? 'cutover' : 'syncing'; j.detail = final ? 'the final copy is running' : '';
    delete j.queued_at; delete j.queued_behind; delete j.queue_for; delete j.queue_until; delete j.first_copy_at; delete j.source_wait;
    j.passes.push({ start: iso(Date.now()), seconds: 0, final: final, ok: false, compared: 0, changed: 0, wire: 0, read_errors: 0, finalized: false });
    if (j.rehash_next) { j.passes[j.passes.length - 1].rehash = true; first = true; } // both sides read in full
    j.progress = { disk: 0, disks: src.machine.disks.length, disk_size: src.machine.disks[0].size, scanned: 0, sent_bytes: 0, wire_bytes: 0, total_size: total, total_done: 0, phase: 'hashing', read_errors: 0 };
    j._speed = total / (first ? 240 : 25); // demo: a first copy takes about four minutes
    delete j.source_power_cut; delete j._offFirst;
    if (final && (j.source_after || (j.shutdown_source ? 'shutdown' : 'keep')) === 'shutdown' && ['vmware', 'hyperv', 'nutanix', 'scp'].indexOf(src.machine.platform) >= 0) {
      // As the manager (offwait.go): the copy begins when the source is off. One that installs updates takes longer.
      j.detail = 'shutting the source down, then the final copy';
      j.source_shutting = { since: iso(Date.now()), heard: iso(Date.now()), then: 'final-copy' };
      if (src.machine.restart_wait_since) j.source_shutting.works = true;
      j._offAt = Date.now() + (src.machine.restart_wait_since ? 60000 : 4000);
      this.jobLog(j, Date.now(), 'CUTOVER started: the source is shut down first (as chosen), then the final copy reads its disks');
    } else if (final) this.jobLog(j, Date.now(), 'CUTOVER started: the final copy' + (j.freeze ? ', with the source\'s writes paused for it' : ', while the source writes on'));
  };
  // The source is off: how, and the final copy that waited for it begins.
  W.sourceWentOff = function (j, now) {
    var s = j.source_shutting, after = Math.round((now - Date.parse(s.since)) / 1000);
    if (s.cut_ordered) {
      j.source_power_cut = { why: 'ordered', after_s: after };
      this.jobLog(j, now, 'the source is off: its power was cut ' + (after < 60 ? 'within a minute' : 'after ' + Math.round(after / 60) + ' min') + ', as a person ordered');
    }
    delete j.source_shutting; delete j._offAt; j._offFirst = iso(now).slice(11, 16) + ' UTC';
    j.detail = 'the final copy is running';
  };
  // lastCopyOf: as the manager (fromcopy.go), what a machine can be started from whose source is
  // silent or cannot be read any more; undefined: a final copy can be made, as far as is known.
  W.lastCopyOf = function (j) {
    var ps = j.passes || [], i = ps.length - 1, broke = null, src = this.nodes[j.source_node];
    if (j.state !== 'synced' && j.state !== 'failed' || j.source_hold || j.hook_hold) return undefined;
    while (i >= 0 && (!ps[i].ok || ps[i].from_copy)) { if (!ps[i].from_copy && (ps[i].compared || ps[i].changed)) broke = ps[i]; i--; }
    if (i < 0 || ps[i].final && ps[i].finalized && !ps[i].given_up) return undefined;
    if (!src || !src.online) { if (src && Date.now() - Date.parse(src.last_seen) < 600000) return undefined; }
    else if (j.state !== 'failed' || j.retry_at || ps[ps.length - 1].ok) return undefined;
    var c = { data_at: ps[i].start };
    if (src && src.agent_files && (src.machine || {}).platform === 'linux') c.data_to = iso(Date.parse(ps[i].start) + ps[i].seconds * 1000);
    if (broke) c.mixed = broke.start;
    return c;
  };
  // As the manager (foundoff.go): a machine read through its platform that is switched off, where its power is known;
  // and what goes with that for its migration: the new VM is left off too, until the source is seen running.
  W.nodeOff = function (n) { return this.old || !n || !n.power || !n.machine || n.machine.boot_image || n.machine.platform === 'image' || HC.core.hasAgent(n) ? undefined : n.power === 'off'; };
  W.srcOff = function (j) { return j.state === 'done' ? undefined : this.nodeOff(this.nodes[j.source_node]); };
  W.offToo = function (j, ask) {
    if (!ask || !j.start_destination || this.isManual(j) || !this.nodeOff(this.nodes[j.source_node])) return false;
    j.start_destination = false; j.source_found_off = { at: iso(Date.now()) };
    this.jobLog(j, Date.now(), 'the source is switched off, so the new VM is left off too at the end of the cutover. It is started after all when the source is seen running before that, or when you choose the start in this machine\'s settings');
    return true;
  };
  // oldNow: as the manager (oldback.go), the source of a machine that is cut over, as it is now.
  W.oldNow = function (j) {
    var src = this.nodes[j.source_node], v = j.old_vm || {}, u = j.source_unsure || {}, by = j.source_by_cutover || j.source_after || (j.shutdown_source ? 'shutdown' : 'keep');
    if (j.state !== 'done' || (j.scp || {}).state === 'failed' && j.scp.pending || !src || src.job_id !== j.id || this.old || (j.origin || {}).gone) return undefined;
    if (v.order) return { state: 'going' };
    if (v.shut_at || v.seen_off || u.off) return { state: 'off', since: v.shut_at || v.seen_off || u.off };
    var lp = (j.passes || [])[(j.passes || []).length - 1];
    if (!u.found && (by === 'shutdown' || by === 'off' || by === 'was-off')) return { state: 'off', since: lp ? iso(Date.parse(lp.start) + (lp.seconds || 0) * 1000) : iso(Date.now()) };
    var o = { state: !u.found && (by === 'disconnect' || by === 'net-off') ? 'net-off' : 'on' }, no = this.oldRefused(j, src);
    if (no) o.cannot_shut = no; else o.can_shut = true;
    return o;
  };
  W.oldRefused = function (j, src) {
    if (src.vm_ref && src.connection) { var c = this.conns[src.connection]; return c ? '' : 'the connection that this source was read through was removed from hcimig: shut it down on its own platform'; }
    if (((src.removal || {}).state || '').indexOf('remov') === 0) return 'hcimig was removed from the source at the cutover: shut it down on the machine itself, or on its platform';
    return src.online ? '' : 'the hcimig on the source does not report (last heard ' + iso(Date.parse(src.last_seen)).slice(0, 16).replace('T', ' ') + ' UTC): shut it down on the machine itself, or on its platform';
  };
  // cameBack: the source of a finished machine runs again, as the manager finds it in its platform's list.
  W.cameBack = function (j, at) {
    var c = j.check || (j.check = { state: 'checked', since: iso(at), rows: [] }), day = iso(at).slice(0, 16).replace('T', ' ') + ' UTC';
    var why = 'the source is on again: its platform showed it running at ' + day + '. What is written on it is not on the new VM: shut it down, or go back to it';
    j.source_unsure = { found: 'on-again', at: iso(at), text: why };
    c.rows = (c.rows || []).filter(function (r) { return r.key !== 'source-off'; }).concat([{ key: 'source-off', state: 'look', text: why, at: iso(at) }]);
    c.state = 'look'; c.why = why; delete c.closed; delete c.person;
    this.jobLog(j, at, why);
  };
  W.finishCutover = function (j) {
    j.interval_min = 0;
    var src = this.nodes[j.source_node], self = this;
    if (j.from_copy && j.from_copy.gone) {
      this.jobLog(j, Date.now(), 'nothing is ordered from the source: it does not report any more. Keep the old machine off the network: it and the new VM are the same machine');
      if (this.nodes[j.receiver]) { this.nodes[j.receiver].online = false; this.nodes[j.receiver].last_seen = iso(Date.now()); }
      j.state = 'done'; j.detail = 'the new VM boots from its own disk'; j.nic_after = 'virtio'; j.nic_why = 'driver';
      this.jobLog(j, Date.now(), 'CUTOVER complete: VM "' + j.name + '" now boots from disk 1 (started: ' + j.start_destination + ')');
      return;
    }
    if (src && src.agent_files) {
      var af = src.agent_files, all = [af.program, af.spool].concat(af.dirs);
      j.guest_cleanup = j.keep_agent ? { state: 'kept' } : { state: 'removed', removed: all };
      if (!j.keep_agent) {
        src.removal = { state: 'removing', job: j.id, at: iso(Date.now()), command: src.uninstall_command };
        this.jobLog(j, Date.now(), 'the hcimig agent on ' + src.name + ' told to remove itself');
        setTimeout(function () {
          src.removal = { state: 'removed', job: j.id, at: iso(Date.now()), command: src.uninstall_command, result: { state: 'removed', removed: all, program: af.os === 'windows' ? 'after-exit' : 'removed', shutdown: j.shutdown_source ? 'requested' : '' } };
          self.jobLog(j, Date.now(), 'hcimig removed from ' + src.name);
          self.changed();
        }, 2000);
      }
    }
    if (j._offFirst) this.jobLog(j, Date.now(), 'the source is off: it ' + (j.source_power_cut ? 'was told to shut down before the final copy, as chosen, and at ' + j._offFirst + ' its power was cut, as a person ordered' : 'was shut down before the final copy at ' + j._offFirst + ', as chosen'));
    else if (j.shutdown_source) this.jobLog(j, Date.now(), 'source told to shut down');
    else if (j.source_after === 'disconnect') this.jobLog(j, Date.now(), 'source told to disconnect its network cards');
    else this.jobLog(j, Date.now(), 'nothing is done to the source (as chosen, or nothing was chosen): it stays as it is, and a source that runs stays on the network');
    if (this.nodes[j.receiver]) { this.nodes[j.receiver].online = false; this.nodes[j.receiver].last_seen = iso(Date.now()); }
    if (this.nodeOff(src)) j.source_by_cutover = 'was-off';
    if (j.source_found_off && !this.old) j.check = this.demoCheck(j, { check: 'off' }, Date.now());
    if (this.isManual(j)) {
      j.state = 'done'; j.detail = 'The new VM "' + j.name + '" switches itself off. Set it to boot from disk 1, or take the boot image out of its CD drive, then start it.';
      this.jobLog(j, Date.now(), 'CUTOVER complete. ' + j.detail);
    } else {
      if (j.keep_uuid && this.offAtCut(j)) j.vm.given_uuid = (src.machine.hardware_id || {}).uuid; else if (j.keep_uuid) j.uuid_left = 'source-runs';
      j.state = 'done'; j.detail = 'the new VM boots from its own disk'; j.nic_after = 'virtio'; j.nic_why = 'driver';
      this.jobLog(j, Date.now(), 'CUTOVER complete: VM "' + j.name + '" now boots from disk 1 (started: ' + j.start_destination + ')');
    }
  };
  // disksNow: which disks a copy is at, as its sender says it: one after another from
  // VMware and Nutanix, else as many as four at once, each as fast as the others.
  W.disksNow = function (p, m) {
    var most = m.platform === 'vmware' || m.platform === 'nutanix' ? 1 : 4, run = [], next = 0, rest = p.total_done, least;
    p.disks_done = 0;
    for (;;) {
      while (run.length < most && next < m.disks.length) run.push(m.disks[next++].size);
      least = Math.min.apply(null, run);
      if (!run.length || rest < least * run.length) break;
      rest -= least * run.length;
      run = run.map(function (x) { return x - least; }).filter(function (x) { return x > 0; });
      p.disks_done = next - run.length;
    }
    p.at_once = Math.max(1, run.length);
  };
  // leftS: the seconds of a copy still to come, rounded as the manager does.
  W.leftS = function (p, perSec) {
    var s = perSec > 0 ? (p.total_size - p.total_done) / perSec : 0, step = s >= 7200 ? 900 : s >= 600 ? 300 : 60;
    return Math.ceil(s / step) * step || undefined;
  };
  W.tick = function () {
    // An idle collector on an older build is updated by the manager itself.
    var me = this;
    if (this.options.collector_auto_update) Object.keys(this.conns).forEach(function (k) {
      var c = me.conns[k], col = c.collector, n = col && me.collectorNodeOf(col.name);
      if (c.kind === 'vsphere' && col && col.state === 'ready' && !col._upd && c.unlocked && n && n.online && n.version < W.VERSION && !me.collectorBusy(col)) me.updateCollector(c, true);
    });
    var self = this, now = Date.now(), dirty = false;
    this.timesTick(now);
    Object.keys(this.jobs).forEach(function (k) {
      var j = self.jobs[k];
      // Save and start: the manager creates the VM, then starts the first copy.
      if (j.state === 'new' && j.auto_start && j._autoAt && now >= j._autoAt) {
        delete j._autoAt;
        try { self.action(j.id, 'provision'); } catch (e) { j.state = 'failed'; j.detail = 'the new VM could not be created: ' + e.message.replace(/^destination check failed: /, ''); }
        dirty = true;
      }
      if (j.state === 'provisioned' && j._bootAt && now >= j._bootAt) {
        delete j._bootAt;
        var r = self.receiver('hcimig-' + j.id.slice(-4), j.spec.disk_mb.map(function (mb) { return Math.ceil(mb / 1024) + 1; }));
        self.bind(j, r); dirty = true;
        if (j.auto_start && !j.passes.length && !(self.nodes[j.source_node] || {}).online) { // as waitsOn (silentline.go)
          self.waitsBack(j, 'the source is not reporting in');
        } else if (j.auto_start && !j.passes.length) { try { self.action(j.id, 'sync'); } catch (e) { j.detail = 'the first copy could not be started by itself: ' + e.message; } }
      }
      if (j.source_wait && !j.paused && !self.away(j) && ['ready', 'synced', 'failed'].indexOf(j.state) >= 0) {
        var none = self.noCopies(j, now); delete j.source_wait; dirty = true;
        if (none) self.waitTimes(j, none, now); else self.startPass(j, false);
      }
      if (j._copyAt && now >= j._copyAt) {
        var fp = j.passes[j.passes.length - 1];
        delete j._copyAt; delete j.adapting; dirty = true;
        fp.seconds = (now - Date.parse(fp.start)) / 1000; fp.ok = fp.finalized = true;
        self.jobLog(j, now, 'finalize: guest adapted for HCI (initramfs rebuilt, fstab uses UUID=)');
        self.finishCutover(j);
      }
      if (j._whyAt && now >= j._whyAt) { self.whyStep(j, now); dirty = true; }
      if (j._oldAt && now >= j._oldAt) {
        delete j._oldAt; dirty = true;
        var by = ((j.old_vm || {}).order || {}).by;
        j.old_vm = { shut_at: iso(now), shut_by: by };
        self.jobLog(j, now, 'the source is off: it was shut down, as ' + by + ' ordered');
        if ((j.source_unsure || {}).found) {
          j.source_unsure.off = iso(now);
          var said = 'the source is off: known since ' + iso(now).slice(0, 16).replace('T', ' ') + ' UTC, and had been on again after the cutover', look = null;
          (j.check.rows || []).forEach(function (r) { if (r.key === 'source-off') { r.state = 'done'; r.text = said; r.at = iso(now); } else if (r.state === 'look') look = r; });
          j.check.state = look ? 'look' : 'checked'; if (look) j.check.why = look.text; else delete j.check.why;
        }
      }
      if (j.source_shutting && !j.stopping && j._offAt) {
        if (now < j._offAt) { j.source_shutting.heard = iso(now); dirty = true; return; }
        self.sourceWentOff(j, now);
      }
      if ((j.state === 'syncing' || j.state === 'cutover') && j.progress && !j.stopping) {
        var p = j.progress, sent = j.passes.length > 1 ? 0.01 : 0.38, sp = Math.min(j._speed || p.total_size / 400, self.most(j) / sent / 0.4);
        // The cutover's last data is in: the guest adaptation runs a few
        // seconds and cannot be stopped.
        if (j.state === 'cutover' && p.total_done >= p.total_size) {
          if (!j._finAt) { j._finAt = now + 5000; p.phase = 'finalizing'; j.adapting = true; dirty = true; return; }
          if (now < j._finAt) return;
          delete j._finAt; delete j.adapting;
        }
        p.phase = 'syncing';
        p.total_done = Math.min(p.total_size, p.total_done + Math.round(sp * (0.7 + Math.random() * 0.6)));
        p.scanned = p.total_done; p.sent_bytes = Math.round(p.total_done * sent); p.wire_bytes = Math.round(p.sent_bytes * 0.4);
        self.disksNow(p, self.nodes[j.source_node].machine);
        j.left_s = self.leftS(p, sp);
        if (p.total_done >= p.total_size) {
          var pass = j.passes[j.passes.length - 1];
          pass.seconds = (now - Date.parse(pass.start)) / 1000; pass.ok = true; pass.compared = p.total_size; pass.changed = p.sent_bytes; pass.wire = p.wire_bytes;
          if (pass.rehash) { delete j.rehash_next; pass.changed = Math.round(p.total_size / 4096) * 3; pass.wire = Math.round(pass.changed / 3); }
          j.progress = null; delete j._speed;
          self.jobLog(j, now, 'copy done in ' + Math.round(pass.seconds) + 's: ' + HC.core.size(pass.compared) + ' compared, ' + HC.core.size(pass.changed) + ' changed (' + HC.core.size(pass.wire) + ' on the wire)');
          if (pass.final) { pass.finalized = true; self.jobLog(j, now, 'finalize: guest adapted for HCI (initramfs rebuilt, fstab uses UUID=)'); self.finishCutover(j); }
          else { j.state = 'synced'; j.detail = ''; if (j.interval_min > 0) self.nextCopy(j); }
        }
        dirty = true;
      }
    });
    if (dirty) this.changed();
  };

  function create(opts) {
    var w = new World(opts || {});
    var timer = null;
    return {
      world: w,
      api: function (path, o) {
        return new Promise(function (res, rej) {
          // The list calls answer as fast as the manager's (a few ms there).
          setTimeout(function () { try { res(w.handle(path, o || {})); } catch (e) { rej(e); } }, /\/cutover-check$/.test(path) ? 0 : /^\/api\/state(\?|$)/.test(path) ? 60 : /^\/api\/(machines|summary|jobs\/[^/]+$|jobs\/batch\/|connections\/[^/]+\/(tree|vms\?.*page_size|scp)|mappings|waves|app-groups|archive|audit|me$|accounts|capabilities|connections$|manager\/network|options)/.test(path) && (o || {}).method !== 'POST' || /^\/api\/mappings\/resolve/.test(path) ? 20 : 450);
        });
      },
      subscribe: function (f) {
        w.listeners.push(f);
        if (!timer && typeof setInterval === 'function') timer = setInterval(function () { w.tick(); }, 1000);
      },
      stop: function () { if (timer) clearInterval(timer); timer = null; w.listeners = []; }
    };
  }
  HC.demo = { create: create, World: World };
})(typeof window !== 'undefined' ? window : globalThis);
