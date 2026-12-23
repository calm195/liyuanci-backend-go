package imageinput

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestSharedImageBudget(t *testing.T) {
	for _, n := range []int{0, 1, 2, 3} {
		budget := NewSharedBudget(n)
		if (cap(budget.slot) == 2) != (n == 2) {
			t.Fatal("处理名额错误")
		}
		var dt ContentImageTimings
		ctx, stop := context.WithCancel(t.Context())
		stop()
		e := budget.run(ctx, &dt, &dt.Normalize, func() error { t.Fatal("取消后仍处理图片"); return nil })
		if !errors.Is(e, context.Canceled) || len(budget.slot) > 0 {
			t.Fatal(e)
		}
	}
}

// BenchmarkSharedImages 比较同一源图的排队与处理时间，不包含微信和对象存储。
func BenchmarkSharedImages(b *testing.B) {
	for _, edge := range []int{256, 1280, 4096} {
		src := image.NewRGBA(image.Rect(0, 0, edge, edge))
		for i := range src.Pix {
			src.Pix[i] = byte((i/4 + i/edge) % 253)
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, src, nil); err != nil {
			b.Fatal(err)
		}
		for _, slots := range []int{1, 2} {
			for _, n := range []int{1, 2, 4, 8} {
				b.Run(fmt.Sprintf("edge%d/slots%d/n%d", edge, slots, n), func(b *testing.B) {
					budget := NewSharedBudget(slots)
					var queues []time.Duration
					b.ReportAllocs()
					for b.Loop() {
						times := make([]ContentImageTimings, n)
						start := make(chan struct{})
						var wg sync.WaitGroup
						for i := range n {
							wg.Go(func() {
								<-start
								dt := &times[i]
								up, e := budget.Normalize(b.Context(), bytes.NewReader(buf.Bytes()), "image/jpeg", 8<<20, dt)
								if e != nil {
									b.Error(e)
									return
								}
								e = budget.run(b.Context(), dt, &dt.Variants, func() error {
									variants, e := makeContentVariants(up.Data)
									variants.clear()
									return e
								})
								if e != nil {
									b.Error(e)
								}
							})
						}
						close(start)
						wg.Wait()
						for _, dt := range times {
							queues = append(queues, dt.Queue)
						}
					}
					slices.Sort(queues)
					b.ReportMetric(float64(queues[(len(queues)*95+99)/100-1].Microseconds()), "queue-us-p95")
				})
			}
		}
	}
}
