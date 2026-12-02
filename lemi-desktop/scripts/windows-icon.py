#!/usr/bin/env python3
"""
生成 Windows 客户端的程序图标 lemi-desktop/windows/Lemi/Resources/Lemi.ico。

图形与网页版的 lemi-console/public/favicon.svg 相同（64×64 视图框：深色圆角方块 + 柠檬黄绿的数据库圆柱），
这里不依赖任何第三方库：按有向距离逐像素算覆盖率（抗锯齿），16–64 像素各尺寸单独渲染，写成 ICO
（256 用 PNG 压缩，其余用 32 位 BMP，老的资源管理器与托盘也认）。改了 favicon.svg 时同步改下面的形状并重新运行：

    python3 lemi-desktop/scripts/windows-icon.py
"""
import math
import os
import struct
import sys
import zlib

BG = (0x1B, 0x1F, 0x24)
FG = (0xC6, 0xE0, 0x4A)
STROKE = 4.0          # favicon.svg 里的 stroke-width
RADIUS = 14.0         # 圆角方块的 rx
SIZES = [16, 20, 24, 32, 40, 48, 64, 128, 256]


def cubic(p0, p1, p2, p3, n=32):
    pts = []
    for i in range(1, n + 1):
        t = i / n
        a = (1 - t) ** 3
        b = 3 * (1 - t) ** 2 * t
        c = 3 * (1 - t) * t * t
        d = t ** 3
        pts.append((a * p0[0] + b * p1[0] + c * p2[0] + d * p3[0], a * p0[1] + b * p1[1] + c * p2[1] + d * p3[1]))
    return pts


def polylines():
    """favicon.svg 的三条描边，展开成折线"""
    lines = []
    # <ellipse cx="32" cy="18" rx="16" ry="6"/>
    ell = [(32 + 16 * math.cos(2 * math.pi * i / 96), 18 + 6 * math.sin(2 * math.pi * i / 96)) for i in range(97)]
    lines.append(ell)
    # <path d="M16 18v28c0 3.3 7.2 6 16 6s16-2.7 16-6V18"/>
    p = [(16, 18), (16, 46)]
    p += cubic((16, 46), (16, 49.3), (23.2, 52), (32, 52))
    p += cubic((32, 52), (40.8, 52), (48, 49.3), (48, 46))
    p += [(48, 18)]
    lines.append(p)
    # <path d="M16 32c0 3.3 7.2 6 16 6s16-2.7 16-6"/>
    q = [(16, 32)]
    q += cubic((16, 32), (16, 35.3), (23.2, 38), (32, 38))
    q += cubic((32, 38), (40.8, 38), (48, 35.3), (48, 32))
    lines.append(q)
    segs = []
    for line in lines:
        for i in range(len(line) - 1):
            segs.append((line[i], line[i + 1]))
    return segs


SEGS = polylines()


def seg_dist(px, py, a, b):
    ax, ay = a
    bx, by = b
    dx, dy = bx - ax, by - ay
    l2 = dx * dx + dy * dy
    t = 0.0 if l2 == 0 else max(0.0, min(1.0, ((px - ax) * dx + (py - ay) * dy) / l2))
    cx, cy = ax + t * dx - px, ay + t * dy - py
    return math.sqrt(cx * cx + cy * cy)


def round_rect_sd(px, py):
    """到圆角方块 (0,0)-(64,64)、半径 RADIUS 的有向距离（里面为负）"""
    qx = abs(px - 32) - (32 - RADIUS)
    qy = abs(py - 32) - (32 - RADIUS)
    ox, oy = max(qx, 0.0), max(qy, 0.0)
    return math.sqrt(ox * ox + oy * oy) + min(max(qx, qy), 0.0) - RADIUS


def render(size):
    """返回 size×size 的 RGBA（非预乘）字节，从上到下"""
    u = 64.0 / size                      # 一个像素在 64 坐标系里的边长
    half = STROKE / 2
    # 小尺寸把描边加粗到至少 1.2 像素，16/20 像素下才不发虚
    half = max(half, 0.6 * u)
    out = bytearray()
    for y in range(size):
        py = (y + 0.5) * u
        for x in range(size):
            px = (x + 0.5) * u
            a1 = min(1.0, max(0.0, 0.5 - round_rect_sd(px, py) / u))
            d = min(seg_dist(px, py, a, b) for a, b in SEGS)
            a2 = min(1.0, max(0.0, (half - d) / u + 0.5)) * a1
            alpha = a2 + a1 * (1 - a2)
            if alpha <= 0:
                out += b"\0\0\0\0"
                continue
            rgb = [round((FG[i] * a2 + BG[i] * a1 * (1 - a2)) / alpha) for i in range(3)]
            out += bytes(rgb) + bytes([round(alpha * 255)])
    return bytes(out)


def png(size, rgba):
    raw = b"".join(b"\0" + rgba[y * size * 4:(y + 1) * size * 4] for y in range(size))

    def chunk(t, d):
        return struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)

    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 6, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b"")


def bmp(size, rgba):
    header = struct.pack("<IiiHHIIiiII", 40, size, size * 2, 1, 32, 0, 0, 0, 0, 0, 0)
    rows = []
    for y in range(size - 1, -1, -1):  # BMP 从下往上
        row = bytearray()
        for x in range(size):
            i = (y * size + x) * 4
            r, g, b, a = rgba[i:i + 4]
            row += bytes([b, g, r, a])
        rows.append(bytes(row))
    mask_row = b"\0" * (((size + 31) // 32) * 4)
    return header + b"".join(rows) + mask_row * size


def main():
    root = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    dest = os.path.join(root, "lemi-desktop", "windows", "Lemi", "Resources", "Lemi.ico")
    images = []
    for s in SIZES:
        rgba = render(s)
        images.append((s, png(s, rgba) if s >= 256 else bmp(s, rgba)))
        print("  %d×%d" % (s, s), file=sys.stderr)
    offset = 6 + 16 * len(images)
    head = struct.pack("<HHH", 0, 1, len(images))
    entries = b""
    for s, data in images:
        entries += struct.pack("<BBBBHHII", s % 256, s % 256, 0, 0, 1, 32, len(data), offset)
        offset += len(data)
    os.makedirs(os.path.dirname(dest), exist_ok=True)
    with open(dest, "wb") as f:
        f.write(head + entries + b"".join(d for _, d in images))
    print("写入 " + dest)


if __name__ == "__main__":
    main()
