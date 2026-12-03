//! 二维码编码（百度网盘扫码授权用）：网页版在浏览器里把 verification_url 画成二维码，核心只在两步验证里出二维码
//! （desktop.md §4.4 的 QR），没有通用的生成方法，所以这里自带一个最小实现：字节模式、纠错等级 M（与核心一致）、
//! 版本 1–40 自动选最小、按标准罚分选掩码。输出与核心同一格式（边长 + 按行每格一位、高位在前的位图），
//! 交给 `crate::widgets::qr::widget` 画。算法按 ISO/IEC 18004（参照 Nayuki 的参考实现）；固定掩码 0 时与核心
//! 用的 rsc.io/qr 逐格一致（自测对拍过）。
//!
//! 本文件不依赖 GTK，可以单独编译测试。

/// 纠错等级 M：每块的纠错码字数（下标为版本，0 不用）。
const ECC_PER_BLOCK: [i32; 41] = [
    -1, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28,
    28, 28,
];

/// 纠错等级 M：块数（下标为版本）。
const BLOCK_COUNT: [i32; 41] = [
    -1, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37, 38, 40, 43, 45, 47, 49,
];

/// 编码成位图：返回（边长，按行从左到右每格一位、高位在前，1 为黑）；内容太长时返回 None。
pub fn encode(text: &str) -> Option<(usize, Vec<u8>)> {
    let m = matrix(text, None)?;
    let n = m.len();
    let mut bytes = vec![0u8; (n * n).div_ceil(8)];
    for (y, row) in m.iter().enumerate() {
        for (x, &dark) in row.iter().enumerate() {
            if dark {
                let i = y * n + x;
                bytes[i >> 3] |= 0x80 >> (i & 7);
            }
        }
    }
    Some((n, bytes))
}

/// 模块矩阵 `[y][x]`（true 为黑）。`mask` 为 None 时按罚分自动选（测试时可以指定 0–7）。
pub fn matrix(text: &str, mask: Option<u8>) -> Option<Vec<Vec<bool>>> {
    let data = text.as_bytes();
    let mut ver = 1;
    while ver <= 40 {
        let need = 4 + if ver < 10 { 8 } else { 16 } + data.len() * 8;
        if need <= data_codewords(ver) * 8 {
            break;
        }
        ver += 1;
    }
    if ver > 40 {
        return None;
    }
    // 数据位：模式 0100（字节）+ 长度 + 内容 + 结束符 + 补齐到字节 + 交替填充 0xEC / 0x11
    let mut bits: Vec<bool> = Vec::new();
    let append = |bits: &mut Vec<bool>, v: u32, len: usize| {
        for i in (0..len).rev() {
            bits.push((v >> i) & 1 != 0);
        }
    };
    append(&mut bits, 4, 4);
    append(&mut bits, data.len() as u32, if ver < 10 { 8 } else { 16 });
    for b in data {
        append(&mut bits, *b as u32, 8);
    }
    let capacity = data_codewords(ver) * 8;
    let term = 4.min(capacity - bits.len());
    append(&mut bits, 0, term);
    let fill = (8 - bits.len() % 8) % 8;
    append(&mut bits, 0, fill);
    let mut pad = 0xECu32;
    while bits.len() < capacity {
        append(&mut bits, pad, 8);
        pad ^= 0xEC ^ 0x11;
    }
    let mut codewords = vec![0u8; bits.len() / 8];
    for (i, b) in bits.iter().enumerate() {
        if *b {
            codewords[i >> 3] |= 1 << (7 - (i & 7));
        }
    }

    let mut q = Builder::new(ver);
    q.draw_function_patterns();
    q.draw_codewords(&add_ecc_and_interleave(ver, &codewords));
    let mask = match mask {
        Some(m) => m.min(7),
        None => {
            let mut best = 0u8;
            let mut min = i64::MAX;
            for i in 0..8u8 {
                q.apply_mask(i);
                q.draw_format_bits(i);
                let p = q.penalty();
                if p < min {
                    min = p;
                    best = i;
                }
                q.apply_mask(i); // 异或两次即还原
            }
            best
        }
    };
    q.apply_mask(mask);
    q.draw_format_bits(mask);
    Some(q.modules)
}

fn raw_data_modules(ver: usize) -> usize {
    let v = ver as i64;
    let mut r = (16 * v + 128) * v + 64;
    if v >= 2 {
        let align = v / 7 + 2;
        r -= (25 * align - 10) * align - 55;
        if v >= 7 {
            r -= 36;
        }
    }
    r as usize
}

fn data_codewords(ver: usize) -> usize {
    raw_data_modules(ver) / 8 - (ECC_PER_BLOCK[ver] * BLOCK_COUNT[ver]) as usize
}

/// 按块加 Reed-Solomon 纠错码并交错排列。
fn add_ecc_and_interleave(ver: usize, data: &[u8]) -> Vec<u8> {
    let num_blocks = BLOCK_COUNT[ver] as usize;
    let ecc_len = ECC_PER_BLOCK[ver] as usize;
    let raw = raw_data_modules(ver) / 8;
    let num_short = num_blocks - raw % num_blocks;
    let short_len = raw / num_blocks;
    let divisor = rs_divisor(ecc_len);
    let mut blocks: Vec<Vec<u8>> = Vec::with_capacity(num_blocks);
    let mut k = 0;
    for i in 0..num_blocks {
        let len = short_len - ecc_len + if i < num_short { 0 } else { 1 };
        let dat = &data[k..k + len];
        k += len;
        let mut block = vec![0u8; short_len + 1];
        block[..len].copy_from_slice(dat);
        let ecc = rs_remainder(dat, &divisor);
        let at = block.len() - ecc_len;
        block[at..].copy_from_slice(&ecc);
        blocks.push(block);
    }
    let mut result = Vec::with_capacity(raw);
    for i in 0..blocks[0].len() {
        for (j, b) in blocks.iter().enumerate() {
            // 短块在这个位置是补位，跳过
            if i == short_len - ecc_len && j < num_short {
                continue;
            }
            result.push(b[i]);
        }
    }
    result
}

fn rs_divisor(degree: usize) -> Vec<u8> {
    let mut r = vec![0u8; degree];
    r[degree - 1] = 1;
    let mut root: u8 = 1;
    for _ in 0..degree {
        for j in 0..r.len() {
            r[j] = rs_multiply(r[j], root);
            if j + 1 < r.len() {
                r[j] ^= r[j + 1];
            }
        }
        root = rs_multiply(root, 0x02);
    }
    r
}

fn rs_remainder(data: &[u8], divisor: &[u8]) -> Vec<u8> {
    let mut r = vec![0u8; divisor.len()];
    for b in data {
        let factor = b ^ r[0];
        r.remove(0);
        r.push(0);
        for (i, d) in divisor.iter().enumerate() {
            r[i] ^= rs_multiply(*d, factor);
        }
    }
    r
}

/// GF(2^8) 乘法，模多项式 0x11D。
fn rs_multiply(x: u8, y: u8) -> u8 {
    let (x, y) = (x as u32, y as u32);
    let mut z: u32 = 0;
    for i in (0..8).rev() {
        z = (z << 1) ^ ((z >> 7) * 0x11D);
        z ^= ((y >> i) & 1) * x;
    }
    z as u8
}

struct Builder {
    modules: Vec<Vec<bool>>,
    is_function: Vec<Vec<bool>>,
    ver: usize,
    size: usize,
}

impl Builder {
    fn new(ver: usize) -> Self {
        let size = ver * 4 + 17;
        Builder { modules: vec![vec![false; size]; size], is_function: vec![vec![false; size]; size], ver, size }
    }

    fn set(&mut self, x: usize, y: usize, dark: bool) {
        self.modules[y][x] = dark;
        self.is_function[y][x] = true;
    }

    fn draw_function_patterns(&mut self) {
        for i in 0..self.size {
            self.set(6, i, i % 2 == 0);
            self.set(i, 6, i % 2 == 0);
        }
        let s = self.size as i64;
        self.finder(3, 3);
        self.finder(s - 4, 3);
        self.finder(3, s - 4);
        let pos = self.alignment_positions();
        let n = pos.len();
        for i in 0..n {
            for j in 0..n {
                let corner = (i == 0 && j == 0) || (i == 0 && j == n - 1) || (i == n - 1 && j == 0);
                if !corner {
                    self.alignment(pos[i], pos[j]);
                }
            }
        }
        self.draw_format_bits(0);
        self.draw_version();
    }

    fn finder(&mut self, x: i64, y: i64) {
        for dy in -4i64..=4 {
            for dx in -4i64..=4 {
                let dist = dx.abs().max(dy.abs());
                let (xx, yy) = (x + dx, y + dy);
                if xx >= 0 && (xx as usize) < self.size && yy >= 0 && (yy as usize) < self.size {
                    self.set(xx as usize, yy as usize, dist != 2 && dist != 4);
                }
            }
        }
    }

    fn alignment(&mut self, x: usize, y: usize) {
        for dy in -2i64..=2 {
            for dx in -2i64..=2 {
                let dark = dx.abs().max(dy.abs()) != 1;
                self.set((x as i64 + dx) as usize, (y as i64 + dy) as usize, dark);
            }
        }
    }

    fn alignment_positions(&self) -> Vec<usize> {
        if self.ver == 1 {
            return Vec::new();
        }
        let n = self.ver / 7 + 2;
        let step = (self.ver * 8 + n * 3 + 5) / (n * 4 - 4) * 2;
        let mut r = vec![0usize; n];
        r[0] = 6;
        let mut p = self.size - 7;
        for i in (1..n).rev() {
            r[i] = p;
            p = p.saturating_sub(step);
        }
        r
    }

    /// 格式信息（纠错等级 M 的两位格式位是 00，后接 3 位掩码）。
    fn draw_format_bits(&mut self, mask: u8) {
        let data = mask as u32;
        let mut rem = data;
        for _ in 0..10 {
            rem = (rem << 1) ^ ((rem >> 9) * 0x537);
        }
        let bits = ((data << 10) | rem) ^ 0x5412;
        let bit = |i: usize| (bits >> i) & 1 != 0;
        for i in 0..=5 {
            self.set(8, i, bit(i));
        }
        self.set(8, 7, bit(6));
        self.set(8, 8, bit(7));
        self.set(7, 8, bit(8));
        for i in 9..15 {
            self.set(14 - i, 8, bit(i));
        }
        let s = self.size;
        for i in 0..8 {
            self.set(s - 1 - i, 8, bit(i));
        }
        for i in 8..15 {
            self.set(8, s - 15 + i, bit(i));
        }
        self.set(8, s - 8, true);
    }

    fn draw_version(&mut self) {
        if self.ver < 7 {
            return;
        }
        let mut rem = self.ver as u32;
        for _ in 0..12 {
            rem = (rem << 1) ^ ((rem >> 11) * 0x1F25);
        }
        let bits = ((self.ver as u32) << 12) | rem;
        for i in 0..18 {
            let bit = (bits >> i) & 1 != 0;
            let a = self.size - 11 + i % 3;
            let b = i / 3;
            self.set(a, b, bit);
            self.set(b, a, bit);
        }
    }

    /// 按之字形把码字填进非功能区。
    fn draw_codewords(&mut self, data: &[u8]) {
        let mut i = 0usize;
        let size = self.size as i64;
        let mut right = size - 1;
        while right >= 1 {
            if right == 6 {
                right = 5;
            }
            for vert in 0..size {
                for j in 0..2 {
                    let x = (right - j) as usize;
                    let upward = ((right + 1) & 2) == 0;
                    let y = if upward { (size - 1 - vert) as usize } else { vert as usize };
                    if self.is_function[y][x] || i >= data.len() * 8 {
                        continue;
                    }
                    self.modules[y][x] = (data[i >> 3] >> (7 - (i & 7))) & 1 != 0;
                    i += 1;
                }
            }
            right -= 2;
        }
    }

    fn apply_mask(&mut self, mask: u8) {
        for y in 0..self.size {
            for x in 0..self.size {
                let invert = match mask {
                    0 => (x + y) % 2 == 0,
                    1 => y % 2 == 0,
                    2 => x % 3 == 0,
                    3 => (x + y) % 3 == 0,
                    4 => (x / 3 + y / 2) % 2 == 0,
                    5 => x * y % 2 + x * y % 3 == 0,
                    6 => (x * y % 2 + x * y % 3) % 2 == 0,
                    _ => ((x + y) % 2 + x * y % 3) % 2 == 0,
                };
                if invert && !self.is_function[y][x] {
                    self.modules[y][x] = !self.modules[y][x];
                }
            }
        }
    }

    /// 标准罚分：连续同色、2×2 同色块、类似定位图案、明暗比例。
    fn penalty(&self) -> i64 {
        let size = self.size;
        let mut result: i64 = 0;
        for pass in 0..2 {
            for a in 0..size {
                let mut run_color = false;
                let mut run: i64 = 0;
                let mut history = [0i64; 7];
                for b in 0..size {
                    let c = if pass == 0 { self.modules[a][b] } else { self.modules[b][a] };
                    if c == run_color {
                        run += 1;
                        if run == 5 {
                            result += 3;
                        } else if run > 5 {
                            result += 1;
                        }
                    } else {
                        self.add_history(run, &mut history);
                        if !run_color {
                            result += count_patterns(&history) * 40;
                        }
                        run_color = c;
                        run = 1;
                    }
                }
                result += self.terminate_and_count(run_color, run, &mut history) * 40;
            }
        }
        for y in 0..size - 1 {
            for x in 0..size - 1 {
                let c = self.modules[y][x];
                if c == self.modules[y][x + 1] && c == self.modules[y + 1][x] && c == self.modules[y + 1][x + 1] {
                    result += 3;
                }
            }
        }
        let dark = self.modules.iter().flatten().filter(|c| **c).count() as i64;
        let total = (size * size) as i64;
        let k = ((dark * 20 - total * 10).abs() + total - 1) / total - 1;
        result + k * 10
    }

    fn add_history(&self, mut run: i64, history: &mut [i64; 7]) {
        if history[0] == 0 {
            run += self.size as i64;
        }
        history.copy_within(0..6, 1);
        history[0] = run;
    }

    fn terminate_and_count(&self, run_color: bool, mut run: i64, history: &mut [i64; 7]) -> i64 {
        if run_color {
            self.add_history(run, history);
            run = 0;
        }
        run += self.size as i64;
        self.add_history(run, history);
        count_patterns(history)
    }
}

fn count_patterns(h: &[i64; 7]) -> i64 {
    let n = h[1];
    let core = n > 0 && h[2] == n && h[3] == n * 3 && h[4] == n && h[5] == n;
    (if core && h[0] >= n * 4 && h[6] >= n { 1 } else { 0 }) + (if core && h[6] >= n * 4 && h[0] >= n { 1 } else { 0 })
}
