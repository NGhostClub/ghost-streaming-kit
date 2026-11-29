#!/usr/bin/env python3
"""Analyze a spike output: duration, frame counts, timestamp gaps/overlaps, A/V drift. usage: analyze.py out.ts"""
import subprocess, sys

def packets(path, sel):
    out = subprocess.check_output(["ffprobe", "-v", "error", "-select_streams", sel, "-show_entries",
                                   "packet=pts_time,duration_time", "-of", "csv=p=0", path], text=True)
    rows = []
    for line in out.splitlines():
        p = line.split(",")
        if p[0] not in ("", "N/A"):
            rows.append((float(p[0]), float(p[1]) if len(p) > 1 and p[1] not in ("", "N/A") else 0.0))
    return sorted(rows)

def report(name, rows, nominal):
    gaps = [(rows[i][0], rows[i + 1][0] - rows[i][0]) for i in range(len(rows) - 1)]
    bad = [(round(t, 3), round(d, 3)) for t, d in gaps if abs(d - nominal) > nominal * 0.5]
    end = rows[-1][0] + rows[-1][1]
    print(f"{name}: packets={len(rows)} first={rows[0][0]:.3f} last_end={end:.3f} span={end - rows[0][0]:.3f}s "
          f"nominal_step={nominal * 1000:.1f}ms irregular_steps={len(bad)}")
    for t, d in bad[:8]:
        print(f"   at {t}s step={d * 1000:.1f} ms")
    return rows[0][0], end

v = packets(sys.argv[1], "v:0")
a = packets(sys.argv[1], "a:0")
vs, ve = report("video", v, 1 / 30)
as_, ae = report("audio", a, 1024 / 48000)
print(f"A/V: start offset={(as_ - vs) * 1000:.1f} ms, end offset={(ae - ve) * 1000:.1f} ms")
