#!/usr/bin/env python3
"""Network files of Linux systems made at random, and what must be in them after
their cards got another address on the new VM (scripts/test-finalize-newaddr-made.sh).

  newaddr-made.py make DIR COUNT SEED   systems DIR/00000 and so on: root/ with the
                                        files, job.json, and card_addrs, the option
  newaddr-made.py check DIR             after/ and log of each: what finalize.sh made
                                        of root/ and said; twice: of a second run

A second opinion on the block "linuxaddrs" of finalize.sh. The files are read here by
code of its own, and what they must say is worked out from the rules (want_card, want)
and not from the files. One or two cards, one to four addresses on each, the default
gateway with any of them or with none, routes through several routers, DNS servers; the
source told by an agent, by an older one (no gateway), or read from outside.
"""
import ipaddress
import json
import os
import random
import re
import sys

import yaml

NETS = {'A': '203.0.113.0/24', 'B': '192.0.2.0/24', 'C': '10.20.0.0/16', 'D': '198.51.100.0/25', 'E': '10.99.0.0/24',
        'F': '10.77.0.0/24', 'G': '100.64.5.0/26', 'H': '172.31.255.0/24'}
FORMS = ['interfaces', 'ifcfg', 'suse', 'netplan', 'nm', 'networkd']
RH, SUSE, NM = 'etc/sysconfig/network-scripts/', 'etc/sysconfig/network/', 'etc/NetworkManager/system-connections/'
ANY = ('default', '0.0.0.0/0')


def net(k):
    return ipaddress.ip_network(NETS[k])


def inside(address, network):
    return ipaddress.ip_address(address) in network


def length(mask):
    return ipaddress.ip_network('0.0.0.0/' + mask).prefixlen


def lengths(card):
    return ['%s/%d' % (a, net(k).prefixlen) for a, k in card['addrs']]


# ---- the systems

def host(r, k, used):
    """A free address in the network k."""
    while True:
        a = str(net(k)[r.choice([5, 9, 10, 11, 12, 20, 33, 47])])
        if a not in used:
            used.add(a)
            return a


def router(r, k):
    return str(net(k)[r.choice([1, 2, 60 if k == 'G' else 120])])


def make_card(r, firsts, others, news, used):
    """A card as the source has it, and what was chosen for it (new, newnet, newgw, newdns)."""
    c = {'set': True}
    first = r.choice(firsts)
    c['addrs'] = [(host(r, first, used), first)]
    for _ in range(r.choice([0, 1, 1, 2, 2, 3])):
        k = r.choice(first + others)
        c['addrs'].append((host(r, k, used), k))
    nets = [k for _, k in c['addrs']]
    # gwat: with which address the default gateway stands.
    c['gwat'] = r.choice([0, 0, 0, 0, r.randrange(len(nets)), None])
    c['gw'] = None if c['gwat'] is None else router(r, nets[c['gwat']])
    c['routes'] = []
    for to in r.sample(['172.16.0.0/12', '10.88.0.0/16', '192.168.7.0/24'], r.choice([0, 0, 1, 2])):
        via = c['gw'] if c['gw'] and r.random() < .3 else router(r, r.choice(nets + ['H']))
        if via not in used:
            c['routes'].append((to, via))
    # Another address, or one of its own further ones.
    if len(nets) > 1 and r.random() < .45:
        c['new'], k = r.choice(c['addrs'][1:])
    else:
        k = r.choice(news + first)
        c['new'] = host(r, k, used)
    c['newnet'] = NETS[k]
    c['newgw'] = r.choice([str(net(k)[1]), str(net(k)[1]), str(net(k)[3]), ''])
    c['tenant'] = r.random() < .3
    c['dns'] = r.choice([None, None, ['192.0.2.53'], ['192.0.2.53', '203.0.113.53']])
    c['newdns'] = r.choice([None, ['198.51.100.53'], ['198.51.100.53', '198.51.100.54']])
    return c


def make_system(r, form):
    used = set()
    s = {'form': form, 'source': r.choice(['agent', 'agent', 'older agent', 'outside']), 'style': r.randrange(1000),
         'cards': [make_card(r, 'AABC', 'ABCD', 'DDAB', used)]}
    if r.random() < .6:
        a, b = s['cards'][0], make_card(r, 'EF', 'EF', 'GGEF', used)
        if a['gw'] and b['gw']:  # one default gateway
            x = r.choice([a, b])
            x['routes'] = [q for q in x['routes'] if q[1] != x['gw']]
            x['gw'] = x['gwat'] = None
        b['routes'] = [('10.%d.0.0/16' % (150 + i), via) for i, (_, via) in enumerate(b['routes'])]
        a['set'], b['set'] = r.choice([(True, True), (True, True), (True, False), (False, True)])
        s['cards'] = r.choice([[a, b], [b, a]])
    for i, c in enumerate(s['cards']):
        c['dev'] = ('eth%d' % i) if form in FORMS[:3] else ['ens160', 'ens192'][i]
    return s


# ---- their files

def write_interfaces(c, r, no, f):
    dev, cidr = c['dev'], r.random() < .5

    def address(a, k):
        return ['\taddress %s/%d' % (a, net(k).prefixlen)] if cidr else ['\taddress ' + a, '\tnetmask %s' % net(k).netmask]
    t = ['', 'auto ' + dev, 'iface %s inet static' % dev] + address(*c['addrs'][0])
    if not no:
        t = ['auto lo', 'iface lo inet loopback'] + t
    ups, rest = [], []
    if c['gwat'] == 0:
        t.append('\tgateway ' + c['gw'])
    for i, (a, k) in enumerate(c['addrs'][1:], 1):
        how = r.choice(['alias', 'stanza', 'command'] if cidr else ['alias', 'command'])
        if how == 'command':
            ups.append('\tup ip addr add %s/%d dev %s' % (a, net(k).prefixlen, dev))
            if r.random() < .5:
                ups.append('\tdown ip addr del %s/%d dev %s' % (a, net(k).prefixlen, dev))
            if c['gwat'] == i:
                ups.append('\tup ip route add default via %s dev %s' % (c['gw'], dev))
            continue
        name = '%s:%d' % (dev, i) if how == 'alias' else dev
        rest += [''] + (['auto ' + name] if how == 'alias' else []) + ['iface %s inet static' % name] + address(a, k)
        if c['gwat'] == i:
            rest.append('\tgateway ' + c['gw'])
    for to, via in c['routes']:
        n = ipaddress.ip_network(to)
        ups.append(r.choice(['\tup ip route add %s via %s dev %s' % (to, via, dev), '\tpost-up ip route add %s via %s' % (to, via),
                             '\tup route add -net %s netmask %s gw %s' % (n.network_address, n.netmask, via)]))
    if c['dns']:
        t.append('\tdns-nameservers ' + ' '.join(c['dns']))
    f['etc/network/interfaces'] = f.get('etc/network/interfaces', []) + t + ups + rest


def write_ifcfg(c, r, no, f):
    dev, prefix, alias = c['dev'], r.random() < .5, r.random() < .5

    def address(a, k, n=''):
        return ['IPADDR%s=%s' % (n, a), 'PREFIX%s=%d' % (n, net(k).prefixlen) if prefix else 'NETMASK%s=%s' % (n, net(k).netmask)]
    t = ['DEVICE=' + dev, 'BOOTPROTO=none', 'ONBOOT=yes'] + address(*c['addrs'][0])
    whole = f.setdefault('etc/sysconfig/network', ['NETWORKING=yes'])
    for i, (a, k) in enumerate(c['addrs'][1:], 1):
        if alias:
            f['%sifcfg-%s:%d' % (RH, dev, i)] = ['DEVICE=%s:%d' % (dev, i), 'ONPARENT=yes'] + address(a, k)
        else:
            t += address(a, k, str(i))
    if c['gw']:
        (t if r.random() < .6 else whole).append('GATEWAY=' + c['gw'])
    f[RH + 'ifcfg-' + dev] = t + ['DNS%d=%s' % (i + 1, x) for i, x in enumerate(c['dns'] or [])]
    if not c['routes']:
        return
    if r.random() < .5:
        f[RH + 'route-' + dev] = ['%s via %s dev %s' % (to, via, dev) for to, via in c['routes']]
        return
    f[RH + 'route-' + dev] = []
    for i, (to, via) in enumerate(c['routes']):
        n = ipaddress.ip_network(to)
        f[RH + 'route-' + dev] += ['ADDRESS%d=%s' % (i, n.network_address), 'NETMASK%d=%s' % (i, n.netmask), 'GATEWAY%d=%s' % (i, via)]


def write_suse(c, r, no, f):
    t = ["BOOTPROTO='static'", "STARTMODE='auto'"]
    for i, a in enumerate(lengths(c)):
        t += ["IPADDR%s='%s'" % ('_%d' % i if i else '', a)] + (["LABEL_%d='%d'" % (i, i)] if i else [])
    f[SUSE + 'ifcfg-' + c['dev']] = t
    routes = ['default %s - -' % c['gw']] if c['gw'] else []
    f[SUSE + 'routes'] = f.get(SUSE + 'routes', []) + routes + ['%s %s - %s' % (to, via, c['dev']) for to, via in c['routes']]
    if not no:
        f[SUSE + 'config'] = ['NETCONFIG_DNS_STATIC_SERVERS="%s"' % ' '.join(c['dns'] or [])]


def write_netplan(c, r, no, f):
    t = [] if no else ['network:', '  version: 2', '  ethernets:']
    t.append('    %s:' % c['dev'])
    if r.random() < .5:
        t.append('      addresses: [%s]' % ', '.join(lengths(c)))
    else:
        t += ['      addresses:'] + ['        - ' + a for a in lengths(c)]
    routes = list(c['routes'])
    if c['gw'] and r.random() < .5:
        t.append('      gateway4: ' + c['gw'])
    elif c['gw']:
        routes.insert(0, (r.choice(ANY), c['gw']))
    if routes and r.random() < .7:
        t.append('      routes:')
        for to, via in routes:
            t += ['        - to: ' + to, '          via: ' + via]
    elif routes:
        t.append('      routes: [%s]' % ', '.join('{to: %s, via: %s}' % q for q in routes))
    if c['dns']:
        t += ['      nameservers:', '        addresses: [%s]' % ', '.join(c['dns'])]
    f['etc/netplan/50.yaml'] = f.get('etc/netplan/50.yaml', []) + t


def write_nm(c, r, no, f):
    t = ['[connection]', 'id=' + c['dev'], 'type=ethernet', 'interface-name=' + c['dev'], '', '[ipv4]', 'method=manual']
    apart = c['gwat'] == 0 and r.random() < .3
    for i, a in enumerate(lengths(c)):
        t.append('address%d=%s%s' % (i + 1, a, ',' + c['gw'] if c['gwat'] == i and not apart else ''))
    if apart:
        t.append('gateway=' + c['gw'])
    t += ['route%d=%s,%s' % (i + 1, to, via) for i, (to, via) in enumerate(c['routes'])]
    if c['dns']:
        t.append('dns=%s;' % ';'.join(c['dns']))
    f['%s%s.nmconnection' % (NM, c['dev'])] = t


def write_networkd(c, r, no, f):
    t, blocks = ['[Match]', 'Name=' + c['dev'], '', '[Network]'], r.random() < .4
    for i, a in enumerate(lengths(c)):
        if not (blocks and i):
            t.append('Address=' + a)
    t += ['DNS=' + x for x in c['dns'] or []]
    route = c['gw'] and r.random() < .3
    if c['gw'] and not route:
        t.append('Gateway=' + c['gw'])
    if blocks:
        for a in lengths(c)[1:]:
            t += ['', '[Address]', 'Address=' + a]
    if route:
        t += ['', '[Route]', 'Gateway=' + c['gw']]
    for to, via in c['routes']:
        t += ['', '[Route]', 'Destination=' + to, 'Gateway=' + via]
    f['etc/systemd/network/1%d-%s.network' % (no, c['dev'])] = t


# ---- what a system reads in them

class Said:
    """The addresses of each card in their order; the default gateways, routes and DNS servers of all."""
    def __init__(self):
        self.addrs, self.gws, self.routes, self.dns = [], [], [], []

    def route(self, to, via):
        if to in ANY:
            self.gws.append(via)
        else:
            self.routes.append((to, via))

    def command(self, w):
        """The words of "ip route add ..." or "route add ...", or a line of route-eth0."""
        via = w[w.index('via' if 'via' in w else 'gw') + 1]
        if '-net' in w:
            self.route('%s/%d' % (w[w.index('-net') + 1], length(w[w.index('netmask') + 1])), via)
        else:
            self.route(w[w.index('add') + 1], via)


def lines(root, path):
    path = os.path.join(root, path)
    if not os.path.isfile(path):
        return []
    with open(path) as f:
        return [l for l in f.read().split('\n') if l.strip() and not l.strip().startswith('#')]


def values(root, path):
    return {k.strip(): v.strip().strip('\'"') for k, _, v in (l.partition('=') for l in lines(root, path))}


def read_interfaces(root, dev, no, s):
    stanzas, x, addrs = [], None, []
    for l in lines(root, 'etc/network/interfaces'):
        w = l.split()
        if w[0] == 'iface':
            x = (w[1], w[3], [])
            stanzas.append(x)
        elif w[0] == 'auto':
            x = None
        elif x:
            x[2].append(w)
    for name, method, x in stanzas:
        if name.split(':')[0] != dev:
            continue
        o = {w[0]: w[1] for w in x if w[0] in ('address', 'netmask', 'gateway')}
        if method == 'static':
            addrs.append(o['address'] if '/' in o['address'] else '%s/%d' % (o['address'], length(o['netmask'])))
        elif o:
            raise ValueError('settings without an address: %s' % o)
        s.gws += [o['gateway']] if 'gateway' in o else []
        for w in x:
            if w[0] == 'dns-nameservers':
                s.dns += w[1:]
            elif w[0].endswith('up') and w[1:4] == ['ip', 'addr', 'add']:
                addrs.append(w[4])
            elif w[0].endswith('up'):
                s.command(w[1:])
    return addrs


def read_ifcfg(root, dev, no, s):
    addrs, more = [], [x for x in os.listdir(root + '/' + RH) if x.startswith('ifcfg-%s:' % dev) and not x.endswith('.bak')]
    for name in ['ifcfg-' + dev] + sorted(more):
        d = values(root, RH + name)
        for k in d:
            m = re.match('(IPADDR|PREFIX|NETMASK)(.*)', k)
            if m and m.group(1) == 'IPADDR':
                addrs.append('%s/%s' % (d[k], d.get('PREFIX' + m.group(2)) or length(d['NETMASK' + m.group(2)])))
            elif m and 'IPADDR' + m.group(2) not in d:
                raise ValueError('a length without an address: ' + k)
        s.gws += [d['GATEWAY']] if 'GATEWAY' in d else []
        s.dns += [d[k] for k in sorted(d) if k.startswith('DNS')]
    whole = values(root, 'etc/sysconfig/network')
    s.gws += [whole['GATEWAY']] if 'GATEWAY' in whole and not no else []
    d, i = values(root, RH + 'route-' + dev), 0
    if not any(k.startswith('ADDRESS') for k in d):
        for l in lines(root, RH + 'route-' + dev):
            s.command(['add'] + l.split())
        return addrs
    while 'ADDRESS%d' % i in d:
        s.route('%s/%d' % (d['ADDRESS%d' % i], length(d['NETMASK%d' % i])), d['GATEWAY%d' % i])
        i += 1
    if sum(k.startswith('ADDRESS') for k in d) != i:
        raise ValueError('a gap in the numbers of the routes')
    return addrs


def read_suse(root, dev, no, s):
    if not no:
        s.dns += values(root, SUSE + 'config')['NETCONFIG_DNS_STATIC_SERVERS'].split()
        for l in lines(root, SUSE + 'routes'):
            s.route(*l.split()[:2])
    return [v for k, v in values(root, SUSE + 'ifcfg-' + dev).items() if k.startswith('IPADDR')]


def read_netplan(root, dev, no, s):
    with open(root + '/etc/netplan/50.yaml') as f:
        e = yaml.safe_load(f)['network']['ethernets'][dev]
    if 'routes' in e and not e['routes']:
        raise ValueError('"routes" without any')
    s.gws += [e['gateway4']] if 'gateway4' in e else []
    for q in e.get('routes') or []:
        s.route(q['to'], q['via'])
    s.dns += (e.get('nameservers') or {}).get('addresses') or []
    return e['addresses']


def read_nm(root, dev, no, s):
    sec, addrs = '', {}
    for l in lines(root, '%s%s.nmconnection' % (NM, dev)):
        k, _, v = l.partition('=')
        if l.startswith('['):
            sec = l
        elif sec != '[ipv4]':
            continue
        elif re.match(r'address\d+$', k):
            a, _, gw = v.partition(',')
            addrs[int(k[7:])] = a
            s.gws += [gw] if gw else []
        elif k == 'gateway':
            s.gws.append(v)
        elif k == 'dns':
            s.dns += [x for x in v.split(';') if x]
        elif k.startswith('route'):
            s.route(*v.split(',')[:2])
    return [addrs[i] for i in sorted(addrs)]


def read_networkd(root, dev, no, s):
    secs, addrs, at = [], [], '/etc/systemd/network/'
    for l in lines(root + at, next(x for x in os.listdir(root + at) if x.endswith(dev + '.network'))):
        if l.startswith('['):
            secs.append((l, []))
        else:
            secs[-1][1].append(l.partition('=')[::2])
    for name, x in secs:
        if name in ('[Network]', '[Address]'):
            addrs += [v for k, v in x if k == 'Address']
            s.gws += [v for k, v in x if k == 'Gateway']
            s.dns += [v for k, v in x if k == 'DNS']
        elif name == '[Route]' and x:
            s.route(dict(x).get('Destination', 'default'), dict(x)['Gateway'])
    return addrs


WRITE = dict(zip(FORMS, [write_interfaces, write_ifcfg, write_suse, write_netplan, write_nm, write_networkd]))
READ = dict(zip(FORMS, [read_interfaces, read_ifcfg, read_suse, read_netplan, read_nm, read_networkd]))


def read(root, system):
    s = Said()
    for no, c in enumerate(system['cards']):
        s.addrs.append(READ[system['form']](root, c['dev'], no, s))
    return s


# ---- what they must say: the rules, from docs/changes.md

def want_card(c, s, left):
    """The card c in the network that was chosen. left: what cannot come along and has to be named.
    Returns the gateway that it would have as the only card with a default route, "" for none."""
    addrs, new, one = [(a, net(k)) for a, k in c['addrs']], ipaddress.ip_network(c['newnet']), c['tenant']
    first, own = addrs[0][0], c['new'] in [a for a, _ in addrs]
    same = inside(first, new) and not one  # its network stays: so does all the rest
    gone = []  # the networks that it is not in any more
    if own and same:
        s.addrs.append(lengths(c))
    else:
        l = ['%s/%d' % (c['new'], new.prefixlen)]
        gone.append(addrs[0][1])
        for a, n in addrs[1:]:
            if a != c['new'] and (same or inside(a, new) and not one):
                l.append('%s/%d' % (a, n.prefixlen))
            elif a != c['new']:
                left.add('address ' + a)
                gone.append(n)
        s.addrs.append(l)

    def reached(router):
        return same or inside(router, new)
    # The old gateway; for a card without one its routers, which the new one stands in for.
    near = [addrs[0][1]] if same else gone
    hops = [via for _, via in c['routes'] if any(inside(via, n) for n in near)]
    old = [c['gw']] if c['gw'] else hops
    if c['gw'] and c['newgw']:
        s.gws.append(c['newgw'])
    elif c['gw'] and reached(c['gw']):
        s.gws.append(c['gw'])
    elif c['gw']:
        left.add('default ' + c['gw'])
    for to, via in c['routes']:
        if not any(inside(via, n) for n in gone) or reached(via):
            s.routes.append((to, via))
        elif via in old and c['newgw']:
            s.routes.append((to, c['newgw']))
        else:
            left.add('%s %s' % (to, via))
    return '' if c['gw'] or hops else c['newgw']


def want(system):
    s, left, waits, given = Said(), set(), [], []
    for c in system['cards']:
        if c['set']:
            waits.append(want_card(c, s, left))
            given += c['newdns'] or []
        else:
            s.addrs.append(lengths(c))
            s.routes += c['routes']
            s.gws += [c['gw']] if c['gw'] else []
        s.dns += (c['newdns'] if c['set'] else None) or c['dns'] or []
    # One default gateway: a card that had none gets one only where no other has it.
    waits = [gw for gw in waits if gw]
    if waits and not s.gws:
        s.gws = waits[:1]
    if system['form'] == 'suse':  # one list of DNS servers for the whole system
        s.dns = list(dict.fromkeys(given)) or system['cards'][0]['dns'] or []
    return s, left


def named(log):
    """What the record says is not on the new VM."""
    out, m = set(), re.search(r'not on the new VM: (.*?)\. Set there', log)
    for x in m.group(1).split(', ') if m else []:
        w, s = x.split(), Said()
        if w[0] == 'address':
            out.add('address ' + w[1])
            continue
        if 'via' in w or 'gw' in w:
            s.command(w if 'add' in w else ['add'] + w[1:])
        else:
            s.route(*w[1:3])
        out |= {'default ' + via for via in s.gws} | {'%s %s' % q for q in s.routes}
    return out


# ----

def make(top, count, seed):
    for i in range(count):
        r = random.Random(seed * 100000 + i)
        s = make_system(r, FORMS[i % len(FORMS)])
        at, f = '%s/%05d' % (top, i), {}
        for no, c in enumerate(s['cards']):
            WRITE[s['form']](c, random.Random(s['style'] + no), no, f)
        for path, text in f.items():
            path = '%s/root/%s' % (at, path)
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, 'w') as out:
                out.write(''.join(l + '\n' for l in text))
            os.chmod(path, 0o600 if 'netplan' in path or 'nmconnection' in path else 0o644)
        option, nics = [], []
        for c in s['cards']:
            x = {'set': True, 'ip': c['new'], 'cidr': c['newnet'], 'gw': c['newgw'], 'tenant': c['tenant'], 'dns': ' '.join(c['newdns'] or []),
                 'was': '' if s['source'] == 'outside' else ' '.join(a for a, _ in c['addrs'])} if c['set'] else {}
            option.append({k: v for k, v in x.items() if v})
            nics.append({'seen': [a for a, _ in c['addrs']]} if s['source'] == 'outside' else {'addrs': lengths(c)})
            if c['gw'] and s['source'] == 'agent':
                nics[-1]['gateway'] = c['gw']
        for name, what in (('job.json', {'machine': {'nics': nics}, 'options': {}}), ('card_addrs', option), ('system.json', s)):
            with open('%s/%s' % (at, name), 'w') as out:
                json.dump(what, out)
        # What was written is what this program reads.
        x, all_of = read(at + '/root', s), lambda k: [q for c in s['cards'] for q in c[k] or []]
        assert [sorted(a) for a in x.addrs] == [sorted(lengths(c)) for c in s['cards']], (at, x.addrs)
        assert x.gws == [c['gw'] for c in s['cards'] if c['gw']] and sorted(x.routes) == sorted(all_of('routes')), (at, x.gws, x.routes)


def wrong(at, s, log):
    """What is wrong with one system."""
    if 'RESULT new-addrs=' not in log or 'new-addrs=not-set' in log:
        return ['not set: ' + log.strip()[-300:]]
    try:
        is_, (must, left) = read(at + '/after', s), want(s)
    except (ValueError, KeyError, IndexError, StopIteration, yaml.YAMLError) as e:
        return ['its files cannot be read: %r' % e]
    out = []
    for a, b in zip(is_.addrs, must.addrs):
        if sorted(a) != sorted(b) or a[0] != b[0]:
            out.append('addresses %s, not %s' % (a, b))
    for what, a, b in (('default gateway', is_.gws, must.gws), ('routes', sorted(is_.routes), sorted(map(tuple, must.routes))),
                       ('DNS servers', is_.dns, must.dns), ('named', sorted(named(log)), sorted(left))):
        if a != b:
            out.append('%s %s, not %s' % (what, a, b))
    with open(at + '/twice') as f:
        twice = f.read().strip()
    # Nobody told which address such a source had: the second time that is not known any more.
    if twice != 'same' and not (s['source'] == 'outside' and twice.startswith('says')):
        out.append('a second run: ' + twice[:300])
    return out


def check(top):
    """Prints a line for each form, and the systems that are wrong."""
    count, bad = {}, {}
    for x in sorted(os.listdir(top)):
        at = '%s/%s' % (top, x)
        with open(at + '/system.json') as f, open(at + '/log') as g:
            s, log = json.load(f), g.read()
        count[s['form']] = count.get(s['form'], 0) + 1
        why = wrong(at, s, log)
        if why:
            bad.setdefault(s['form'], []).append('%s (%s, %d cards): %s' % (x, s['source'], len(s['cards']), '; '.join(why)))
    for form in sorted(count):
        if form in bad:
            print('FAIL %s: %d of %d systems are wrong\n     %s' % (form, len(bad[form]), count[form], '\n     '.join(bad[form][:4])))
        else:
            print('ok   %s: %d systems, each read back as it must be, and the same after a second run' % (form, count[form]))


if __name__ == '__main__':
    if sys.argv[1] == 'make':
        make(sys.argv[2], int(sys.argv[3]), int(sys.argv[4]))
    else:
        check(sys.argv[2])
