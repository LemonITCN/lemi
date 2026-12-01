// 程序内缩放（设置 → 个人资料 → 外观 → 缩放）：在 html 上设 CSS zoom，只存在这台浏览器的 localStorage，不影响其他网页。
//
// zoom 带来的坐标差异，写新代码时要注意：
//   - 鼠标事件的 clientX/Y、getBoundingClientRect 是屏幕上的像素；写回元素样式的长度会再乘一次缩放。
//     按鼠标位移改宽度、平移画布时，位移要先除以 appZoom()。比值（位移 ÷ 元素尺寸）不受影响。
//   - vh / vw 也会被乘上缩放，样式里一律写成 calc(70vh / var(--app-zoom))（zoom.test.ts 会检查）。
//   - reka-ui 弹层按屏幕坐标定位，弹层外壳在 base.css 里抵消缩放、内容再放大回来。

/** 可选的缩放档位，与浏览器自带缩放的常用档位一致。 */
export const ZOOM_LEVELS = [0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2]

/** 把存储里读到的值收成合法档位：不是数字或不在档位里时取最接近的档位。 */
export function normalizeZoom(v: unknown): number {
  const n = typeof v === 'number' ? v : Number(v)
  if (!Number.isFinite(n) || n <= 0) return 1
  return ZOOM_LEVELS.reduce((best, z) => (Math.abs(z - n) < Math.abs(best - n) ? z : best), 1)
}

/** 按档位放大（dir = 1）或缩小（dir = -1），到头保持不变。 */
export function stepZoom(z: number, dir: 1 | -1): number {
  const i = ZOOM_LEVELS.indexOf(normalizeZoom(z))
  return ZOOM_LEVELS[Math.min(ZOOM_LEVELS.length - 1, Math.max(0, i + dir))]
}

/** 当前生效的缩放。 */
export function appZoom(): number {
  const z = parseFloat(document.documentElement.style.zoom)
  return z > 0 ? z : 1
}

/** 应用缩放：html 的 zoom 与样式里用的 --app-zoom。 */
export function applyZoom(z: number) {
  const el = document.documentElement
  el.style.zoom = z === 1 ? '' : String(z)
  el.style.setProperty('--app-zoom', String(z))
}
