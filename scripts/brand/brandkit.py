"""品牌图标工具：读主图标 SVG（1024 视图框，只用 rect / circle / path(M L Q Z) / g 的 translate·rotate·scale），
拍平成多边形与折线，再输出各端需要的形式：

- SVG（满幅圆角底、透明底图形、iOS 满幅方底、64 视图框 favicon）
- Android 自适应图标前景 VectorDrawable（图形缩进安全区）
- C# WPF DrawingContext、Rust cairo 的绘制代码（运行时现画同一个图形）

只依赖 Python 标准库。
"""
import math
import re
import xml.etree.ElementTree as ET

NS = '{http://www.w3.org/2000/svg}'


# ---------------------------------------------------------------- 仿射变换

def mat_mul(a, b):
    return (a[0] * b[0] + a[2] * b[1], a[1] * b[0] + a[3] * b[1],
            a[0] * b[2] + a[2] * b[3], a[1] * b[2] + a[3] * b[3],
            a[0] * b[4] + a[2] * b[5] + a[4], a[1] * b[4] + a[3] * b[5] + a[5])


IDENT = (1, 0, 0, 1, 0, 0)


def parse_transform(s):
    m = IDENT
    for name, args in re.findall(r'(\w+)\(([^)]*)\)', s or ''):
        v = [float(x) for x in re.split(r'[ ,]+', args.strip()) if x]
        if name == 'translate':
            t = (1, 0, 0, 1, v[0], v[1] if len(v) > 1 else 0)
        elif name == 'scale':
            sx = v[0]
            sy = v[1] if len(v) > 1 else sx
            t = (sx, 0, 0, sy, 0, 0)
        elif name == 'rotate':
            a = math.radians(v[0])
            c, s_ = math.cos(a), math.sin(a)
            t = (c, s_, -s_, c, 0, 0)
            if len(v) == 3:
                t = mat_mul(mat_mul((1, 0, 0, 1, v[1], v[2]), t), (1, 0, 0, 1, -v[1], -v[2]))
        else:
            raise ValueError(f'不支持的变换 {name}')
        m = mat_mul(m, t)
    return m


def apply(m, p):
    return (m[0] * p[0] + m[2] * p[1] + m[4], m[1] * p[0] + m[3] * p[1] + m[5])


def scale_of(m):
    return math.sqrt(abs(m[0] * m[3] - m[1] * m[2]))


# ---------------------------------------------------------------- 图元

class Prim:
    """一个图元：points（绝对坐标），closed，fill（颜色或 None），stroke（颜色或 None），width，cap，join"""

    def __init__(self, points, closed, fill=None, stroke=None, width=0, cap='butt', join='miter'):
        self.points, self.closed, self.fill, self.stroke = points, closed, fill, stroke
        self.width, self.cap, self.join = width, cap, join


def rounded_rect(x, y, w, h, r, n=10):
    r = min(r, w / 2, h / 2)
    pts = []
    for cx, cy, a0 in ((x + w - r, y + r, -90), (x + w - r, y + h - r, 0), (x + r, y + h - r, 90), (x + r, y + r, 180)):
        for i in range(n + 1):
            a = math.radians(a0 + 90 * i / n)
            pts.append((cx + r * math.cos(a), cy + r * math.sin(a)))
    return pts


def parse_path(d):
    toks = re.findall(r'[MLQZmlqz]|-?[\d.]+(?:e-?\d+)?', d)
    subs, cur, i, cmd = [], [], 0, None
    pos = (0, 0)

    def num():
        nonlocal i
        v = float(toks[i])
        i += 1
        return v
    while i < len(toks):
        t = toks[i]
        if t.isalpha():
            cmd = t
            i += 1
            if cmd in 'Zz':
                subs.append((cur, True))
                cur = []
                continue
        if cmd == 'M':
            if cur:
                subs.append((cur, False))
            pos = (num(), num())
            cur = [pos]
            cmd = 'L'
        elif cmd == 'L':
            pos = (num(), num())
            cur.append(pos)
        elif cmd == 'Q':
            c = (num(), num())
            e = (num(), num())
            p0 = pos
            for k in range(1, 13):
                tt = k / 12
                u = 1 - tt
                cur.append((u * u * p0[0] + 2 * u * tt * c[0] + tt * tt * e[0], u * u * p0[1] + 2 * u * tt * c[1] + tt * tt * e[1]))
            pos = e
        else:
            raise ValueError(f'不支持的路径命令 {cmd}')
    if cur:
        subs.append((cur, False))
    return subs


def load(svg_path):
    """读主图标，返回 (背景图元或 None, 图形图元列表)。第一个 width=1024 的 rect 当背景。"""
    root = ET.parse(svg_path).getroot()
    bg, prims = None, []

    def walk(el, m):
        for ch in el:
            tag = ch.tag.replace(NS, '')
            mm = mat_mul(m, parse_transform(ch.get('transform')))
            fill = ch.get('fill')
            fill = None if fill in (None, 'none') else fill
            stroke = ch.get('stroke')
            stroke = None if stroke in (None, 'none') else stroke
            width = float(ch.get('stroke-width', 0)) * scale_of(mm)
            cap = ch.get('stroke-linecap', 'butt')
            join = ch.get('stroke-linejoin', 'miter')
            if tag == 'g':
                walk(ch, mm)
                continue
            if tag == 'rect':
                x, y = float(ch.get('x', 0)), float(ch.get('y', 0))
                w, h = float(ch.get('width')), float(ch.get('height'))
                rx = float(ch.get('rx', 0))
                pts = rounded_rect(x, y, w, h, rx) if rx else [(x, y), (x + w, y), (x + w, y + h), (x, y + h)]
                p = Prim([apply(mm, q) for q in pts], True, fill, stroke, width, cap, join)
                nonlocal bg
                if bg is None and w == 1024 and h == 1024:
                    bg = p
                else:
                    prims.append(p)
            elif tag == 'circle':
                cx, cy, r = float(ch.get('cx')), float(ch.get('cy')), float(ch.get('r'))
                pts = [(cx + r * math.cos(2 * math.pi * k / 96), cy + r * math.sin(2 * math.pi * k / 96)) for k in range(96)]
                prims.append(Prim([apply(mm, q) for q in pts], True, fill, stroke, width, cap, join))
            elif tag == 'path':
                for pts, closed in parse_path(ch.get('d')):
                    prims.append(Prim([apply(mm, q) for q in pts], closed, fill, stroke, width, cap, join))
    walk(root, IDENT)
    return bg, prims


# ---------------------------------------------------------------- 简化

def rdp(pts, eps):
    if len(pts) < 3:
        return pts
    (x1, y1), (x2, y2) = pts[0], pts[-1]
    dx, dy = x2 - x1, y2 - y1
    L = math.hypot(dx, dy) or 1e-9
    dmax, idx = 0, 0
    for i in range(1, len(pts) - 1):
        d = abs(dy * pts[i][0] - dx * pts[i][1] + x2 * y1 - y2 * x1) / L
        if d > dmax:
            dmax, idx = d, i
    if dmax > eps:
        return rdp(pts[:idx + 1], eps)[:-1] + rdp(pts[idx:], eps)
    return [pts[0], pts[-1]]


def simplified(p, eps=0.6):
    pts = p.points
    if p.closed and len(pts) > 3:
        # 闭合：从离起点最远的点分成两段分别简化（整圈首尾同点时直线退化）
        far = max(range(len(pts)), key=lambda i: (pts[i][0] - pts[0][0]) ** 2 + (pts[i][1] - pts[0][1]) ** 2)
        pts = rdp(pts[:far + 1], eps)[:-1] + rdp(pts[far:] + [pts[0]], eps)[:-1]
    else:
        pts = rdp(pts, eps)
    return pts


# ---------------------------------------------------------------- 输出

def path_data(p, k=1.0, ox=0.0, oy=0.0, nd=2, eps=0.6):
    pts = simplified(p, eps)
    f = f'{{:.{nd}f}}'
    s = 'M' + ' L'.join(f'{f.format(x * k + ox)} {f.format(y * k + oy)}' for x, y in pts)
    return s + (' Z' if p.closed else '')


def svg_of(bg_color, prims, square=False, rx=230, art_scale=1.0, view=1024, with_bg=True, mono=None):
    """重新拼一张 SVG：with_bg 时带底（square=True 为满幅直角方底），art_scale 把图形按中心再缩放，mono 把全部颜色换成单色"""
    out = [f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {view} {view}">']
    k = view / 1024
    if with_bg:
        out.append(f'<rect width="{view}" height="{view}"' + ('' if square else f' rx="{rx * k:.2f}"') + f' fill="{bg_color}"/>')
    kk = k * art_scale
    o = (1 - art_scale) * 512 * k
    for p in prims:
        fill = mono if (mono and p.fill and p.fill.lower() != bg_color.lower()) else p.fill
        stroke = mono if (mono and p.stroke and p.stroke.lower() != bg_color.lower()) else p.stroke
        if not with_bg and ((p.fill or '').lower() == bg_color.lower() or (p.stroke or '').lower() == bg_color.lower()):
            # 透明底：原本用背景色挖的缝改成「擦除」——这里直接用 mask 处理，见 svg_cutout
            pass
        a = [f'<path d="{path_data(p, kk, o, o)}"']
        a.append(f' fill="{fill}"' if fill else ' fill="none"')
        if stroke:
            a.append(f' stroke="{stroke}" stroke-width="{p.width * kk:.2f}" stroke-linecap="{p.cap}" stroke-linejoin="{p.join}"')
        a.append('/>')
        out.append(''.join(a))
    out.append('</svg>')
    return ''.join(out)


def svg_transparent(bg_color, prims, art_scale=1.0, view=1024, mono=None):
    """透明底：用背景色画的「缝」变成真正的透明（mask 擦掉）"""
    k = view / 1024 * art_scale
    o = (1 - art_scale) * 512 * view / 1024
    body, cut = [], []
    for p in prims:
        is_bg = (p.fill or '').lower() == bg_color.lower() or (p.stroke or '').lower() == bg_color.lower()
        a = [f'<path d="{path_data(p, k, o, o)}"']
        if is_bg:
            a.append(' fill="#000"' if p.fill else ' fill="none"')
            if p.stroke:
                a.append(f' stroke="#000" stroke-width="{p.width * k:.2f}" stroke-linecap="{p.cap}" stroke-linejoin="{p.join}"')
            a.append('/>')
            # 挖缝：之后画的图形不受影响（缝只挖它之前的图形），这里按顺序分层：先画到当前为止的再整体挖
            body.append(('cut', ''.join(a)))
        else:
            fill = mono or p.fill
            stroke = mono or p.stroke
            a.append(f' fill="{fill}"' if p.fill else ' fill="none"')
            if p.stroke:
                a.append(f' stroke="{stroke}" stroke-width="{p.width * k:.2f}" stroke-linecap="{p.cap}" stroke-linejoin="{p.join}"')
            a.append('/>')
            body.append(('draw', ''.join(a)))
    # 按顺序：遇到挖缝时，把之前画的内容包进一层 mask
    out = [f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {view} {view}"><defs>']
    layers, defs, cur = [], [], []
    n = 0
    for kind, s in body:
        if kind == 'draw':
            cur.append(s)
        else:
            n += 1
            defs.append(f'<mask id="m{n}" maskUnits="userSpaceOnUse" x="0" y="0" width="{view}" height="{view}"><rect width="{view}" height="{view}" fill="#fff"/>{s}</mask>')
            cur = [f'<g mask="url(#m{n})">' + ''.join(cur) + '</g>']
    out += defs
    out.append('</defs>')
    out += cur
    out.append('</svg>')
    return ''.join(out)


def hex_argb(c):
    c = c.lstrip('#')
    return '#FF' + c.upper()


def android_vector(bg_color, prims, art_scale=0.7, mono=None):
    """自适应图标前景：108dp 视窗，图形按中心缩到安全区。背景色的缝在前景里用「清除」实现不了，改为同背景色绘制（前景下面就是同色背景层）。"""
    k = 108 / 1024 * art_scale
    o = (1 - art_scale) * 54
    out = ['<?xml version="1.0" encoding="utf-8"?>',
           '<vector xmlns:android="http://schemas.android.com/apk/res/android"',
           '    android:width="108dp" android:height="108dp" android:viewportWidth="108" android:viewportHeight="108">']
    for p in prims:
        fill = p.fill
        stroke = p.stroke
        if mono:
            is_bg = (p.fill or '').lower() == bg_color.lower() or (p.stroke or '').lower() == bg_color.lower()
            if is_bg:
                continue
            fill = mono if fill else None
            stroke = mono if stroke else None
        a = f'    <path android:pathData="{path_data(p, k, o, o, nd=3, eps=0.5)}"'
        a += f' android:fillColor="{hex_argb(fill)}"' if fill else ' android:fillColor="#00000000"'
        if stroke:
            a += f' android:strokeColor="{hex_argb(stroke)}" android:strokeWidth="{p.width * k:.3f}" android:strokeLineCap="{p.cap}" android:strokeLineJoin="{p.join}"'
        out.append(a + ' />')
    out.append('</vector>')
    return '\n'.join(out) + '\n'


def csharp_draw(bg_color, prims, rx=230):
    """WPF：在 64×64 坐标里画（调用方已 PushTransform 缩放到像素）"""
    k = 64 / 1024
    lines = [f'dc.DrawRoundedRectangle(new SolidColorBrush(Colors2.Parse("{bg_color}")), null, new Rect(0, 0, 64, 64), {rx * k:.2f}, {rx * k:.2f});']
    for p in prims:
        geo = f'Geometry.Parse("{path_data(p, k, 0, 0, nd=2, eps=0.6)}")'
        brush = f'new SolidColorBrush(Colors2.Parse("{p.fill}"))' if p.fill else 'null'
        if p.stroke:
            cap = {'round': 'PenLineCap.Round', 'square': 'PenLineCap.Square'}.get(p.cap, 'PenLineCap.Flat')
            join = {'round': 'PenLineJoin.Round', 'bevel': 'PenLineJoin.Bevel'}.get(p.join, 'PenLineJoin.Miter')
            pen = f'new Pen(new SolidColorBrush(Colors2.Parse("{p.stroke}")), {p.width * k:.3f}) {{ StartLineCap = {cap}, EndLineCap = {cap}, LineJoin = {join} }}'
        else:
            pen = 'null'
        lines.append(f'dc.DrawGeometry({brush}, {pen}, {geo});')
    return lines


def rust_draw(bg_color, prims, rx=230):
    """cairo：在 64×64 坐标里画（调用方已 scale）"""
    k = 64 / 1024

    def rgb(c):
        c = c.lstrip('#')
        return ', '.join(f'{int(c[i:i + 2], 16)} as f64 / 255.0' for i in (0, 2, 4))
    out = [f'cr.set_source_rgb({rgb(bg_color)});', f'rounded_rect(cr, 0.0, 0.0, 64.0, 64.0, {rx * k:.2f});', 'let _ = cr.fill();']
    for p in prims:
        pts = simplified(p, 0.6)
        seg = [f'cr.move_to({pts[0][0] * k:.2f}, {pts[0][1] * k:.2f});'] + [f'cr.line_to({x * k:.2f}, {y * k:.2f});' for x, y in pts[1:]]
        if p.closed:
            seg.append('cr.close_path();')
        if p.fill:
            out.append(f'cr.set_source_rgb({rgb(p.fill)});')
            out += seg
            out.append('let _ = cr.fill_preserve();' if p.stroke else 'let _ = cr.fill();')
            if p.stroke:
                out.append(f'cr.set_line_width({p.width * k:.3f});')
                out.append(f'cr.set_line_join(cairo::LineJoin::{p.join.capitalize() if p.join != "miter" else "Miter"});')
                out.append('let _ = cr.stroke();')
        elif p.stroke:
            out.append(f'cr.set_source_rgb({rgb(p.stroke)});')
            out += seg
            out.append(f'cr.set_line_width({p.width * k:.3f});')
            out.append(f'cr.set_line_cap(cairo::LineCap::{"Round" if p.cap == "round" else "Butt"});')
            out.append(f'cr.set_line_join(cairo::LineJoin::{"Round" if p.join == "round" else "Miter"});')
            out.append('let _ = cr.stroke();')
    return out
