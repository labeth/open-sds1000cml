#!/usr/bin/env python3
"""python3 -m unittest discover -s tools: the calibration file tool on small dumps."""
import contextlib
import io
import json
import struct
import tempfile
import unittest
from pathlib import Path

import sds_calfile as cal

TABLE = b''.join(struct.pack('<hxxfhxxfhh', 100 + i, 1.5, 7, 0.0, 0, 0) for i in range(24))


# TRLC-LINKS: REQ-SDS-016
def run(*args):
    with contextlib.redirect_stdout(io.StringIO()):
        cal.main([str(a) for a in args])


class CalFile(unittest.TestCase):
    # TRLC-LINKS: REQ-SDS-016
    def setUp(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        self.dir = Path(d.name)

    # TRLC-LINKS: REQ-SDS-016
    def build(self, amap, segs, *more):
        (self.dir / 'map.json').write_text(json.dumps(amap))
        args = []
        for i, (addr, data) in enumerate(segs):
            (self.dir / f'{i}.bin').write_bytes(data)
            args.append(f'{addr:x}={self.dir / f"{i}.bin"}')
        run('mem2cal', self.dir / 'out.dat', *args, '--map', self.dir / 'map.json', *more)
        return cal.descramble((self.dir / 'out.dat').read_bytes()[4:])

    # A section the own map does not name is not read at another firmware's address.
    # TRLC-LINKS: REQ-SDS-016
    def test_own_map_is_the_whole_map(self):
        trims = cal.CML_PLUS_MAP['gain_trim']
        p = self.build({'cal_table': '0x1000'}, [(0x1000, TABLE), (trims, b'\xaa' * 0x60)])
        self.assertTrue(cal.guard(p, 0x5C0))
        self.assertFalse(cal.guard(p, 0x6F8), 'the trims were taken from a CML+ address')

    # TRLC-LINKS: REQ-SDS-016
    def test_a_misspelt_name_is_refused(self):
        with self.assertRaises(SystemExit):
            self.build({'cal_tabel': '0x1000'}, [(0x1000, TABLE)])

    # A section neither the dumps nor the base has gets no valid mark.
    # TRLC-LINKS: REQ-SDS-016
    def test_base_without_a_section_marks_none(self):
        base = self.dir / 'base.dat'
        base.write_bytes(cal.seal(bytearray(cal.PAYLOAD)))
        p = self.build({'cal_table': '0x1000'}, [(0x1000, TABLE)], '--base', base)
        self.assertFalse(cal.guard(p, 0x694), 'the EXT trigger is zero and marked valid')
        self.assertFalse(cal.guard(p, 0x5C0), 'the lane offsets are zero and marked valid')
        whole = bytearray(cal.PAYLOAD)
        for off in (0x5C0, 0x694):
            struct.pack_into('<I', whole, off, cal.GUARD)
        base.write_bytes(cal.seal(whole))
        p = self.build({'cal_table': '0x1000'}, [(0x1000, TABLE)], '--base', base)
        self.assertTrue(cal.guard(p, 0x694) and cal.guard(p, 0x5C0))
        self.assertEqual(struct.unpack_from('<h', p, 0)[0], 100)


if __name__ == '__main__':
    unittest.main()
