using System.Text;

namespace Lemi;

/// <summary>
/// 二维码编码（百度网盘扫码授权用）：网页版在浏览器里把 verification_url 画成二维码；核心目前只在两步验证里出二维码（desktop.md §4.4 的 QR），
/// 没有通用的生成方法，所以这里自带一个最小实现：字节模式、纠错等级 M（与核心一致）、版本 1–40 自动选最小、按标准罚分选掩码。
/// 输出与核心同一格式 {size, bits}，直接交给 ServerDialogs.QrImage 画。算法按 ISO/IEC 18004（参照 Nayuki 的参考实现）。
/// </summary>
internal static class BackupQr
{
    // 纠错等级 M：每块的纠错码字数、块数（下标为版本，0 不用）
    private static readonly int[] EccPerBlock =
    {
        -1, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28,
    };

    private static readonly int[] BlockCount =
    {
        -1, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37, 38, 40, 43, 45, 47, 49,
    };

    /// <summary>编码成核心的 QR 格式 {size, bits}（bits 为 base64：按行从左到右每格一位，高位在前，1 为黑）；太长时返回 null</summary>
    public static JObj? Encode(string text)
    {
        var m = Matrix(text);
        if (m == null) return null;
        var n = m.GetLength(0);
        var bytes = new byte[(n * n + 7) / 8];
        for (var y = 0; y < n; y++)
            for (var x = 0; x < n; x++)
                if (m[y, x])
                {
                    var i = y * n + x;
                    bytes[i >> 3] |= (byte)(0x80 >> (i & 7));
                }
        return Json.O("size", n, "bits", Convert.ToBase64String(bytes));
    }

    /// <summary>模块矩阵 [y, x]（true 为黑）。mask 为 -1 时按罚分自动选（测试时可以指定 0–7）</summary>
    public static bool[,]? Matrix(string text, int mask = -1)
    {
        var data = Encoding.UTF8.GetBytes(text);
        var ver = 1;
        for (; ver <= 40; ver++)
        {
            var need = 4 + (ver < 10 ? 8 : 16) + data.Length * 8;
            if (need <= DataCodewords(ver) * 8) break;
        }
        if (ver > 40) return null;

        // 数据位：模式 0100（字节）+ 长度 + 内容 + 结束符 + 补齐到字节 + 交替填充 0xEC / 0x11
        var bits = new List<bool>();
        void Append(int v, int len)
        {
            for (var i = len - 1; i >= 0; i--) bits.Add(((v >> i) & 1) != 0);
        }
        Append(4, 4);
        Append(data.Length, ver < 10 ? 8 : 16);
        foreach (var b in data) Append(b, 8);
        var capacity = DataCodewords(ver) * 8;
        Append(0, Math.Min(4, capacity - bits.Count));
        Append(0, (8 - bits.Count % 8) % 8);
        for (var pad = 0xEC; bits.Count < capacity; pad ^= 0xEC ^ 0x11) Append(pad, 8);
        var codewords = new byte[bits.Count / 8];
        for (var i = 0; i < bits.Count; i++)
            if (bits[i]) codewords[i >> 3] |= (byte)(1 << (7 - (i & 7)));

        var q = new Builder(ver);
        q.DrawFunctionPatterns();
        q.DrawCodewords(AddEccAndInterleave(ver, codewords));
        if (mask < 0)
        {
            var min = int.MaxValue;
            for (var i = 0; i < 8; i++)
            {
                q.ApplyMask(i);
                q.DrawFormatBits(i);
                var p = q.Penalty();
                if (p < min)
                {
                    min = p;
                    mask = i;
                }
                q.ApplyMask(i); // 异或两次即还原
            }
        }
        q.ApplyMask(mask);
        q.DrawFormatBits(mask);
        return q.Modules;
    }

    private static int RawDataModules(int ver)
    {
        var r = (16 * ver + 128) * ver + 64;
        if (ver >= 2)
        {
            var align = ver / 7 + 2;
            r -= (25 * align - 10) * align - 55;
            if (ver >= 7) r -= 36;
        }
        return r;
    }

    private static int DataCodewords(int ver) => RawDataModules(ver) / 8 - EccPerBlock[ver] * BlockCount[ver];

    /// <summary>按块加 Reed-Solomon 纠错码并交错排列</summary>
    private static byte[] AddEccAndInterleave(int ver, byte[] data)
    {
        var numBlocks = BlockCount[ver];
        var eccLen = EccPerBlock[ver];
        var raw = RawDataModules(ver) / 8;
        var numShort = numBlocks - raw % numBlocks;
        var shortLen = raw / numBlocks;
        var divisor = RsDivisor(eccLen);
        var blocks = new byte[numBlocks][];
        for (int i = 0, k = 0; i < numBlocks; i++)
        {
            var len = shortLen - eccLen + (i < numShort ? 0 : 1);
            var dat = new byte[len];
            Array.Copy(data, k, dat, 0, len);
            k += len;
            var block = new byte[shortLen + 1];
            Array.Copy(dat, block, len);
            var ecc = RsRemainder(dat, divisor);
            Array.Copy(ecc, 0, block, block.Length - eccLen, eccLen);
            blocks[i] = block;
        }
        var result = new byte[raw];
        for (int i = 0, k = 0; i < blocks[0].Length; i++)
            for (var j = 0; j < blocks.Length; j++)
            {
                // 短块在这个位置是补位，跳过
                if (i == shortLen - eccLen && j < numShort) continue;
                result[k++] = blocks[j][i];
            }
        return result;
    }

    private static byte[] RsDivisor(int degree)
    {
        var r = new byte[degree];
        r[degree - 1] = 1;
        var root = 1;
        for (var i = 0; i < degree; i++)
        {
            for (var j = 0; j < r.Length; j++)
            {
                r[j] = (byte)RsMultiply(r[j], root);
                if (j + 1 < r.Length) r[j] ^= r[j + 1];
            }
            root = RsMultiply(root, 0x02);
        }
        return r;
    }

    private static byte[] RsRemainder(byte[] data, byte[] divisor)
    {
        var r = new byte[divisor.Length];
        foreach (var b in data)
        {
            var factor = b ^ r[0];
            Array.Copy(r, 1, r, 0, r.Length - 1);
            r[r.Length - 1] = 0;
            for (var i = 0; i < r.Length; i++) r[i] ^= (byte)RsMultiply(divisor[i], factor);
        }
        return r;
    }

    /// <summary>GF(2^8) 乘法，模多项式 0x11D</summary>
    private static int RsMultiply(int x, int y)
    {
        var z = 0;
        for (var i = 7; i >= 0; i--)
        {
            z = (z << 1) ^ ((z >> 7) * 0x11D);
            z ^= ((y >> i) & 1) * x;
        }
        return z;
    }

    private sealed class Builder
    {
        public readonly bool[,] Modules;
        private readonly bool[,] isFunction;
        private readonly int ver, size;

        public Builder(int ver)
        {
            this.ver = ver;
            size = ver * 4 + 17;
            Modules = new bool[size, size];
            isFunction = new bool[size, size];
        }

        private void Set(int x, int y, bool dark)
        {
            Modules[y, x] = dark;
            isFunction[y, x] = true;
        }

        public void DrawFunctionPatterns()
        {
            for (var i = 0; i < size; i++)
            {
                Set(6, i, i % 2 == 0);
                Set(i, 6, i % 2 == 0);
            }
            Finder(3, 3);
            Finder(size - 4, 3);
            Finder(3, size - 4);
            var pos = AlignmentPositions();
            var n = pos.Length;
            for (var i = 0; i < n; i++)
                for (var j = 0; j < n; j++)
                    if (!(i == 0 && j == 0 || i == 0 && j == n - 1 || i == n - 1 && j == 0)) Alignment(pos[i], pos[j]);
            DrawFormatBits(0);
            DrawVersion();
        }

        private void Finder(int x, int y)
        {
            for (var dy = -4; dy <= 4; dy++)
                for (var dx = -4; dx <= 4; dx++)
                {
                    var dist = Math.Max(Math.Abs(dx), Math.Abs(dy));
                    int xx = x + dx, yy = y + dy;
                    if (xx >= 0 && xx < size && yy >= 0 && yy < size) Set(xx, yy, dist != 2 && dist != 4);
                }
        }

        private void Alignment(int x, int y)
        {
            for (var dy = -2; dy <= 2; dy++)
                for (var dx = -2; dx <= 2; dx++)
                    Set(x + dx, y + dy, Math.Max(Math.Abs(dx), Math.Abs(dy)) != 1);
        }

        private int[] AlignmentPositions()
        {
            if (ver == 1) return Array.Empty<int>();
            var n = ver / 7 + 2;
            var step = (ver * 8 + n * 3 + 5) / (n * 4 - 4) * 2;
            var r = new int[n];
            r[0] = 6;
            for (int i = n - 1, p = size - 7; i >= 1; i--, p -= step) r[i] = p;
            return r;
        }

        /// <summary>格式信息（纠错等级 M 的格式位为 00）</summary>
        public void DrawFormatBits(int mask)
        {
            var data = mask; // 纠错等级 M 的两位格式位是 00，后接 3 位掩码
            var rem = data;
            for (var i = 0; i < 10; i++) rem = (rem << 1) ^ ((rem >> 9) * 0x537);
            var bits = (data << 10 | rem) ^ 0x5412;
            bool Bit(int i) => ((bits >> i) & 1) != 0;
            for (var i = 0; i <= 5; i++) Set(8, i, Bit(i));
            Set(8, 7, Bit(6));
            Set(8, 8, Bit(7));
            Set(7, 8, Bit(8));
            for (var i = 9; i < 15; i++) Set(14 - i, 8, Bit(i));
            for (var i = 0; i < 8; i++) Set(size - 1 - i, 8, Bit(i));
            for (var i = 8; i < 15; i++) Set(8, size - 15 + i, Bit(i));
            Set(8, size - 8, true);
        }

        private void DrawVersion()
        {
            if (ver < 7) return;
            var rem = ver;
            for (var i = 0; i < 12; i++) rem = (rem << 1) ^ ((rem >> 11) * 0x1F25);
            var bits = ver << 12 | rem;
            for (var i = 0; i < 18; i++)
            {
                var bit = ((bits >> i) & 1) != 0;
                var a = size - 11 + i % 3;
                var b = i / 3;
                Set(a, b, bit);
                Set(b, a, bit);
            }
        }

        /// <summary>按之字形把码字填进非功能区</summary>
        public void DrawCodewords(byte[] data)
        {
            var i = 0;
            for (var right = size - 1; right >= 1; right -= 2)
            {
                if (right == 6) right = 5;
                for (var vert = 0; vert < size; vert++)
                    for (var j = 0; j < 2; j++)
                    {
                        var x = right - j;
                        var upward = ((right + 1) & 2) == 0;
                        var y = upward ? size - 1 - vert : vert;
                        if (isFunction[y, x] || i >= data.Length * 8) continue;
                        Modules[y, x] = ((data[i >> 3] >> (7 - (i & 7))) & 1) != 0;
                        i++;
                    }
            }
        }

        public void ApplyMask(int mask)
        {
            for (var y = 0; y < size; y++)
                for (var x = 0; x < size; x++)
                {
                    var invert = mask switch
                    {
                        0 => (x + y) % 2 == 0,
                        1 => y % 2 == 0,
                        2 => x % 3 == 0,
                        3 => (x + y) % 3 == 0,
                        4 => (x / 3 + y / 2) % 2 == 0,
                        5 => x * y % 2 + x * y % 3 == 0,
                        6 => (x * y % 2 + x * y % 3) % 2 == 0,
                        _ => ((x + y) % 2 + x * y % 3) % 2 == 0,
                    };
                    if (invert && !isFunction[y, x]) Modules[y, x] = !Modules[y, x];
                }
        }

        /// <summary>标准罚分：连续同色、2×2 同色块、类似定位图案、明暗比例</summary>
        public int Penalty()
        {
            var result = 0;
            for (var pass = 0; pass < 2; pass++)
                for (var a = 0; a < size; a++)
                {
                    var runColor = false;
                    var run = 0;
                    var history = new int[7];
                    for (var b = 0; b < size; b++)
                    {
                        var c = pass == 0 ? Modules[a, b] : Modules[b, a];
                        if (c == runColor)
                        {
                            run++;
                            if (run == 5) result += 3;
                            else if (run > 5) result++;
                        }
                        else
                        {
                            AddHistory(run, history);
                            if (!runColor) result += CountPatterns(history) * 40;
                            runColor = c;
                            run = 1;
                        }
                    }
                    result += TerminateAndCount(runColor, run, history) * 40;
                }
            for (var y = 0; y < size - 1; y++)
                for (var x = 0; x < size - 1; x++)
                {
                    var c = Modules[y, x];
                    if (c == Modules[y, x + 1] && c == Modules[y + 1, x] && c == Modules[y + 1, x + 1]) result += 3;
                }
            var dark = 0;
            foreach (var c in Modules)
                if (c) dark++;
            var total = size * size;
            var k = (Math.Abs(dark * 20 - total * 10) + total - 1) / total - 1;
            return result + k * 10;
        }

        private void AddHistory(int run, int[] history)
        {
            if (history[0] == 0) run += size;
            Array.Copy(history, 0, history, 1, history.Length - 1);
            history[0] = run;
        }

        private static int CountPatterns(int[] h)
        {
            var n = h[1];
            var core = n > 0 && h[2] == n && h[3] == n * 3 && h[4] == n && h[5] == n;
            return (core && h[0] >= n * 4 && h[6] >= n ? 1 : 0) + (core && h[6] >= n * 4 && h[0] >= n ? 1 : 0);
        }

        private int TerminateAndCount(bool runColor, int run, int[] history)
        {
            if (runColor)
            {
                AddHistory(run, history);
                run = 0;
            }
            run += size;
            AddHistory(run, history);
            return CountPatterns(history);
        }
    }
}
