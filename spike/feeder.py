#!/usr/bin/env python3
"""Throwaway spike for ADR-0004: decoder ffmpeg per item -> raw pipes -> one long-lived NVENC encoder.

usage: feeder.py playlist.json OUT [--skip-after SECONDS]
  OUT: file path (mpegts) or srt:// URL
Control: write "skip" into ~/spike/cmd to skip the current item.
"""
import fcntl, json, math, os, queue, subprocess, sys, threading, time

W, H, FPS = 1920, 1080, 30
AR, CH = 48000, 2
VFRAME = W * H * 3 // 2          # yuv420p
ASAMPLE = 2 * CH                 # s16le stereo
PREWARM = 3.0
BASE = os.path.expanduser("~/spike")
VFIFO, AFIFO = f"{BASE}/v.fifo", f"{BASE}/a.fifo"
OVERLAY = f"{BASE}/overlay.txt"
CMD = f"{BASE}/cmd"
FONT = "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"
T0 = time.monotonic()


def log(msg):
    print(f"[{time.monotonic() - T0:7.2f}] {msg}", flush=True)


def probe_duration(path):
    out = subprocess.check_output(["ffprobe", "-v", "error", "-show_entries", "format=duration",
                                   "-of", "csv=p=0", os.path.join(BASE, path)])
    return float(out)


def set_overlay(text):
    tmp = OVERLAY + ".tmp"
    with open(tmp, "w") as f:
        f.write(text)
    os.replace(tmp, OVERLAY)  # atomic, drawtext reload never sees a partial file


def start_decoder(it):
    src = os.path.join(BASE, it["file"])
    vf = (f"scale={W}:{H}:force_original_aspect_ratio=decrease,"
          f"pad={W}:{H}:(ow-iw)/2:(oh-ih)/2,setsar=1,fps={FPS}")
    if it.get("sub"):
        vf = f"subtitles={src}:si=0," + vf
    af = (f"loudnorm=I=-16:TP=-1.5:LRA=11,aresample={AR},"
          f"aformat=sample_fmts=s16:channel_layouts=stereo,apad")
    r, w = os.pipe()
    fcntl.fcntl(r, 1031, 1 << 20)  # F_SETPIPE_SZ
    cmd = ["ffmpeg", "-hide_banner", "-loglevel", "error", "-nostdin",
           "-ss", str(it["ss"]), "-i", src,
           "-t", f"{it['D']:.6f}", "-map", "0:v:0", "-vf", vf, "-pix_fmt", "yuv420p",
           "-f", "rawvideo", "pipe:1",
           "-t", f"{it['D']:.6f}", "-map", f"0:a:{it['audio']}", "-af", af,
           "-f", "s16le", "-ac", str(CH), "-ar", str(AR), f"pipe:{w}"]
    p = subprocess.Popen(cmd, stdout=subprocess.PIPE, pass_fds=[w], bufsize=0)
    fcntl.fcntl(p.stdout.fileno(), 1031, 1 << 20)
    os.close(w)
    return p, os.fdopen(r, "rb", buffering=0)


def read_exact(f, n):
    chunks, got = [], 0
    while got < n:
        b = f.read(n - got)
        if not b:
            break
        chunks.append(b)
        got += len(b)
    return b"".join(chunks)


def main():
    playlist = json.load(open(sys.argv[1]))
    out = sys.argv[2]
    skip_after = float(sys.argv[sys.argv.index("--skip-after") + 1]) if "--skip-after" in sys.argv else None
    n = len(playlist)
    for it in playlist:
        it.setdefault("ss", 0)
        dur = probe_duration(it["file"]) - it["ss"]
        it["D"] = math.floor(dur * FPS) / FPS
    log("playlist: " + ", ".join(f"{it['name']} {it['D']:.2f}s" for it in playlist))

    for p in (VFIFO, AFIFO):
        if os.path.exists(p):
            os.remove(p)
        os.mkfifo(p)
    set_overlay("starting")
    enc_cmd = ["ffmpeg", "-hide_banner", "-loglevel", "info", "-y",
               "-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", f"{W}x{H}", "-framerate", str(FPS), "-re",
               "-probesize", "32", "-analyzeduration", "0", "-i", VFIFO,
               "-f", "s16le", "-ar", str(AR), "-ac", str(CH), "-re",
               "-probesize", "32", "-analyzeduration", "0", "-i", AFIFO,
               "-vf", f"drawtext=fontfile={FONT}:textfile={OVERLAY}:reload=1:expansion=none:x=40:y=40:fontsize=44:"
                      f"fontcolor=white:box=1:boxcolor=black@0.6:boxborderw=12",
               "-c:v", "h264_nvenc", "-preset", "p4", "-rc", "cbr", "-b:v", "6M", "-maxrate", "6M",
               "-bufsize", "12M", "-g", str(FPS * 2), "-profile:v", "high",
               "-c:a", "aac", "-b:a", "160k"]
    if out.startswith("srt://"):
        enc_cmd += ["-f", "mpegts", out]
    else:
        enc_cmd += ["-f", "mpegts", out]
    enc_log = open(f"{BASE}/encoder.log", "w")
    enc = subprocess.Popen(enc_cmd, stderr=enc_log)
    log(f"encoder started pid={enc.pid}")
    # O_RDWR: opening a FIFO write-only blocks until the reader opens it, and the encoder
    # probes input 0 (needs data) before it opens input 1 -> deadlock
    vout = os.fdopen(os.open(VFIFO, os.O_RDWR), "wb", buffering=0)
    aout = os.fdopen(os.open(AFIFO, os.O_RDWR), "wb", buffering=0)
    log("fifos open")

    decoders = [None] * n
    ready = [threading.Event() for _ in range(n)]
    starts = [None] * n
    skip_evt = [threading.Event() for _ in range(n)]
    cur = {"i": 0, "dec": None}
    counts = {"v": 0, "a": 0}
    lock = threading.Lock()
    black = b"\x10" * (W * H) + b"\x80" * (W * H // 2)

    def spawn(i):
        decoders[i] = start_decoder(playlist[i])
        log(f"decoder {i} spawned ({playlist[i]['name']})")
        ready[i].set()

    # Reader threads drain each decoder into a bounded queue (~3 s) so the two decoder pipes
    # never wait on each other; writer threads feed the encoder FIFOs at the encoder's pace.
    qv = queue.Queue(maxsize=90)
    qa = queue.Queue(maxsize=90)
    skipping = {"i": None}
    seen = {}

    def reader(kind):
        q = qv if kind == "v" else qa
        unit = VFRAME if kind == "v" else ASAMPLE * AR // FPS   # one video frame of audio
        align = VFRAME if kind == "v" else ASAMPLE
        for i in range(n):
            ready[i].wait()
            p, apipe = decoders[i]
            src = p.stdout if kind == "v" else apipe
            while True:
                b = read_exact(src, unit)
                b = b[: len(b) // align * align]
                if not b:
                    break
                if not seen.get((kind, i)):
                    seen[(kind, i)] = True
                    log(f"reader {kind} item {i}: first chunk")
                q.put(b)
            q.put(i)  # end-of-item marker
        q.put(None)

    def start_item(i):
        starts[i] = time.monotonic()
        cur.update(i=i, dec=decoders[i][0])
        log(f"item {i} start: {playlist[i]['name']}")
        set_overlay(f"NOW: {playlist[i]['name']}")

    target = [it["D"] for it in playlist]   # seconds each stream must reach per item (set to the cut on skip)

    def writer(kind):
        # Two independent writers: a barrier between them deadlocked after a skip (the encoder
        # stops reading audio while it waits for video). Each pads its own stream to target[i].
        q, dst = (qv, vout) if kind == "v" else (qa, aout)
        unit, rate = (VFRAME, FPS) if kind == "v" else (ASAMPLE, AR)
        if kind == "v":
            ready[0].wait()
            start_item(0)
        item, written = 0, 0
        while True:
            b = q.get()
            if b is None:
                break
            if isinstance(b, int):
                short = round(target[b] * rate) - written // unit
                if short > 0:
                    dst.write((black if kind == "v" else b"\x00" * unit) * short)
                    log(f"pad {kind} item {b}: +{short} units ({short / rate * 1000:.0f} ms)")
                if kind == "v":
                    log(f"item {b} video end")
                item, written = b + 1, 0
                counts[kind] = 0
                if kind == "v" and item < n:
                    ready[item].wait()
                    start_item(item)
                continue
            if skipping["i"] == item:
                continue  # drop what is left of a skipped item
            if not seen.get(("w", kind, item)):
                seen[("w", kind, item)] = True
                log(f"writer {kind} item {item}: first write")
            dst.write(b)
            written += len(b)
            counts[kind] = written

    def prewarm():
        spawn(0)
        for i in range(n - 1):
            while starts[i] is None:
                time.sleep(0.05)
            wait = starts[i] + playlist[i]["D"] - PREWARM - time.monotonic()
            skip_evt[i].wait(timeout=max(wait, 0))   # a skip spawns the next decoder at once (cold)
            spawn(i + 1)

    def overlay_loop():
        while enc.poll() is None:
            i = cur["i"]
            if starts[i] is not None:
                el = time.monotonic() - starts[i]
                set_overlay(f"NOW: {playlist[i]['name']}   {el:5.1f}s / {playlist[i]['D']:.0f}s\nskip chance 64%")
            if os.path.exists(CMD):
                if open(CMD).read().strip() == "skip" and cur["dec"]:
                    log("SKIP requested")
                    cut = max(counts["v"] / VFRAME / FPS, counts["a"] / ASAMPLE / AR)
                    target[cur["i"]] = cut
                    log(f"skip cut at {cut:.3f}s (v={counts['v'] / VFRAME / FPS:.3f} a={counts['a'] / ASAMPLE / AR:.3f})")
                    skipping["i"] = cur["i"]
                    skip_evt[cur["i"]].set()
                    cur["dec"].kill()
                os.remove(CMD)
            if skip_after is not None and starts[0] is not None and \
                    time.monotonic() - starts[0] > skip_after and not getattr(overlay_loop, "done", False):
                overlay_loop.done = True
                open(CMD, "w").write("skip")
            time.sleep(0.5)

    threads = [threading.Thread(target=prewarm, daemon=True),
               threading.Thread(target=overlay_loop, daemon=True),
               threading.Thread(target=reader, args=("v",), daemon=True),
               threading.Thread(target=reader, args=("a",), daemon=True),
               threading.Thread(target=writer, args=("v",)),
               threading.Thread(target=writer, args=("a",))]
    for t in threads:
        t.start()
    for t in threads[4:]:
        t.join()
    vout.close()
    aout.close()
    log("all items done, closing fifos")
    enc.wait(timeout=30)
    log(f"encoder exit rc={enc.returncode}")


if __name__ == "__main__":
    main()
