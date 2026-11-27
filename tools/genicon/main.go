// genicon 生成应用图标 res/app.ico（多尺寸，PNG 编码的 ICO）。
// 图标内容是程序绘制的：蓝色圆角底 + 白色文件夹，不依赖任何外部素材。
//
// 用法：go run ./tools/genicon res/app.ico
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

func main() {
	out := "res/app.ico"
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	sizes := []int{16, 24, 32, 48, 64, 256}
	var images [][]byte
	for _, s := range sizes {
		var buf bytes.Buffer
		if err := png.Encode(&buf, render(s)); err != nil {
			fail(err)
		}
		images = append(images, buf.Bytes())
	}

	// ICO 文件结构：ICONDIR(6) + n × ICONDIRENTRY(16) + 各图像数据
	var ico bytes.Buffer
	binary.Write(&ico, binary.LittleEndian, [3]uint16{0, 1, uint16(len(sizes))})
	offset := 6 + 16*len(sizes)
	for i, s := range sizes {
		dim := byte(s) // 256 记为 0
		if s >= 256 {
			dim = 0
		}
		ico.Write([]byte{dim, dim, 0, 0})
		binary.Write(&ico, binary.LittleEndian, [2]uint16{1, 32})
		binary.Write(&ico, binary.LittleEndian, [2]uint32{uint32(len(images[i])), uint32(offset)})
		offset += len(images[i])
	}
	for _, img := range images {
		ico.Write(img)
	}
	if err := os.WriteFile(out, ico.Bytes(), 0o644); err != nil {
		fail(err)
	}
	fmt.Printf("已生成 %s（%d 字节，%d 个尺寸）\n", out, ico.Len(), len(sizes))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// render 以 4×4 超采样绘制 size×size 的图标，得到平滑边缘。
func render(size int) image.Image {
	const ss = 4
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var r, g, b, a float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					u := (float64(x) + (float64(sx)+0.5)/ss) / float64(size)
					v := (float64(y) + (float64(sy)+0.5)/ss) / float64(size)
					c, alpha := shade(u, v)
					r += float64(c.R) * alpha
					g += float64(c.G) * alpha
					b += float64(c.B) * alpha
					a += alpha
				}
			}
			if a > 0 {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8(r/a + 0.5), G: uint8(g/a + 0.5), B: uint8(b/a + 0.5),
					A: uint8(a/(ss*ss)*255 + 0.5),
				})
			}
		}
	}
	return img
}

// shade 返回单位坐标 (u,v) 处的颜色和不透明度。
func shade(u, v float64) (color.NRGBA, float64) {
	bg := color.NRGBA{R: 0x1F, G: 0x6F, B: 0xD6, A: 0xFF}
	white := color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}
	pale := color.NRGBA{R: 0xCF, G: 0xE2, B: 0xFA, A: 0xFF}

	if !inRoundRect(u, v, 0.04, 0.04, 0.96, 0.96, 0.20) {
		return bg, 0
	}
	// 文件夹的“标签”（左上的小凸起），颜色略浅
	if inRoundRect(u, v, 0.20, 0.27, 0.50, 0.45, 0.05) {
		return pale, 1
	}
	// 文件夹主体
	if inRoundRect(u, v, 0.20, 0.36, 0.80, 0.75, 0.06) {
		return white, 1
	}
	return bg, 1
}

// inRoundRect 判断点是否在圆角矩形内。
func inRoundRect(u, v, x0, y0, x1, y1, r float64) bool {
	if u < x0 || u > x1 || v < y0 || v > y1 {
		return false
	}
	cx := math.Max(x0+r, math.Min(u, x1-r))
	cy := math.Max(y0+r, math.Min(v, y1-r))
	dx, dy := u-cx, v-cy
	return dx*dx+dy*dy <= r*r
}
