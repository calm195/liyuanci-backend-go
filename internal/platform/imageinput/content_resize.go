package imageinput

import (
	"image"
	"image/color"
	"math"

	"golang.org/x/image/draw"
)

// resizeContent 保留 Catmull-Rom 的取样、预乘透明度与舍入规则。
// 同键重试必须生成相同字节，哪怕旧进程只写入了部分 COS 对象。中间像素只保留最近的源行。
func resizeContent(dst *image.RGBA, src image.Image) {
	w, h := dst.Bounds().Dx(), dst.Bounds().Dy()
	bounds := src.Bounds()
	horizontal := contentResizeAxis(w, bounds.Dx())
	vertical := contentResizeAxis(h, bounds.Dy())
	const cachedRows = 32
	cache := make([][4]float64, w*min(cachedRows, bounds.Dy()))
	rows := make([]int, len(cache)/w)
	getPixel := contentPixelReader(src)
	readRow := contentRowReader(src, getPixel)
	opaque := contentOpaqueFastPath(src)
	var sourceRow []color.RGBA64
	if bounds.Dx() <= maxCachedResizeAxis {
		sourceRow = make([]color.RGBA64, bounds.Dx())
	}
	sums := make([][4]float64, w)
	for y, window := range vertical {
		clear(sums)
		for sy := window.first; sy < window.end; sy++ {
			weight := window.weight(sy)
			if weight == 0 {
				continue
			}
			slot := sy % len(rows)
			row := cache[slot*w : (slot+1)*w]
			if rows[slot] != sy+1 {
				ySrc := bounds.Min.Y + sy
				if sourceRow != nil {
					readRow(sourceRow, ySrc)
				}
				resizeContentRow(row, horizontal, sourceRow, getPixel, bounds.Min.X, ySrc, opaque)
				rows[slot] = sy + 1
			}
			for x, pixel := range row {
				sums[x][0] += float64(pixel[0] * weight)
				sums[x][1] += float64(pixel[1] * weight)
				sums[x][2] += float64(pixel[2] * weight)
				sums[x][3] += float64(pixel[3] * weight)
			}
		}
		for x, p := range sums {
			offset := y*dst.Stride + x*4
			for channel := range 3 {
				dst.Pix[offset+channel] = contentResizeByte(min(p[channel], p[3]) * window.inverse)
			}
			dst.Pix[offset+3] = contentResizeByte(p[3] * window.inverse)
		}
	}
}

func contentRowReader(src image.Image, getPixel func(int, int) color.RGBA64) func([]color.RGBA64, int) {
	left := src.Bounds().Min.X
	if jpeg, ok := src.(*image.YCbCr); ok && jpeg.SubsampleRatio == image.YCbCrSubsampleRatio420 && left >= 0 {
		// 手机 JPEG 通常以 4:2:0 保存，每行共享色度样本。行起点只计算一次。
		return func(row []color.RGBA64, y int) {
			luma := jpeg.Y[jpeg.YOffset(left, y):][:len(row)]
			chroma := jpeg.COffset(left, y)
			cb, cr := jpeg.Cb[chroma:], jpeg.Cr[chroma:]
			parity := left & 1
			for x, value := range luma {
				i := (x + parity) / 2
				r, g, b, _ := (color.YCbCr{Y: value, Cb: cb[i], Cr: cr[i]}).RGBA()
				row[x] = color.RGBA64{R: uint16(r), G: uint16(g), B: uint16(b), A: 0xffff}
			}
		}
	}
	return func(row []color.RGBA64, y int) {
		for x := range row {
			row[x] = getPixel(left+x, y)
		}
	}
}

func contentPixelReader(src image.Image) func(int, int) color.RGBA64 {
	if pixels, ok := src.(image.RGBA64Image); ok {
		return pixels.RGBA64At
	}
	return func(x, y int) color.RGBA64 {
		r, g, b, a := src.At(x, y).RGBA()
		return color.RGBA64{R: uint16(r), G: uint16(g), B: uint16(b), A: uint16(a)}
	}
}

// 匹配 x/image 中把全不透明行直接写为 alpha=1 的专门路径。
func contentOpaqueFastPath(src image.Image) bool {
	switch pixels := src.(type) {
	case *image.Gray:
		return true
	case *image.YCbCr:
		switch pixels.SubsampleRatio {
		case image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio440:
			return true
		}
	}
	return false
}

func resizeContentRow(out [][4]float64, axis []contentResizeWindow, source []color.RGBA64, getPixel func(int, int) color.RGBA64, sx, sy int, opaque bool) {
	for x, window := range axis {
		var p contentHorizontalSum
		if source != nil {
			pixels := source[window.first:window.end]
			for i, weight := range window.weights {
				p.add(pixels[i], weight)
			}
		} else {
			for i := window.first; i < window.end; i++ {
				p.add(getPixel(sx+i, sy), window.weight(i))
			}
		}
		factor := window.inverse / 0xffff
		alpha := p.a * factor
		if opaque {
			alpha = 1
		}
		out[x] = [4]float64{p.r * factor, p.g * factor, p.b * factor, alpha}
	}
}

type contentHorizontalSum struct{ r, g, b, a float64 }

func (p *contentHorizontalSum) add(pixel color.RGBA64, weight float64) {
	p.r += float64(float64(pixel.R) * weight)
	p.g += float64(float64(pixel.G) * weight)
	p.b += float64(float64(pixel.B) * weight)
	p.a += float64(float64(pixel.A) * weight)
}

const maxCachedResizeAxis = 8192

type contentResizeWindow struct {
	first, end              int
	center, factor, inverse float64
	weights                 []float64
}

func (window contentResizeWindow) weight(i int) float64 {
	if window.weights != nil {
		return window.weights[i-window.first]
	}
	t := math.Abs((window.center - float64(i)) * window.factor)
	if t >= draw.CatmullRom.Support {
		return 0
	}
	return draw.CatmullRom.At(t)
}

func contentResizeAxis(dest, source int) []contentResizeWindow {
	scale := float64(source) / float64(dest)
	support := draw.CatmullRom.Support * max(1, scale)
	windows := make([]contentResizeWindow, dest)
	for i := range windows {
		center := float64((float64(i)+0.5)*scale) - 0.5
		window := contentResizeWindow{
			first:  max(0, int(math.Floor(center-support))),
			end:    min(source, int(math.Ceil(center+support))),
			center: center,
			factor: 1 / max(1, scale),
		}
		total := 0.0
		if source <= maxCachedResizeAxis {
			window.weights = make([]float64, window.end-window.first)
		}
		rule := window
		rule.weights = nil
		for j := window.first; j < window.end; j++ {
			weight := rule.weight(j)
			total += weight
			if window.weights != nil {
				window.weights[j-window.first] = weight
			}
		}
		window.inverse = 1 / total
		windows[i] = window
	}
	return windows
}

func contentResizeByte(value float64) byte {
	return byte(min(0xffff, max(0, int32(float64(0xffff*value)+0.5))) >> 8)
}
