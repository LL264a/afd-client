// mkico — 把 PNG 转成多尺寸 ICO (托盘/应用图标用)。
//
// 用法: go run ./build/icon-src/mkico -in appicon.png -out tray.ico
//
// 条目策略: 16/24/32/48/64 用 32bpp BMP (托盘小尺寸的兼容性最好),
// 256 用 PNG 压缩条目。缩放用 CatmullRom (golang.org/x/image/draw)。
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"

	"golang.org/x/image/draw"
)

var sizes = []int{16, 24, 32, 48, 64, 256}

func main() {
	in := flag.String("in", "", "输入 PNG (方形)")
	out := flag.String("out", "", "输出 ICO")
	flag.Parse()
	if *in == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "用法: mkico -in <png> -out <ico>")
		os.Exit(2)
	}
	src, err := decodePNG(*in)
	if err != nil {
		fatal(err)
	}

	var buf bytes.Buffer
	// ICONDIR: 保留(2) 类型(2,1=图标) 条目数(2)
	buf.Write([]byte{0, 0})
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(len(sizes)))

	type entry struct {
		data []byte
		w, h int
	}
	var entries []entry
	for _, s := range sizes {
		img := scale(src, s)
		var data []byte
		if s == 256 {
			data, err = pngEntry(img)
		} else {
			data, err = bmpEntry(img)
		}
		if err != nil {
			fatal(err)
		}
		entries = append(entries, entry{data: data, w: s, h: s})
	}

	// 目录条目紧跟 ICONDIR; 数据区紧随其后。
	offset := 6 + 16*len(entries)
	for _, e := range entries {
		b := byte(0) // 256 记作 0
		if e.w < 256 {
			b = byte(e.w)
		}
		buf.WriteByte(b)                 // 宽
		buf.WriteByte(b)                 // 高
		buf.WriteByte(0)                 // 色板数
		buf.WriteByte(0)                 // 保留
		binary.Write(&buf, binary.LittleEndian, uint16(0))
		binary.Write(&buf, binary.LittleEndian, uint16(32)) // 位深
		binary.Write(&buf, binary.LittleEndian, uint32(len(e.data)))
		binary.Write(&buf, binary.LittleEndian, uint32(offset))
		offset += len(e.data)
	}
	for _, e := range entries {
		buf.Write(e.data)
	}
	if err := os.WriteFile(*out, buf.Bytes(), 0o644); err != nil {
		fatal(err)
	}
	fmt.Printf("OK %s (%d bytes, %d sizes)\n", *out, buf.Len(), len(sizes))
}

func decodePNG(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	if b.Dx() != b.Dy() {
		return nil, fmt.Errorf("输入必须是方形 PNG, 得到 %dx%d", b.Dx(), b.Dy())
	}
	return img, nil
}

// scale: 缩放到 s×s (CatmullRom, 图标缩放质量足够)。
func scale(src image.Image, s int) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, s, s))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	return dst
}

// pngEntry: 256px 条目直接用 PNG 压缩 (Vista+ 支持)。
func pngEntry(img *image.NRGBA) ([]byte, error) {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// bmpEntry: ICO 内嵌 BMP = BITMAPINFOHEADER(biHeight=2h) + 自底向上 32bpp BGRA + 全零 AND 掩码。
func bmpEntry(img *image.NRGBA) ([]byte, error) {
	s := img.Bounds().Dx()
	var b bytes.Buffer
	// BITMAPINFOHEADER (40 字节)
	binary.Write(&b, binary.LittleEndian, uint32(40))
	binary.Write(&b, binary.LittleEndian, int32(s))
	binary.Write(&b, binary.LittleEndian, int32(2*s)) // XOR+AND 两段
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, uint16(32))
	binary.Write(&b, binary.LittleEndian, uint32(0))       // BI_RGB
	binary.Write(&b, binary.LittleEndian, uint32(s*s*4))   // 图像大小
	binary.Write(&b, binary.LittleEndian, int32(0)) // 面板调色
	binary.Write(&b, binary.LittleEndian, int32(0)) // biYPelsPerMeter
	binary.Write(&b, binary.LittleEndian, uint32(0))
	binary.Write(&b, binary.LittleEndian, uint32(0))
	// XOR 段: 自底向上 BGRA
	row := make([]byte, s*4)
	for y := s - 1; y >= 0; y-- {
		for x := 0; x < s; x++ {
			o := img.PixOffset(x, y)
			row[x*4+0] = img.Pix[o+2] // B
			row[x*4+1] = img.Pix[o+1] // G
			row[x*4+2] = img.Pix[o+0] // R
			row[x*4+3] = img.Pix[o+3] // A
		}
		b.Write(row)
	}
	// AND 段: 32bpp 带透明通道时全零即可 (每行按 32bit 对齐)
	maskRowLen := ((s + 31) / 32) * 4
	zero := make([]byte, maskRowLen)
	for y := 0; y < s; y++ {
		b.Write(zero)
	}
	return b.Bytes(), nil
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "错误:", err)
	os.Exit(1)
}
