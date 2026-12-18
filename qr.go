package main

// 纯 Go 实现的 QR Code 生成器（字节模式，纠错级别 M，版本 1-20）。
// 无外部依赖，输出 SVG 供前端登录页展示。
// 算法参考 ISO/IEC 18004 规范与广泛使用的 Nayuki qrcodegen 实现思路。

import (
	"fmt"
	"math"
	"strings"
)

// 纠错级别 M：每个版本的每块纠错码字数与纠错块数（下标 0 占位，版本 1..20）。
var eccPerBlockM = []int{
	0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, // 1-10
	30, 22, 22, 24, 24, 28, 28, 26, 26, 26, // 11-20
}
var numBlocksM = []int{
	0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, // 1-10
	5, 8, 9, 9, 10, 10, 11, 13, 14, 16, // 11-20
}

const maxQRVersion = 20

// rawDataModules 返回该版本的原始数据模块数（码字 = bits/8）。
func rawDataModules(ver int) int {
	result := (16*ver+128)*ver + 64
	if ver >= 2 {
		numAlign := ver/7 + 2
		result -= (25*numAlign-10)*numAlign - 55
		if ver >= 7 {
			result -= 36
		}
	}
	return result
}

func dataCodewords(ver int) int {
	return rawDataModules(ver)/8 - eccPerBlockM[ver]*numBlocksM[ver]
}

// chooseQRVersion 选择能容纳 data 的最小版本。
func chooseQRVersion(data []byte) (int, error) {
	for ver := 1; ver <= maxQRVersion; ver++ {
		// 字节模式：4 bit 模式符 + count bits + 8*len(data) 数据位
		countBits := 8
		if ver >= 10 {
			countBits = 16
		}
		needBits := 4 + countBits + len(data)*8
		if needBits <= dataCodewords(ver)*8 {
			return ver, nil
		}
	}
	return 0, fmt.Errorf("数据过长，超出 QR 版本 %d 容量", maxQRVersion)
}

// ---------- GF(256) 与 Reed-Solomon ----------

func gfMul(x, y byte) byte {
	// 用 int 做中间运算，避免 0x11d 超出 byte 范围。
	var z int
	for i := 7; i >= 0; i-- {
		z = (z << 1) ^ ((z >> 7) * 0x11d)
		z ^= int((y>>uint(i))&1) * int(x)
	}
	return byte(z)
}

// rsDivisor 生成 degree 次的多项式除子，返回 degree 个系数（最高次项省略）。
func rsDivisor(degree int) []byte {
	result := make([]byte, degree)
	result[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := range result {
			result[j] = gfMul(result[j], root)
			if j+1 < len(result) {
				result[j] ^= result[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	return result
}

// rsRemainder 计算数据对生成多项式的余数（纠错码字）。
func rsRemainder(data []byte, divisor []byte) []byte {
	result := make([]byte, len(divisor))
	for _, b := range data {
		factor := b ^ result[0]
		copy(result, result[1:])
		result[len(result)-1] = 0
		for i := range divisor {
			result[i] ^= gfMul(divisor[i], factor)
		}
	}
	return result
}

// ---------- 位缓冲 ----------

type bitBuffer struct {
	bits []bool
}

func (b *bitBuffer) appendBits(value int, length int) {
	for i := length - 1; i >= 0; i-- {
		b.bits = append(b.bits, (value>>uint(i))&1 == 1)
	}
}

// ---------- 掩码 ----------

func maskFn(mask int, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (x/3+y/2)%2 == 0
	case 5:
		return x*y%2+x*y%3 == 0
	case 6:
		return (x*y%2+x*y%3)%2 == 0
	case 7:
		return ((x+y)%2+x*y%3)%2 == 0
	}
	return false
}

// ---------- 矩阵 ----------

type qrMatrix struct {
	size       int
	modules    [][]bool
	isFunction [][]bool
}

func newQRMatrix(ver int) *qrMatrix {
	size := 17 + 4*ver
	m := &qrMatrix{
		size:       size,
		modules:    make([][]bool, size),
		isFunction: make([][]bool, size),
	}
	for i := 0; i < size; i++ {
		m.modules[i] = make([]bool, size)
		m.isFunction[i] = make([]bool, size)
	}
	return m
}

func (m *qrMatrix) setFunction(x, y int, dark bool) {
	if x < 0 || y < 0 || x >= m.size || y >= m.size {
		return
	}
	m.modules[y][x] = dark
	m.isFunction[y][x] = true
}

func (m *qrMatrix) setFunctionRect(x, y, w, h int, dark bool) {
	for dy := 0; dy < h; dy++ {
		for dx := 0; dx < w; dx++ {
			m.setFunction(x+dx, y+dy, dark)
		}
	}
}

func (m *qrMatrix) drawFinder(x, y int) {
	for dy := -1; dy <= 7; dy++ {
		for dx := -1; dx <= 7; dx++ {
			dark := (dx >= 0 && dx <= 6 && (dy == 0 || dy == 6)) ||
				(dy >= 0 && dy <= 6 && (dx == 0 || dx == 6)) ||
				(dx >= 2 && dx <= 4 && dy >= 2 && dy <= 4)
			m.setFunction(x+dx, y+dy, dark)
		}
	}
}

func alignmentPositions(ver int) []int {
	if ver == 1 {
		return nil
	}
	numAlign := ver/7 + 2
	step := int(math.Ceil(float64(ver*4+numAlign*2+1)/float64(numAlign*2-2))) * 2
	result := []int{6}
	pos := ver*4 + 10
	for i := 0; i < numAlign-1; i++ {
		result = append([]int{pos}, result...)
		pos -= step
	}
	return result
}

func (m *qrMatrix) drawFunctionPatterns(ver int) {
	size := m.size
	// 定时图形
	for i := 0; i < size; i++ {
		m.setFunction(6, i, i%2 == 0)
		m.setFunction(i, 6, i%2 == 0)
	}
	// 三个定位图形
	m.drawFinder(0, 0)
	m.drawFinder(size-7, 0)
	m.drawFinder(0, size-7)

	// 校正图形
	positions := alignmentPositions(ver)
	for _, x := range positions {
		for _, y := range positions {
			if (x == 6 && y == 6) || (x == 6 && y == size-7) || (x == size-7 && y == 6) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					dark := dx == -2 || dx == 2 || dy == -2 || dy == 2 || (dx == 0 && dy == 0)
					m.setFunction(x+dx, y+dy, dark)
				}
			}
		}
	}

	// 预留格式信息区域（先填 0）
	for i := 0; i <= 8; i++ {
		m.setFunction(8, i, false)
		m.setFunction(i, 8, false)
	}
	for i := 0; i < 8; i++ {
		m.setFunction(size-1-i, 8, false)
		m.setFunction(8, size-1-i, false)
	}
	m.setFunction(8, size-8, true) // dark module

	// 版本信息（version >= 7）：6 bit 版本号 + 12 bit BCH 校验
	if ver >= 7 {
		rem := ver
		for i := 0; i < 12; i++ {
			rem = (rem << 1) ^ ((rem >> 11) * 0x1f25)
		}
		bits := ver<<12 | rem
		for i := 0; i < 18; i++ {
			bit := (bits>>uint(i))&1 == 1
			a := size - 11 + i%3
			b := i / 3
			m.setFunction(a, b, bit)
			m.setFunction(b, a, bit)
		}
	}
}

func formatBits(mask int) int {
	// 纠错级别 M = 0b00
	data := mask // (ecl bits 00) << 3 | mask
	rem := data
	for i := 0; i < 10; i++ {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	return ((data << 10) | rem) ^ 0x5412
}

func (m *qrMatrix) drawFormatBits(mask int) {
	bits := formatBits(mask)
	size := m.size
	for i := 0; i <= 5; i++ {
		m.setFunction(8, i, (bits>>uint(i))&1 == 1)
	}
	m.setFunction(8, 7, (bits>>6)&1 == 1)
	m.setFunction(8, 8, (bits>>7)&1 == 1)
	m.setFunction(7, 8, (bits>>8)&1 == 1)
	for i := 9; i < 15; i++ {
		m.setFunction(14-i, 8, (bits>>uint(i))&1 == 1)
	}
	for i := 0; i < 8; i++ {
		m.setFunction(size-1-i, 8, (bits>>uint(i))&1 == 1)
	}
	for i := 8; i < 15; i++ {
		m.setFunction(8, size-15+i, (bits>>uint(i))&1 == 1)
	}
}

func (m *qrMatrix) drawCodewords(data []byte, mask int) {
	size := m.size
	i := 0 // bit index into data
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5 // 跳过垂直定时图形
		}
		for vert := 0; vert < size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				upward := (right+1)&2 == 0
				y := vert
				if upward {
					y = size - 1 - vert
				}
				if !m.isFunction[y][x] && i < len(data)*8 {
					dark := (data[i>>3]>>uint(7-(i&7)))&1 == 1
					if maskFn(mask, x, y) {
						dark = !dark
					}
					m.modules[y][x] = dark
					i++
				}
			}
		}
	}
}

// penaltyScore 计算掩码惩罚分（Nayuki qrcodegen 的规则 1-4 实现）。
func (m *qrMatrix) penaltyScore() int {
	size := m.size
	result := 0
	// 规则 1：行/列同色连续
	for y := 0; y < size; y++ {
		runColor, runX, runHistory := false, 0, 0
		for x := 0; x < size; x++ {
			c := m.modules[y][x]
			if c == runColor {
				runX++
				if runX == 5 {
					result += 3
				} else if runX > 5 {
					result++
				}
			} else {
				runColor = c
				runHistory = (runHistory << 1) | 1
				if runX < 5 {
					runHistory = (runHistory << uint(5-runX)) | ((1 << uint(5-runX)) - 1)
				}
				result += countN1(runHistory)
				runX = 1
			}
		}
		result += countN1((runHistory << 1) | 1)
	}
	for x := 0; x < size; x++ {
		runColor, runY, runHistory := false, 0, 0
		for y := 0; y < size; y++ {
			c := m.modules[y][x]
			if c == runColor {
				runY++
				if runY == 5 {
					result += 3
				} else if runY > 5 {
					result++
				}
			} else {
				runColor = c
				runHistory = (runHistory << 1) | 1
				if runY < 5 {
					runHistory = (runHistory << uint(5-runY)) | ((1 << uint(5-runY)) - 1)
				}
				result += countN1(runHistory)
				runY = 1
			}
		}
		result += countN1((runHistory << 1) | 1)
	}
	// 规则 2：2x2 同色块
	for y := 0; y < size-1; y++ {
		for x := 0; x < size-1; x++ {
			c := m.modules[y][x]
			if c == m.modules[y][x+1] && c == m.modules[y+1][x] && c == m.modules[y+1][x+1] {
				result += 3
			}
		}
	}
	// 规则 3：1:1:3:1:1  finder-like 模式（前后 4 个浅色模块）
	for y := 0; y < size; y++ {
		bits := 0
		for x := 0; x < size; x++ {
			bits = (bits << 1) | b2i(m.modules[y][x])
			if x >= 10 {
				low := bits & 0x7FF
				if low == 0x5D0 || low == 0x05D {
					result += 40
				}
			}
		}
	}
	for x := 0; x < size; x++ {
		bits := 0
		for y := 0; y < size; y++ {
			bits = (bits << 1) | b2i(m.modules[y][x])
			if y >= 10 {
				low := bits & 0x7FF
				if low == 0x5D0 || low == 0x05D {
					result += 40
				}
			}
		}
	}
	// 规则 4：黑白模块比例偏离 50%
	dark := 0
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if m.modules[y][x] {
				dark++
			}
		}
	}
	total := size * size
	// k = floor(|深色比例 - 50%| / 5%)，每档 10 分
	k := int(math.Abs(float64(dark*20-total*10))) / total
	result += k * 10
	return result
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// countN1 统计 runHistory 里连续 1 的长度对应的惩罚（>=5 才计分）。
func countN1(history int) int {
	count := 0
	for i := 0; i < 11; i++ {
		if history&(1<<uint(i)) == 0 {
			break
		}
		count++
	}
	if count > 5 {
		return 3 + (count - 5)
	}
	return 0
}

// encodeQR 把 data 编码成 QR 矩阵。
func encodeQR(data []byte) (*qrMatrix, error) {
	ver, err := chooseQRVersion(data)
	if err != nil {
		return nil, err
	}

	// 1. 编码数据位
	bb := &bitBuffer{}
	bb.appendBits(0b0100, 4) // 字节模式
	countBits := 8
	if ver >= 10 {
		countBits = 16
	}
	bb.appendBits(len(data), countBits)
	for _, b := range data {
		bb.appendBits(int(b), 8)
	}

	// 终止符 + 补零到字节边界 + 交替填充码字
	capacityBits := dataCodewords(ver) * 8
	for len(bb.bits) < capacityBits && len(bb.bits) < capacityBits-0 {
		if len(bb.bits) >= capacityBits {
			break
		}
		term := 4
		if capacityBits-len(bb.bits) < term {
			term = capacityBits - len(bb.bits)
		}
		for i := 0; i < term; i++ {
			bb.bits = append(bb.bits, false)
		}
		break
	}
	for len(bb.bits)%8 != 0 {
		bb.bits = append(bb.bits, false)
	}
	pad := byte(0xec)
	for len(bb.bits) < capacityBits {
		bb.appendBits(int(pad), 8)
		pad ^= 0xec ^ 0x11
	}

	// 转码字
	dataBytes := make([]byte, len(bb.bits)/8)
	for i, bit := range bb.bits {
		if bit {
			dataBytes[i/8] |= 1 << uint(7-(i%8))
		}
	}

	// 2. 分块 + RS 纠错 + 交织
	numBlocks := numBlocksM[ver]
	numECC := eccPerBlockM[ver]
	shortBlocks := numBlocks - rawDataModules(ver)/8%numBlocks
	shortLen := dataCodewords(ver) / numBlocks

	rawBlocks := make([][]byte, numBlocks)
	eccBlocks := make([][]byte, numBlocks)
	divisor := rsDivisor(numECC)
	idx := 0
	for i := 0; i < numBlocks; i++ {
		lenData := shortLen
		if i >= shortBlocks {
			lenData++
		}
		rawBlocks[i] = append([]byte(nil), dataBytes[idx:idx+lenData]...)
		idx += lenData
		eccBlocks[i] = rsRemainder(rawBlocks[i], divisor)
	}

	// 交织数据码字
	var allData []byte
	maxDataLen := shortLen + 1
	for j := 0; j < maxDataLen; j++ {
		for i := 0; i < numBlocks; i++ {
			if j < len(rawBlocks[i]) {
				allData = append(allData, rawBlocks[i][j])
			}
		}
	}
	for j := 0; j < numECC; j++ {
		for i := 0; i < numBlocks; i++ {
			allData = append(allData, eccBlocks[i][j])
		}
	}

	// 3. 构建矩阵，选最佳掩码
	bestMask := 0
	bestScore := math.MaxInt32
	var best *qrMatrix
	for mask := 0; mask < 8; mask++ {
		m := newQRMatrix(ver)
		m.drawFunctionPatterns(ver)
		m.drawCodewords(allData, mask)
		m.drawFormatBits(mask)
		score := m.penaltyScore()
		if score < bestScore {
			bestScore, bestMask, best = score, mask, m
		}
	}
	_ = bestMask
	return best, nil
}

// qrToSVG 把 QR 矩阵渲染成 SVG 字符串（scale 为每模块像素数）。
func qrToSVG(qr *qrMatrix, scale int) string {
	if scale <= 0 {
		scale = 5
	}
	size := qr.size
	quiet := 4 // 静默区
	dim := (size + quiet*2) * scale
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, dim, dim, dim, dim)
	b.WriteString(`<rect width="100%" height="100%" fill="#fff"/>`)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if qr.modules[y][x] {
				fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" fill="#000"/>`,
					(x+quiet)*scale, (y+quiet)*scale, scale, scale)
			}
		}
	}
	b.WriteString(`</svg>`)
	return b.String()
}
