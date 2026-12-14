#!/usr/bin/env python3
"""SDS1000CML+ calibration.dat helper (format per open-sds1000cml specs/10-calibration.md).

  decode  calibration.dat               -> print checksum status and the 24 Block-A records
  patch   orig.dat ramdump.bin out.dat  -> copy orig.dat with its Block A replaced by a 480-byte dump
                                           of the factory app's in-RAM cal table (2 ch x 12 x 20 B)
  ram2cal ramdump.bin out.dat           -> build a calibration.dat from that dump alone
  json2cal records.json out.dat         -> build from JSON [[ [gaindac, zero, gain], x12 ] x2]
  defaults out.dat                      -> build a file holding the firmware's compiled defaults

File: u32 LE word0 checksum + 0xabc scrambled payload. Accepted iff (sum(payload bytes)+word0)==0
mod 2^32. Descramble = reverse, NOT back half, NOT triangular indices (1,3,6,10,...).
Block A: 24 records x 8 B at descrambled byte 0: i16 gainDAC, i16 offset-zero, f32 gain.
patch keeps everything else in orig.dat: the 0xdcba block guards, Block B and the tail region.
ram2cal, json2cal and defaults write only Block A and leave the rest of the payload zero, without
those guards; a firmware that checks them ignores such a file, so prefer patch on a unit's own file.
"""
import json, struct, sys

FILE_SIZE, PAYLOAD = 0xAC0, 0xABC
DEF_DAC = [0xE6, 0xA8, 0x94, 0x5E, 0x45, 0x20, 0x10, 0x08, 0x0D, 0x1C, 0x48, 0x05]
DEF_GAIN = [19.190, 8.845, 3.801, 1.841, 0.936, 16.495, 8.547, 4.206, 1.719, 0.902, 0.426, 0.169]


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
def build(recs, base=None):
    p = bytearray(PAYLOAD) if base is None else descramble(base[4:])
    for ch in range(2):
        for vd in range(12):
            dac, zero, gain = recs[ch][vd]
            struct.pack_into('<hhf', p, (ch * 12 + vd) * 8, int(dac), int(zero), float(gain))
    s = scramble(p)
    word0 = (-sum(s)) & 0xFFFFFFFF
    return struct.pack('<I', word0) + bytes(s)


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


if __name__ == '__main__':
    a = sys.argv[1:]
    if not a:
        sys.exit(__doc__)
    cmd = a[0]
    if cmd == 'patch':
        base = open(a[1], 'rb').read()
        ok, _ = decode(base)
        if not ok:
            sys.exit(f'{a[1]}: checksum FAIL; patch needs an intact original')
        recs = ram_recs(open(a[2], 'rb').read())
        show(recs)
        open(a[3], 'wb').write(build(recs, base))
        print('wrote', a[3])
    elif cmd == 'decode':
        ok, recs = decode(open(a[1], 'rb').read())
        print('checksum', 'OK' if ok else 'FAIL'); show(recs)
    else:
        if cmd == 'ram2cal':
            recs, out = ram_recs(open(a[1], 'rb').read()), a[2]
        elif cmd == 'json2cal':
            recs, out = json.load(open(a[1])), a[2]
        elif cmd == 'defaults':
            recs, out = [[(DEF_DAC[v], 0x27EF, DEF_GAIN[v]) for v in range(12)] for _ in range(2)], a[1]
        else:
            sys.exit(__doc__)
        show(recs)
        open(out, 'wb').write(build(recs))
        print('wrote', out)
