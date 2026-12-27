#!/usr/bin/env python3
"""The soundtrack of the Valkyrie video: an original upbeat track, made from scratch here
(no samples), 120 beats per minute, so one beat is exactly 15 frames at 30 fps.

  python music.py OUT.wav      (needs numpy and scipy)
"""
import sys
import numpy as np
from scipy.signal import butter, sosfilt, fftconvolve
from scipy.io import wavfile

SR, BEAT, BARS = 48000, 0.5, 16
TOTAL = BARS * 4 * BEAT + 2.0
N = int(TOTAL * SR)
rng = np.random.default_rng(7)
dry, wet = np.zeros((N, 2)), np.zeros((N, 2))
drums = np.zeros((N, 2))


def add(bus, at, x, gain=1.0, pan=0.0):
    i = int(round(at * SR))
    if i >= N:
        return
    x = x[:N - i]
    bus[i:i + len(x), 0] += x * gain * np.cos((pan + 1) * np.pi / 4) * 1.414
    bus[i:i + len(x), 1] += x * gain * np.sin((pan + 1) * np.pi / 4) * 1.414


def t_(d):
    return np.arange(int(d * SR)) / SR


def filt(x, kind, f, order=2):
    return sosfilt(butter(order, f, kind, fs=SR, output="sos"), x)


def hz(m):
    return 440 * 2 ** ((m - 69) / 12)


def saw(f, t, phase=0.0):  # band-limited enough: summed harmonics below 15 kHz
    out = np.zeros_like(t)
    for k in range(1, min(40, int(15000 / f)) + 1):
        out += np.sin(2 * np.pi * k * f * t + k * phase) / k
    return out * 0.6


def env(t, a, d):
    return np.minimum(t / a, 1) * np.exp(-np.maximum(t - a, 0) / d)


# ------------------------------------------------------------------ drums ---
def kick():
    t = t_(0.42)
    body = np.sin(2 * np.pi * (48 * t + 150 * 0.032 * (1 - np.exp(-t / 0.032)))) * np.exp(-t / 0.16)
    click = filt(rng.standard_normal(len(t)), "highpass", 3000) * np.exp(-t / 0.004) * 0.25
    return np.tanh((body + click) * 1.6) * np.minimum((0.42 - t) / 0.02, 1)


def clap():
    t = t_(0.32)
    n = filt(rng.standard_normal(len(t)), "bandpass", [900, 6500])
    e = sum(np.where(t >= d, np.exp(-(t - d) / 0.007), 0) for d in (0, 0.011, 0.022)) * 0.5 + np.where(t > 0.026, np.exp(-(t - 0.026) / 0.085), 0)
    return n * e * 0.8


def hat(open_=False):
    t = t_(0.24 if open_ else 0.06)
    return filt(rng.standard_normal(len(t)), "highpass", 8000, 4) * np.exp(-t / (0.085 if open_ else 0.016)) * np.minimum((t[-1] - t) / 0.004 + 1e-3, 1).clip(0, 1)


K, C, H, O = kick(), clap(), hat(), hat(True)
b = lambda bar, beat=0.0: (bar * 4 + beat) * BEAT
FULL = [x for x in range(2, 15) if x != 12]  # bar 12 is the break before the last lift

for bar in FULL:
    for q in range(4):
        add(drums, b(bar, q), K, 0.95)
        add(drums, b(bar, q + 0.5), O, 0.20, 0.15)
        for s in (0, 0.25, 0.75):
            add(drums, b(bar, q + s), H, 0.13 + 0.05 * rng.random(), -0.2)
    for q in (1, 3):
        add(drums, b(bar, q), C, 0.42)
        add(wet, b(bar, q), C, 0.10)
for bar in (0, 1):  # intro: ticking hats and heartbeat
    for s in np.arange(0, 4, 0.5):
        add(drums, b(bar, s), H, 0.10 + 0.02 * s * (bar + 1), 0.3)
    add(drums, b(bar), K, 0.55)
    add(drums, b(bar, 2), K, 0.45)
for start, bars in ((1, 1), (12, 1)):  # snare build
    for i, s in enumerate(np.concatenate([np.arange(0, 2, 0.5), np.arange(2, 3, 0.25), np.arange(3, 4, 0.125)])):
        add(drums, b(start, s), C, 0.05 + 0.30 * (s / 4) ** 1.5, 0.1 * (-1) ** i)

# ---------------------------------------------------------------- harmony ---
#  C        G/B      Am       F      (bass note, chord)
CHORDS = [(36, [60, 64, 67, 72]), (35, [59, 62, 67, 71]), (33, [60, 64, 69, 72]), (29, [57, 60, 65, 72])]
STAB = [0, 0.75, 1.5, 2.5, 3.0, 3.5]  # syncopated


def stab(notes, d=0.34, bright=5200):
    t = t_(d)
    out = np.zeros((len(t), 2))
    for m in notes:
        for det, pan in ((-0.10, -0.8), (-0.04, -0.3), (0.04, 0.3), (0.10, 0.8)):
            v = saw(hz(m + det), t, rng.random() * 6.28)
            out[:, 0] += v * np.cos((pan + 1) * np.pi / 4)
            out[:, 1] += v * np.sin((pan + 1) * np.pi / 4)
    e = env(t, 0.004, 0.13) * np.minimum((d - t) / 0.02, 1)
    return np.stack([filt(out[:, c], "lowpass", bright) for c in (0, 1)], 1) * e[:, None] / len(notes)


def add2(bus, at, x, g):
    i = int(round(at * SR)); x = x[:max(0, N - i)]
    bus[i:i + len(x)] += x * g


def pluck(m, d=0.42):
    t = t_(d); f = hz(m)
    x = np.sin(2 * np.pi * f * t + 2.2 * np.exp(-t / 0.05) * np.sin(2 * np.pi * 2 * f * t)) + 0.25 * np.sin(2 * np.pi * 3 * f * t) * np.exp(-t / 0.04)
    return x * env(t, 0.003, 0.15) * np.minimum((d - t) / 0.03, 1)


music, bass = np.zeros((N, 2)), np.zeros((N, 2))
for bar in range(16):
    root, ch = CHORDS[bar % 4]
    if bar in FULL:
        S = stab([m for m in ch], bright=3400 + 220 * bar)
        for s in STAB:
            add2(music, b(bar, s), S, 0.42); add2(wet, b(bar, s), S, 0.10)
        for s in np.arange(0, 4, 0.5):  # off-beat bass, an octave jump at the end of the bar
            m = root + (12 if s in (1.5, 3.5) else 0)
            t = t_(0.235)
            x = np.sin(2 * np.pi * hz(m) * t) + 0.35 * filt(saw(hz(m), t), "lowpass", 700)
            add(bass, b(bar, s), x * env(t, 0.004, 0.22) * np.minimum((0.235 - t) / 0.02, 1), 0.50)
    if bar < 2 or bar == 12:  # filtered pad under the quiet parts
        t = t_(2.0)
        pad = sum(saw(hz(m + d), t, rng.random() * 6) for m in ch for d in (-0.07, 0.07)) / 8
        for lo, hi in ((350, 1400),):
            x = filt(pad, "lowpass", lo if bar == 0 else hi)
            add(music, b(bar), x * np.minimum(t / 0.05, 1) * np.minimum((2.0 - t) / 0.05, 1), 0.55)
    # arpeggio: quiet in the intro, the hook from bar 4 on
    arp = [ch[0] + 12, ch[1] + 12, ch[2] + 12, ch[3] + 12]
    if bar < 2:
        for i, s in enumerate(np.arange(0, 4, 0.5)):
            p = pluck(arp[i % 4]); add(music, b(bar, s), p, 0.16, 0.4 * (-1) ** i); add(wet, b(bar, s), p, 0.12)

# The hook: a simple tune that sits on top (beat, note, length in beats)
HOOK = [[(0, 79), (0.75, 76), (1.5, 79), (2.5, 84), (3.5, 83)], [(0, 83), (0.75, 79), (1.5, 74), (2.5, 79), (3.5, 81)],
        [(0, 81), (0.75, 76), (1.5, 81), (2.5, 84), (3.5, 88)], [(0, 86), (0.75, 84), (1.5, 81), (2.5, 79), (3.5, 77)]]
for bar in list(range(4, 12)) + [13, 14]:
    for s, m in HOOK[bar % 4]:
        p = pluck(m, 0.55)
        add(music, b(bar, s), p, 0.30, 0.0); add(wet, b(bar, s), p, 0.16)
        add(music, b(bar, s) + 0.375, p, 0.09, 0.7); add(music, b(bar, s) + 0.75, p, 0.045, -0.7)
        if bar >= 8:
            add(music, b(bar, s), pluck(m + 12, 0.4), 0.10, -0.25)

# ------------------------------------------------- effects on the picture ---
def noise_sweep(d, up=True, lo=400, hi=9000):
    t = t_(d); n = rng.standard_normal(len(t)); out = np.zeros_like(n); k = 24
    seg = len(t) // k
    for i in range(k):
        r = (i + 0.5) / k; f = lo * (hi / lo) ** (r if up else 1 - r)
        w = filt(n, "bandpass", [f * 0.7, min(f * 1.4, 20000)])
        win = np.interp(np.arange(len(t)), [(i - 0.5) * seg, (i + 0.5) * seg, (i + 1.5) * seg], [0, 1, 0], 0, 0)
        out += w * win
    return out * ((t / d) ** 2 if up else np.exp(-t / (d * 0.3)))


def boom():
    t = t_(1.6)
    return np.sin(2 * np.pi * (36 * t + 60 * 0.06 * (1 - np.exp(-t / 0.06)))) * np.exp(-t / 0.42)


for bar in (2, 4, 8, 13):
    add(wet, b(bar), noise_sweep(1.4, False), 0.35); add(drums, b(bar), noise_sweep(1.4, False), 0.22); add(drums, b(bar), boom(), 0.45)
for bar, d, g in ((2, 2.0, 0.40), (4, 0.5, 0.22), (6, 0.5, 0.22), (8, 0.5, 0.25), (10, 0.5, 0.25), (13, 2.0, 0.40)):
    add(drums, b(bar) - d, noise_sweep(d), g)
for i in range(12):  # soft ticks: the dashboard cards landing (bar 4) and workflow nodes (bar 8)
    add(music, b(4) + i * BEAT / 4, pluck(84 + [0, 4, 7, 12][i % 4], 0.12), 0.05, -0.6 + 0.1 * i)

# the ending: one last chord that rings
end = b(15)
add(drums, end, K, 1.0); add(drums, end, boom(), 0.55); add(drums, end, C, 0.4); add(drums, end, noise_sweep(1.8, False), 0.25)
t = t_(3.6)
for m in (36, 48, 60, 64, 67, 72, 76, 79):
    x = sum(saw(hz(m + d), t, rng.random() * 6) for d in (-0.06, 0.06)) if m > 50 else np.sin(2 * np.pi * hz(m) * t) * 2.2
    x = filt(x, "lowpass", 3800) * env(t, 0.004, 1.0) * np.minimum((3.6 - t) / 0.4, 1).clip(0, 1)
    add(music, end, x, 0.10, (m % 5 - 2) * 0.25); add(wet, end, x, 0.05, 0)
for i, m in enumerate((84, 88, 91, 96)):
    add(music, end + i * 0.125, pluck(m, 0.9), 0.20, 0.3 * (-1) ** i); add(wet, end + i * 0.125, pluck(m, 0.9), 0.18)

# -------------------------------------------------------------------- mix ---
duck = np.ones(N)  # the kick pushes the music down: the "pumping" feel
for bar in FULL:
    for q in range(4):
        i = int(b(bar, q) * SR); L = int(0.30 * SR)
        duck[i:i + L] = np.minimum(duck[i:i + L], 0.32 + 0.68 * (np.arange(L) / L) ** 0.8)
ir_t = t_(1.5)
ir = np.stack([filt(rng.standard_normal(len(ir_t)), "bandpass", [300, 7000]) * np.exp(-ir_t / 0.32) for _ in (0, 1)], 1)
ir /= np.sqrt((ir ** 2).sum(0))
rev = np.stack([fftconvolve(wet[:, c], ir[:, c])[:N] for c in (0, 1)], 1)
mix = drums * 0.85 + (music * 0.95 + bass * 0.95 + rev * 0.8) * duck[:, None]
mix = np.stack([filt(mix[:, c], "highpass", 28) for c in (0, 1)], 1)
mix = np.tanh(mix / np.percentile(np.abs(mix), 99.7) * 0.95)
mix[-int(0.5 * SR):] *= np.linspace(1, 0, int(0.5 * SR))[:, None]
wavfile.write(sys.argv[1], SR, (mix * 0.89 * 32767).astype(np.int16))
