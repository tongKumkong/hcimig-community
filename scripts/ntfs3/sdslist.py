#!/usr/bin/env python3
"""A reader of an NTFS volume's list of security descriptors ($Secure:$SDS), for
scripts/test-ntfs3-descriptors.sh. It shares nothing with hcimig's own.

  sdslist.py show DEV       what the list holds, as NAME=VALUE for a shell
  sdslist.py rubbish DEV    old disk content where Windows leaves it: behind the
                            last entry, in both copies
  sdslist.py gap DEV K      the same between the last two entries, as ntfs3 leaves
                            it; the last one has K entries of its own
  sdslist.py give DIR N K   N files in DIR, each with a descriptor of its own of
                            K entries, set through ntfs-3g
  sdslist.py holes DIR      what is free on the volume of DIR lies in many pieces
  sdslist.py content DEV    the list itself; where it has a hole, zeros
  sdslist.py fit DEV        how many entries a descriptor needs that leaves less
                            of the block free than the adaptation's needs
"""
import os, struct, sys

HALF = 0x40000


def u(b, o, t):
    return struct.unpack_from('<' + t, b, o)[0]


class Volume:
    def __init__(self, dev, write=False):
        self.f = open(dev, 'r+b' if write else 'rb')
        boot = self.at(0, 512)
        assert boot[3:7] == b'NTFS'
        self.clu = u(boot, 11, 'H') * boot[13]
        n = u(boot, 64, 'b')
        self.rec = 1 << -n if n < 0 else n * self.clu
        first = self.fixed(self.at(u(boot, 48, 'Q') * self.clu, self.rec))
        self.mft = [r for a in self.attrs(first, 0x80, '') for r in self.runs(a)]
        base = self.record(9)
        parts = list(self.attrs(base, 0x80, '$SDS'))
        for a in self.attrs(base, 0x20, ''):
            if a[8]:
                size = u(a, 48, 'Q')
                b = b''.join(self.at(l * self.clu, n * self.clu) for _, l, n in self.runs(a))[:size]
            else:
                b = a[u(a, 20, 'H'):][:u(a, 16, 'I')]
            p, others = 0, []
            while p + 26 <= len(b) and u(b, p + 4, 'H'):
                name = b[p + b[p + 7]:][:2 * b[p + 6]].decode('utf-16-le')
                n = u(b, p + 16, 'Q') & 0xFFFFFFFFFFFF
                if (u(b, p, 'I'), name) == (0x80, '$SDS') and n != 9 and n not in others:
                    others.append(n)
                p += u(b, p + 4, 'H')
            for n in others:
                parts += self.attrs(self.record(n), 0x80, '$SDS')
        self.parts = len(parts)
        self.size = [u(a, 48, 'Q') for a in parts if u(a, 16, 'Q') == 0][0]
        self.valid = [u(a, 56, 'Q') for a in parts if u(a, 16, 'Q') == 0][0]
        self.where = sorted(r for a in parts for r in self.runs(a))
        self.room = sum(n for _, _, n in self.where) * self.clu
        self.b = b''.join(self.at(l * self.clu, n * self.clu) if l is not None else bytes(n * self.clu) for _, l, n in self.where)

    def at(self, o, n):
        self.f.seek(o)
        b = self.f.read(n)
        assert len(b) == n
        return b

    @staticmethod
    def fixed(b):
        b = bytearray(b)
        assert b[:4] == b'FILE'
        o = u(b, 4, 'H')
        for i in range(1, u(b, 6, 'H')):
            assert b[i * 512 - 2:i * 512] == b[o:o + 2]
            b[i * 512 - 2:i * 512] = b[o + 2 * i:o + 2 * i + 2]
        return bytes(b)

    def record(self, num):
        out = b''
        for o in range(num * self.rec, (num + 1) * self.rec, 512):
            for v, l, n in self.mft:
                if v * self.clu <= o < (v + n) * self.clu:
                    out += self.at(l * self.clu + o - v * self.clu, 512)
        return self.fixed(out)

    @staticmethod
    def attrs(b, typ, name):
        a = u(b, 20, 'H')
        while u(b, a, 'I') != 0xFFFFFFFF:
            n = u(b, a + 4, 'I')
            if u(b, a, 'I') == typ and b[a + u(b, a + 10, 'H'):][:2 * b[a + 9]].decode('utf-16-le') == name:
                yield b[a:a + n]
            a += n

    @staticmethod
    def runs(a):
        vcn, lcn, p, out = u(a, 16, 'Q'), 0, u(a, 32, 'H'), []
        while a[p]:
            l, o = a[p] & 15, a[p] >> 4
            n = int.from_bytes(a[p + 1:p + 1 + l], 'little')
            lcn += int.from_bytes(a[p + 1 + l:p + 1 + l + o], 'little', signed=True)
            out.append((vcn, lcn if o else None, n))
            vcn, p = vcn + n, p + 1 + l + o
        return out

    def put(self, off, b):
        for i, c in enumerate(b):
            for v, l, n in self.where:
                if v * self.clu <= off + i < (v + n) * self.clu:
                    self.f.seek(l * self.clu + off + i - v * self.clu)
                    self.f.write(bytes([c]))

    @staticmethod
    def sum(entry):
        s = 0
        for i in range(20, len(entry) - 3, 4):
            s = (u(entry, i, 'I') + (s << 3 & 0xFFFFFFFF | s >> 29)) & 0xFFFFFFFF
        return s

    def show(self):
        """Every copy of every block from its start, entry by entry."""
        count, wrong, gaps, ends = [0, 0], [], [], []
        for start in range(0, self.size, HALF):
            second = start // HALF % 2
            main = start - second * HALF
            stop = min(HALF, self.size - main - HALF)  # the list ends in a second copy
            p = before = 0
            while p + 20 <= stop:
                h, num, place, n = struct.unpack_from('<IIQI', self.b, start + p)
                if not (h or num or n):
                    break
                e = self.b[start + p:start + p + n]
                if place != main + p or n < 40 or p + n > stop or self.sum(e) != h or e != self.b[main + p:main + p + n]:
                    wrong.append('0x%x' % (start + p))
                    break
                if any(self.b[start + before:start + p]):
                    gaps.append('0x%x+%d' % (start + before, p - before))
                count[second] += 1
                before = p + n
                p = before + 15 & ~15
            ends.append(before)
            if main + 2 * HALF < self.size and any(self.b[start + before:start + HALF]):
                gaps.append('0x%x+%d' % (start + before, HALF - before))
        holes = sum(lcn is None for _, lcn, _ in self.where)
        print("ENTRIES=%d/%d WRONG='%s' GAPS='%s' RUNS=%d HOLES=%d PARTS=%d SIZE=0x%x VALID=0x%x BLOCKS=%d END=%d" % (
            count[0], count[1], ' '.join(wrong), ' '.join(gaps), len(self.where), holes, self.parts, self.size, self.valid, len(ends) // 2, ends[-1]))
        return ends[-1]


def descriptor(k, salt):
    """Owner and group SYSTEM, k entries for users of a domain."""
    sid = bytes.fromhex('010100000000000512000000')
    aces = b''.join(struct.pack('<BBHI', 0, 0, 36, 0x1F01FF) + bytes.fromhex('010500000000000515000000') + struct.pack('<IIII', 7, 8, salt, 1000 + i) for i in range(k))
    acl = struct.pack('<BBHHH', 2, 0, 8 + len(aces), k, 0) + aces
    return struct.pack('<BBHIIII', 1, 0, 0x8004, 20 + len(acl), 32 + len(acl), 0, 20) + acl + sid + sid


what, target = sys.argv[1:3]
if what == 'show':
    Volume(target).show()
elif what == 'rubbish':
    v = Volume(target, True)
    end = v.size - HALF
    v.put(end, (bytes([0x98, 0x95, 0xB4, 0x96]) * 4096)[:-end % HALF])
    v.put(v.size, bytes([0x6F, 0x61, 0x73, 0x74]) * ((v.room - v.size) // 4 + 1))
    v.f.flush()
    os.fsync(v.f.fileno())
elif what == 'gap':
    v = Volume(target, True)
    at = v.size - HALF - 72 - 36 * int(sys.argv[3])
    for second in 0, HALF:
        v.put(at + second - 4, b'gap!')
elif what == 'give':
    n, k = int(sys.argv[3]), int(sys.argv[4])
    for i in range(n):
        name = '%s/%d-%d' % (target, k, i)
        with open(name, 'wb') as f:
            f.write(b'x' * 1000)
        os.setxattr(name, 'system.ntfs_acl', descriptor(k, i + 1000 * k))
elif what == 'holes':
    n = 0
    try:
        while True:
            with open('%s/%d' % (target, n), 'wb') as f:
                f.write(b'x' * 1000)
            n += 1
    except OSError:
        pass
    for i in range(0, n, 2):
        os.unlink('%s/%d' % (target, i))
elif what == 'content':
    v = Volume(target)
    sys.stdout.buffer.write(v.b[:v.size])
elif what == 'fit':
    v = Volume(target)
    left = HALF - (v.size - HALF + 15 & ~15) % HALF
    print(max(k for k in range(1, 1700) if left - (72 + 36 * k + 15 & ~15) >= 16))
