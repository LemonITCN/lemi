package desktop

import (
	"context"
	"encoding/base64"
	"encoding/json"

	"rsc.io/qr"
)

// QR 是二维码位图（docs/desktop.md §4.4），三端照位图画，不需要二维码库。
//
// size 是每边的格数（不含四周的空白区，界面画的时候在四周各留 4 格白边）；
// bits 是 base64 编码的位串：按行从上到下、每行从左到右逐格排列，行与行之间不补齐，
// 第 i 格（i = y*size + x）在第 i/8 个字节的第 7 - i%8 位（高位在前），1 为黑。
type QR struct {
	Size int    `json:"size"`
	Bits string `json:"bits"`
}

// Black 第 (x, y) 格是否为黑（测试与参考实现用）。
func (q *QR) Black(x, y int) bool {
	b, err := base64.StdEncoding.DecodeString(q.Bits)
	if err != nil || x < 0 || y < 0 || x >= q.Size || y >= q.Size {
		return false
	}
	i := y*q.Size + x
	return b[i/8]&(0x80>>(i%8)) != 0
}

// maxQRText qr.encode 的内容上限（纠错等级 M 下最大的二维码按字节最多放 2331 字节）。
const maxQRText = 2331

// qr.encode {text} → QR {size, bits}：把任意文本做成二维码位图（格式同 servers.totp_setup 的 qr），
// 给扫码授权（例如百度网盘）之类的界面用。
func mQREncode(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Text string `json:"text"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if in.Text == "" {
		return nil, badRequest("text 不能为空")
	}
	if len(in.Text) > maxQRText {
		return nil, badRequest("内容太长（%d 字节），一个二维码最多放 %d 字节", len(in.Text), maxQRText)
	}
	q, err := makeQR(in.Text)
	if err != nil {
		return nil, badRequest("生成二维码失败：%v", err)
	}
	return q, nil
}

// makeQR 生成二维码（纠错等级 M）。
func makeQR(text string) (*QR, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return nil, err
	}
	n := c.Size
	bits := make([]byte, (n*n+7)/8)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if c.Black(x, y) {
				i := y*n + x
				bits[i/8] |= 0x80 >> (i % 8)
			}
		}
	}
	return &QR{Size: n, Bits: base64.StdEncoding.EncodeToString(bits)}, nil
}
