package imageinput

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand"
	"testing"
	"time"

	"golang.org/x/image/draw"
)

func TestContentResizeMatchesExisting(t *testing.T) {
	rect := image.Rect(3, 5, 134, 112)
	ycbcr := image.NewYCbCr(rect, image.YCbCrSubsampleRatio420)
	translucent := image.NewNRGBA(rect)
	translucent16 := image.NewNRGBA64(rect)
	gray := image.NewGray(rect)
	palette := image.NewPaletted(rect, color.Palette{
		color.Transparent, color.White, color.NRGBA{R: 92, G: 127, B: 210, A: 85},
	})
	rng := rand.New(rand.NewSource(57))
	for _, pixels := range [][]byte{ycbcr.Y, ycbcr.Cb, ycbcr.Cr, translucent.Pix, translucent16.Pix, gray.Pix} {
		_, _ = rng.Read(pixels)
	}
	for i := range palette.Pix {
		palette.Pix[i] = byte(rng.Intn(len(palette.Palette)))
	}
	tall := image.NewGray(image.Rect(0, 0, 2, 9001))
	wide := image.NewGray(image.Rect(0, 0, 9001, 2))
	_, _ = rng.Read(tall.Pix)
	_, _ = rng.Read(wide.Pix)
	for _, tc := range []struct {
		name string
		src  image.Image
		size image.Point
	}{
		{"JPEG", ycbcr, image.Pt(73, 60)},
		{"PNG alpha", translucent, image.Pt(76, 62)},
		{"PNG alpha 16", translucent16, image.Pt(76, 62)},
		{"PNG palette", palette, image.Pt(51, 42)},
		{"Gray", gray, image.Pt(13, 10)},
		{"Tall", tall, image.Pt(1, 53)},
		{"Wide", wide, image.Pt(53, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := image.NewRGBA(image.Rectangle{Max: tc.size})
			want := image.NewRGBA(got.Bounds())
			draw.CatmullRom.Scale(want, want.Bounds(), tc.src, tc.src.Bounds(), draw.Src, nil)
			resizeContent(got, tc.src)
			if !bytes.Equal(got.Pix, want.Pix) {
				for i, value := range want.Pix {
					if got.Pix[i] != value {
						t.Fatalf("旧预约重试的展示图像素 %d 不一致：新 %d，旧 %d", i, got.Pix[i], value)
					}
				}
			}
		})
	}
}

func TestContentImageBudgetCancelsQueuedWork(t *testing.T) {
	budget := NewContentImageBudget()
	var first, queued ContentImageTimings
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- budget.run(context.Background(), &first, &first.Normalize, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := budget.run(ctx, &queued, &queued.Variants, func() error {
		t.Error("仍有图片解码时不能同时进入缩图阶段")
		return nil
	})
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) || queued.Queue == 0 || queued.Variants != 0 {
		t.Fatalf("排队取消与耗时记录不符：%v，%+v", err, queued)
	}
	if err := <-done; err != nil || first.Normalize == 0 {
		t.Fatalf("首笔处理未完成：%v，%+v", err, first)
	}
	if err := budget.run(context.Background(), &queued, &queued.Variants, func() error { return nil }); err != nil {
		t.Fatal("取消后应能继续使用名额", err)
	}
}

func BenchmarkContentVariants(b *testing.B) {
	var source bytes.Buffer
	pixels := image.NewYCbCr(image.Rect(0, 0, 4096, 3072), image.YCbCrSubsampleRatio420)
	rng := rand.New(rand.NewSource(59))
	for i := range pixels.Y {
		pixels.Y[i] = byte(i/121 + int(i%23)*rng.Intn(8))
	}
	for i := range pixels.Cb {
		pixels.Cb[i], pixels.Cr[i] = 91, 159
	}
	if err := jpeg.Encode(&source, pixels, &jpeg.Options{Quality: 75}); err != nil {
		b.Fatal(err)
	}
	b.Logf("JPEG %d 字节", source.Len())
	b.Run("Original", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for _, edge := range []int{720, 1600} {
				if _, _, err := Display(source.Bytes(), edge, false); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("Bounded", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			variants, err := makeContentVariants(source.Bytes())
			if err != nil {
				b.Fatal(err)
			}
			variants.clear()
		}
	})
}
