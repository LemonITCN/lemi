#!/usr/bin/env python3
"""从主图标 scripts/brand/icon.svg 生成 Lemi 各端的图标，改了主图标后在 macOS 上运行一次并提交结果：

    python3 scripts/brand/gen-brand.py

需要 rsvg-convert（librsvg）与 magick（ImageMagick 7）。会写：
  网页版 favicon 与 Logo.vue、Linux 客户端打包图标、macOS 客户端 1024 图标（按系统图标网格留白、带投影）、
  Windows 客户端 .ico、Windows / Linux 客户端运行时现画标志的代码（标记段之间）。
"""
import os
import re
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, '..', '..'))
sys.path.insert(0, HERE)
import brandkit as bk  # noqa: E402


def p(*a):
    return os.path.join(ROOT, *a)


def write(path, text):
    with open(path, 'w', encoding='utf-8') as f:
        f.write(text)
    print('写入', os.path.relpath(path, ROOT))


def run(*cmd):
    subprocess.run(cmd, check=True)


def replace_between(path, begin, end, lines, indent):
    s = open(path, encoding='utf-8').read()
    i, j = s.index(begin), s.index(end)
    i = s.index('\n', i) + 1
    j = s.rindex('\n', 0, j) + 1
    body = ''.join(indent + ln + '\n' for ln in lines)
    write(path, s[:i] + body + s[j:])


def main():
    bg, prims = bk.load(os.path.join(HERE, 'icon.svg'))
    color = bg.fill
    tmp = tempfile.mkdtemp()

    full64 = bk.svg_of(color, prims, view=64)
    write(p('lemi-console/public/favicon.svg'), full64 + '\n')
    write(p('lemi-desktop/linux/packaging/cn.lemonit.Lemi.svg'), full64.replace('<svg ', '<svg width="128" height="128" ', 1) + '\n')

    # 网页版 Logo 组件：同一个图形，尺寸由 size 属性决定
    inner = full64[full64.index('>') + 1:full64.rindex('</svg>')]
    vue = ('<script setup lang="ts">\n// 由 scripts/brand/gen-brand.py 按主图标 scripts/brand/icon.svg 生成，不要手改\n'
           'withDefaults(defineProps<{ size?: number }>(), { size: 28 })\n</script>\n\n<template>\n'
           '  <svg :width="size" :height="size" viewBox="0 0 64 64" aria-hidden="true">' + inner + '</svg>\n</template>\n')
    write(p('lemi-console/src/components/brand/Logo.vue'), vue)

    full = os.path.join(tmp, 'full.svg')
    open(full, 'w').write(bk.svg_of(color, prims))
    run('rsvg-convert', '-w', '824', '-h', '824', full, '-o', os.path.join(tmp, 'body.png'))
    out = p('lemi-desktop/macos/Packaging/AppIcon-1024.png')
    run('magick', '-size', '1024x1024', 'xc:none',
        '(', os.path.join(tmp, 'body.png'), '-background', 'black', '-shadow', '35x14+0+10', ')', '-geometry', '+82+96', '-composite',
        os.path.join(tmp, 'body.png'), '-geometry', '+100+100', '-composite', '-strip', out)
    print('写入', os.path.relpath(out, ROOT))

    pngs = []
    for n in [16, 20, 24, 32, 40, 48, 64, 128, 256]:
        f = os.path.join(tmp, f'ico-{n}.png')
        run('rsvg-convert', '-w', str(n), '-h', str(n), full, '-o', f)
        pngs.append(f)
    ico = p('lemi-desktop/windows/Lemi/Resources/Lemi.ico')
    run('magick', *pngs, ico)
    print('写入', os.path.relpath(ico, ROOT))

    replace_between(p('lemi-desktop/windows/Lemi/Controls/Dialog.cs'), '// brand:begin', '// brand:end', bk.csharp_draw(color, prims), ' ' * 12)
    replace_between(p('lemi-desktop/linux/src/core/icons.rs'), '// brand:begin', '// brand:end', bk.rust_draw(color, prims), ' ' * 4)


if __name__ == '__main__':
    main()
