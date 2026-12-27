#!/usr/bin/env python3
"""SDS1000CML+ calibration.dat helper (format per open-sds1000cml specs/10-calibration.md).

  decode  calibration.dat               -> checksum, which sections are present, the Block-A records
  mem2cal out.dat ADDR=dump.bin [ADDR=dump.bin ...] [--base orig.dat] [--map map.json]
                                        -> build a whole calibration.dat from memory dumps of the
                                           running factory app (every section, see below)
  patch   orig.dat ramdump.bin out.dat  -> copy orig.dat with its Block A replaced by a 480-byte dump
                                           of the factory app's in-RAM cal table (2 ch x 12 x 20 B)
  ram2cal ramdump.bin out.dat           -> build a calibration.dat from that 480-byte dump alone
  json2cal records.json out.dat         -> build from JSON [[ [gaindac, zero, gain], x12 ] x2]
  defaults out.dat                      -> build a file holding the firmware's compiled defaults

File: u32 LE word0 checksum + 0xabc scrambled payload. Accepted iff (sum(payload bytes)+word0)==0
mod 2^32. Descramble = reverse, NOT back half, NOT triangular indices (1,3,6,10,...).
Block A: 24 records x 8 B at descrambled byte 0: i16 gainDAC, i16 offset-zero, f32 gain.
The factory app applies each payload section only when the guard word after it is present, so a
file must carry every section's guard (specs/10-calibration.md section 3.2 maps them all).

mem2cal reads every section from where the factory app keeps it after loading the file. Each
ADDR=dump.bin is a raw dump of the app's memory starting at address ADDR (hex); one dump of its
data and bss (the app's rw mappings in /proc/PID/maps, 0x2b0000-0x27e2000 on 6.01.01.21R2) covers
them all. Read it with process_vm_readv: on the scope's kernel a read of /proc/PID/mem is refused.
--map names a known firmware (*IDN? gives it: 6.01.01.25, the default, or 6.01.01.21R2) or a JSON
file of the same names for another one. To find them for another firmware, dump its memory and
search it for the unit's own file sections; the loader's address list sits in the app binary
next to the words 0x7d64 0x7e09.
A section the JSON file does not name is one the dumps do not cover.
With --base, a section the dumps do not cover is kept from orig.dat, and so are the factory-mode
flag and the never-loaded second word of each Block B record. Without --base, the flag is left
off (zero) and a section the dumps do not cover is left out with its guard.
patch replaces only the Block A records and keeps the rest of orig.dat. ram2cal, json2cal and
defaults write Block A with its guard and leave every other section out, which also sets the ADC
lane offsets that share Block A's guard to zero.
"""
import json
import struct
import sys
from pathlib import Path

FILE_SIZE, PAYLOAD = 0xAC0, 0xABC
DEF_DAC = [0xE6, 0xA8, 0x94, 0x5E, 0x45, 0x20, 0x10, 0x08, 0x0D, 0x1C, 0x48, 0x05]
DEF_GAIN = [19.190, 8.845, 3.801, 1.841, 0.936, 16.495, 8.547, 4.206, 1.719, 0.902, 0.426, 0.169]
GUARD, HDELAY_MAGIC = 0x0000DCBA, 0x12345678

# Where the CML+ factory app keeps each section after loading the file, per firmware version.
CML_PLUS_MAP = {
    'cal_table': 0x32CED8,    # 2 ch x 12 V/div x 0x14 B records
    'adc_lanes': 0x3FE630,    # 0x280 B
    'ext_trigger': 0x2BCD20,  # 0x10 B
    'gain_trim': 0x32D0B8,    # 0x60 B
    'pipe_delay': 0x32D8BC,   # 0x60 B
    'horiz_a': 0x32D234,      # 0x108 B
    'horiz_b': 0x32D33C,      # 0x108 B
    'hdelay_magic': 0x32AF10,  # u32
    'fpga_id': 0x3FE41D,      # u8
    'hdelay_a': 0x408920,     # 0x84 B
    'hdelay_b': 0x4089A4,     # 0x84 B
    'serial': 0x2705680,      # 0x12 B
    'bw_code': 0x42FEF8,      # 0x10 B
}
MAPS = {
    '6.01.01.25': CML_PLUS_MAP,
    '6.01.01.21R2': {
        'cal_table': 0x32AF74, 'adc_lanes': 0x3FC6C8, 'ext_trigger': 0x2BADF0, 'gain_trim': 0x32B154,
        'pipe_delay': 0x32B954, 'horiz_a': 0x32B2D0, 'horiz_b': 0x32B3D8, 'hdelay_magic': 0x328FAC,
        'fpga_id': 0x3FC4B5, 'hdelay_a': 0x4069B8, 'hdelay_b': 0x406A3C, 'serial': 0x2703718,
        'bw_code': 0x42DF90,
    },
}

# Payload sections: name, guard offset (or None), ranges for the status report.
SECTIONS = [
    ('Block A + ADC lane offsets', 0x5C0),
    ('Block B + EXT trigger', 0x694),
    ('digital gain trims', 0x6F8),
    ('pipeline delay', 0x75C),
    ('horizontal position', 0x970),
    ('serial number', 0xAA0),
]


# TRLC-LINKS: REQ-SDS-016
def _not_tri(b):
    pos, step = 1, 2
    while pos < len(b):
        b[pos] ^= 0xFF
        pos += step
        step += 1


# TRLC-LINKS: REQ-SDS-016
def _not_back(b):
    n = len(b)
    for i in range(n - n // 2, n):
        b[i] ^= 0xFF


# TRLC-LINKS: REQ-SDS-016
def descramble(p):
    b = bytearray(p[::-1]); _not_back(b); _not_tri(b); return b


# TRLC-LINKS: REQ-SDS-016
def scramble(p):
    b = bytearray(p); _not_tri(b); _not_back(b); return bytearray(b[::-1])


# TRLC-LINKS: REQ-SDS-016
def seal(p):
    s = scramble(p)
    word0 = (-sum(s)) & 0xFFFFFFFF
    return struct.pack('<I', word0) + bytes(s)


# TRLC-LINKS: REQ-SDS-016
def build(recs, base=None):
    p = bytearray(PAYLOAD) if base is None else descramble(base[4:])
    for ch in range(2):
        for vd in range(12):
            dac, zero, gain = recs[ch][vd]
            struct.pack_into('<hhf', p, (ch * 12 + vd) * 8, int(dac), int(zero), float(gain))
    if base is None:
        struct.pack_into('<I', p, 0x5C0, GUARD)
    return seal(p)


# TRLC-LINKS: REQ-SDS-016
def guard(p, off):
    return struct.unpack_from('<I', p, off)[0] == GUARD


# TRLC-LINKS: REQ-SDS-016
def bw_code_ok(p):
    word = struct.unpack_from('<I', p, 0xAA4)[0]
    return struct.unpack_from('<I', p, 0xAA8)[0] == 0x18 and (sum(p[0xAA8:0xABC]) + word) & 0xFFFFFFFF == 0


# TRLC-LINKS: REQ-SDS-016
def status(p):
    rows = [(name, guard(p, off)) for name, off in SECTIONS]
    rows.insert(5, ('horizontal delay', struct.unpack_from('<I', p, 0x974)[0] == HDELAY_MAGIC))
    rows.append(('bandwidth-option code', bw_code_ok(p)))
    return rows


class Memory:
    """Raw dumps of the factory app's memory, each starting at a known address."""

    # TRLC-LINKS: REQ-SDS-016
    def __init__(self, segs):
        self.segs = segs

    # TRLC-LINKS: REQ-SDS-016
    def read(self, addr, n):
        for start, data in self.segs if addr is not None else ():
            if start <= addr and addr + n <= start + len(data):
                return bytes(data[addr - start:addr - start + n])
        return None


# TRLC-LINKS: REQ-SDS-016
def mem2cal(mem, amap, base=None):
    """Build a payload from memory; returns (payload, report lines)."""
    p = bytearray(PAYLOAD) if base is None else descramble(base[4:])
    report = []

    # TRLC-LINKS: REQ-SDS-016
    def put(name, sections, guard_off=None):
        got = [(off, mem.read(amap.get(key), n)) for key, off, n in sections]
        if any(b is None for _, b in got):
            report.append(f'{name}: not in the dumps, ' + ('kept from base' if base else 'left out'))
            return False
        for off, b in got:
            p[off:off + len(b)] = b
        if guard_off is not None:
            struct.pack_into('<I', p, guard_off, GUARD)
        report.append(f'{name}: from memory')
        return True

    table = mem.read(amap.get('cal_table'), 2 * 0xF0)
    lanes = mem.read(amap.get('adc_lanes'), 0x280)
    if table is None:
        report.append('Block A + ADC lane offsets: not in the dumps, ' + ('kept from base' if base else 'left out'))
    else:
        for ch in range(2):
            for vd in range(12):
                r, o = ch * 0xF0 + vd * 0x14, (ch * 12 + vd) * 8
                p[o:o + 2], p[o + 2:o + 4], p[o + 4:o + 8] = table[r:r + 2], table[r + 8:r + 10], table[r + 4:r + 8]
                if base is None:
                    # The factory writer stores the alternate zero here; its loader never reads it back.
                    p[0x5C4 + o + 2:0x5C4 + o + 4] = table[r + 0x12:r + 0x14]
        if lanes is not None:
            p[0xC0:0x340] = lanes
            report.append('Block A + ADC lane offsets: from memory')
        else:
            report.append('Block A: from memory; ADC lane offsets not in the dumps, '
                          + ('kept from base' if base else 'zero'))
        if lanes is not None or base is None or guard(p, 0x5C0):
            struct.pack_into('<I', p, 0x5C0, GUARD)
        else:
            report.append('Block A + ADC lane offsets: the base has no lane offsets to go with the table, so the scope will not take either')

    ext = mem.read(amap.get('ext_trigger'), 0x10)
    if table is None or (ext is None and base is None):
        report.append('Block B + EXT trigger: not in the dumps, ' + ('kept from base' if base else 'left out'))
    else:
        for ch in range(2):
            for vd in range(12):
                r, o = ch * 0xF0 + vd * 0x14, 0x5C4 + (ch * 12 + vd) * 8
                p[o:o + 2], p[o + 4:o + 8] = table[r + 0x10:r + 0x12], table[r + 0xC:r + 0x10]
        if ext is not None:
            p[0x684:0x694] = ext
            report.append('Block B + EXT trigger: from memory')
        else:
            report.append('Block B: from memory; EXT trigger not in the dumps, kept from base')
        if ext is not None or guard(p, 0x694):
            struct.pack_into('<I', p, 0x694, GUARD)
        else:
            report.append('Block B + EXT trigger: the base has no EXT trigger to go with the table, so the scope will not take either')

    put('digital gain trims', [('gain_trim', 0x698, 0x60)], 0x6F8)
    put('pipeline delay', [('pipe_delay', 0x6FC, 0x60)], 0x75C)
    put('horizontal position', [('horiz_a', 0x760, 0x108), ('horiz_b', 0x868, 0x108)], 0x970)

    magic = mem.read(amap.get('hdelay_magic'), 4)
    if magic is not None and struct.unpack('<I', magic)[0] != HDELAY_MAGIC:
        report.append('horizontal delay: never measured on this unit, ' + ('kept from base' if base else 'left out'))
    elif put('horizontal delay', [('hdelay_magic', 0x974, 4), ('fpga_id', 0x978, 1), ('hdelay_a', 0x97C, 0x84),
                                  ('hdelay_b', 0xA00, 0x84)]):
        p[0x979:0x97C] = bytes(3)

    put('serial number', [('serial', 0xA8C, 0x12)], 0xAA0)

    code = mem.read(amap.get('bw_code'), 0x10)
    if code is None or not any(code):
        report.append('bandwidth-option code: not in memory (older boards never load it), '
                      + ('kept from base' if base else 'left out'))
    else:
        p[0xAAC:0xABC] = code
        struct.pack_into('<I', p, 0xAA8, 0x18)
        struct.pack_into('<I', p, 0xAA4, (-sum(p[0xAA8:0xABC])) & 0xFFFFFFFF)
        report.append('bandwidth-option code: from memory')

    report.append('factory-mode flag: ' + ('kept from base' if base else 'off'))
    return p, report


# TRLC-LINKS: REQ-SDS-016
def parse_addr(v):
    return v if isinstance(v, int) else int(v, 16)


# TRLC-LINKS: REQ-SDS-016
def decode(raw):
    if len(raw) != FILE_SIZE:
        sys.exit(f'size {len(raw)} != {FILE_SIZE}')
    word0 = struct.unpack_from('<I', raw)[0]
    ok = (sum(raw[4:]) + word0) & 0xFFFFFFFF == 0
    p = descramble(raw[4:])
    return ok, [[struct.unpack_from('<hhf', p, (ch * 12 + vd) * 8) for vd in range(12)] for ch in range(2)]


# TRLC-LINKS: REQ-SDS-016
def ram_recs(ram):
    # factory in-RAM table: per channel 0xf0 B, per V/div 0x14 B: +0 i16 gainDAC, +4 f32 gain, +8 i16 zero
    if len(ram) < 0x1E0:
        sys.exit('need 480 bytes (0x1e0) of RAM table')
    out = []
    for ch in range(2):
        row = []
        for vd in range(12):
            o = ch * 0xF0 + vd * 0x14
            dac = struct.unpack_from('<h', ram, o)[0]
            gain = struct.unpack_from('<f', ram, o + 4)[0]
            zero = struct.unpack_from('<h', ram, o + 8)[0]
            row.append((dac, zero, gain))
        out.append(row)
    return out


# TRLC-LINKS: REQ-SDS-016
def show(recs):
    for ch in range(2):
        for vd, (dac, zero, gain) in enumerate(recs[ch]):
            print(f'CH{ch+1} vd{vd:2d}  gainDAC={dac:6d}  zero={zero:6d} (0x{zero & 0xffff:04x})  gain={gain:.4f}')


# TRLC-LINKS: REQ-SDS-016
def main(a):
    if not a:
        sys.exit(__doc__)
    cmd = a[0]
    if cmd == 'mem2cal':
        out, rest, base, amap = a[1], a[2:], None, dict(CML_PLUS_MAP)
        segs = []
        while rest:
            arg = rest.pop(0)
            if arg == '--base':
                base = Path(rest.pop(0)).read_bytes()
                if not decode(base)[0]:
                    sys.exit('base: checksum FAIL; mem2cal needs an intact original or none')
            elif arg == '--map':
                name = rest.pop(0)
                if name in MAPS:
                    amap = dict(MAPS[name])
                else:
                    amap = {k: parse_addr(v) for k, v in json.loads(Path(name).read_text()).items()}
                    if unknown := sorted(set(amap) - set(CML_PLUS_MAP)):
                        sys.exit(f"{name}: no section is called {', '.join(unknown)}; the names are {', '.join(CML_PLUS_MAP)}")
            elif '=' in arg:
                addr, path = arg.split('=', 1)
                segs.append((parse_addr(addr), Path(path).read_bytes()))
            else:
                sys.exit(__doc__)
        p, report = mem2cal(Memory(segs), amap, base)
        print('\n'.join(report))
        raw = seal(p)
        Path(out).write_bytes(raw)
        print('wrote', out)
        show(decode(raw)[1])
    elif cmd == 'patch':
        base = Path(a[1]).read_bytes()
        ok, _ = decode(base)
        if not ok:
            sys.exit(f'{a[1]}: checksum FAIL; patch needs an intact original')
        recs = ram_recs(Path(a[2]).read_bytes())
        show(recs)
        Path(a[3]).write_bytes(build(recs, base))
        print('wrote', a[3])
    elif cmd == 'decode':
        raw = Path(a[1]).read_bytes()
        ok, recs = decode(raw)
        print('checksum', 'OK' if ok else 'FAIL')
        for name, present in status(descramble(raw[4:])):
            print(f'  {name:28s} {"present" if present else "missing (the factory app skips it)"}')
        show(recs)
    else:
        if cmd == 'ram2cal':
            recs, out = ram_recs(Path(a[1]).read_bytes()), a[2]
        elif cmd == 'json2cal':
            recs, out = json.loads(Path(a[1]).read_text()), a[2]
        elif cmd == 'defaults':
            recs, out = [[(DEF_DAC[v], 0x27EF, DEF_GAIN[v]) for v in range(12)] for _ in range(2)], a[1]
        else:
            sys.exit(__doc__)
        show(recs)
        Path(out).write_bytes(build(recs))
        print('wrote', out)


if __name__ == '__main__':
    main(sys.argv[1:])
