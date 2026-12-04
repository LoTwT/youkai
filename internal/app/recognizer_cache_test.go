package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"image"
	"math"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/LoTwT/youkai/internal/recognition"
	"github.com/LoTwT/youkai/internal/scan"
)

type stubOCRLineFunc func(context.Context, image.Image) (recognition.Result, error)

func (f stubOCRLineFunc) Recognize(ctx context.Context, img image.Image) (recognition.Result, error) {
	return f(ctx, img)
}

func (stubOCRLineFunc) Close() error { return nil }

type stubClosingOCRLine struct {
	stubOCRLineFunc
	close func() error
}

func (s stubClosingOCRLine) Close() error { return s.close() }

func TestLineRecognizerClearsCacheAndDelegatesAfterClose(t *testing.T) {
	ctx := context.Background()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	calls := 0
	closed := false
	r := &lineRecognizer{rec: stubClosingOCRLine{
		stubOCRLineFunc: func(context.Context, image.Image) (recognition.Result, error) {
			calls++
			if closed {
				return recognition.Result{}, recognition.ErrClosed
			}
			return recognition.Result{Text: "Cached"}, nil
		},
		close: func() error {
			closed = true
			return nil
		},
	}}
	if _, err := r.recognizeLine(ctx, img); err != nil || len(r.cache) != 1 {
		t.Fatalf("before Close: err=%v, cache entries=%d, want one cached result", err, len(r.cache))
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if len(r.cache) != 0 {
		t.Fatalf("after Close: cache entries=%d, want 0", len(r.cache))
	}
	if _, err := r.recognizeLine(ctx, img); !errors.Is(err, recognition.ErrClosed) || calls != 2 {
		t.Fatalf("after Close: err=%v, calls=%d, want ErrClosed from the second underlying call", err, calls)
	}
}

func TestLineRecognizerCachesExactPixels(t *testing.T) {
	ctx := context.Background()
	calls := 0
	r := &lineRecognizer{rec: stubOCRLineFunc(func(context.Context, image.Image) (recognition.Result, error) {
		calls++
		return recognition.Result{Text: "Line", Score: float64(calls) / 10}, nil
	})}
	recognize := func(img image.Image, role string) RecognizedLine {
		t.Helper()
		var lines []RecognizedLine
		err := r.Recognize(ctx, scan.Task{Observation: Observation{Lines: []LineCrop{{Role: role, Image: img}}}},
			func(_ scan.ID, _ scan.Seq, rec scan.Recognition) error {
				lines = rec.Result.(RecognitionResult).Lines
				return nil
			})
		if err != nil || len(lines) != 1 {
			t.Fatalf("Recognize = %v, %v; want one line", lines, err)
		}
		return lines[0]
	}

	first := image.NewRGBA(image.Rect(0, 0, 2, 1))
	want := RecognizedLine{Role: "first", Text: "Line", Score: 0.1}
	if got := recognize(first, "first"); got != want || calls != 1 {
		t.Fatalf("first result = %+v, calls = %d; want %+v, 1 call", got, calls, want)
	}
	want.Role = "repeat"
	if got := recognize(image.NewRGBA(first.Rect), "repeat"); got != want || calls != 1 {
		t.Fatalf("cached result = %+v, calls = %d; want %+v, 1 call", got, calls, want)
	}
	if got := recognize(image.NewRGBA(image.Rect(0, 0, 1, 2)), "reshaped"); got.Score != 0.2 || calls != 2 {
		t.Fatalf("reshaped bytes result = %+v, calls = %d; want a second inference", got, calls)
	}
	first.Pix[0] = 1
	if got := recognize(first, "changed"); got.Score != 0.3 || calls != 3 {
		t.Fatalf("changed pixels result = %+v, calls = %d; want a third inference", got, calls)
	}
	if got := recognize(image.NewRGBA(first.Rect), "repeat"); got != want || calls != 3 {
		t.Fatalf("result for original pixels = %+v, calls = %d; want %+v, 3 calls", got, calls, want)
	}
}

func TestLineRecognizerCachesTightSubImageVisiblePixels(t *testing.T) {
	ctx := context.Background()
	parent := image.NewRGBA(image.Rect(4, 5, 6, 8))
	parent.Pix[0], parent.Pix[8], parent.Pix[16] = 10, 20, 30
	sub := parent.SubImage(image.Rect(4, 6, 6, 7))
	copyOfSub := image.NewRGBA(image.Rect(0, 0, 2, 1))
	copy(copyOfSub.Pix, sub.(*image.RGBA).Pix)
	calls := 0
	r := &lineRecognizer{rec: stubOCRLineFunc(func(_ context.Context, img image.Image) (recognition.Result, error) {
		calls++
		return recognition.Result{Score: float64(img.(*image.RGBA).RGBAAt(img.Bounds().Min.X, img.Bounds().Min.Y).R)}, nil
	})}
	if got, err := r.recognizeLine(ctx, sub); err != nil || got.Score != 20 || calls != 1 {
		t.Fatalf("sub-image result = %+v, %v, calls = %d; want first inference of the visible row", got, err, calls)
	}
	parent.Pix[0], parent.Pix[16] = 50, 60
	for _, img := range []image.Image{sub, copyOfSub} {
		if got, err := r.recognizeLine(ctx, img); err != nil || got.Score != 20 || calls != 1 {
			t.Fatalf("cached result = %+v, %v, calls = %d; want a hit for the visible row", got, err, calls)
		}
	}
}

func TestLineRecognizerBypassesUnsupportedCacheInputs(t *testing.T) {
	parent := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for name, input := range map[string]image.Image{
		"non-RGBA":         image.NewNRGBA(image.Rect(0, 0, 1, 1)),
		"nil":              nil,
		"typed nil":        (*image.RGBA)(nil),
		"empty":            &image.RGBA{},
		"non-tight stride": parent.SubImage(image.Rect(1, 0, 2, 2)),
		"truncated":        &image.RGBA{Pix: make([]byte, 7), Stride: 4, Rect: image.Rect(0, 0, 1, 2)},
		"size overflow":    &image.RGBA{Pix: make([]byte, 4), Stride: 4, Rect: image.Rect(0, 0, 1, math.MaxInt/2+2)},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			r := &lineRecognizer{rec: stubOCRLineFunc(func(_ context.Context, got image.Image) (recognition.Result, error) {
				calls++
				if got != input {
					t.Fatalf("underlying recognizer got %T %p, want %T %p", got, got, input, input)
				}
				return recognition.Result{}, nil
			})}
			for range 2 {
				if _, err := r.recognizeLine(context.Background(), input); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 2 || len(r.cache) != 0 {
				t.Fatalf("underlying calls = %d, cache entries = %d; want 2 calls and an empty cache", calls, len(r.cache))
			}
		})
	}
}

func TestLineRecognizerRetriesFailedInference(t *testing.T) {
	ctx := context.Background()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	inferenceErr := errors.New("inference failed")
	want := recognition.Result{Text: "Retried", Score: 0.95}
	calls := 0
	r := &lineRecognizer{rec: stubOCRLineFunc(func(context.Context, image.Image) (recognition.Result, error) {
		calls++
		if calls == 1 {
			return recognition.Result{}, inferenceErr
		}
		return want, nil
	})}
	if _, err := r.recognizeLine(ctx, img); !errors.Is(err, inferenceErr) {
		t.Fatalf("first error = %v, want %v", err, inferenceErr)
	}
	for range 2 {
		if got, err := r.recognizeLine(ctx, img); err != nil || got != want || calls != 2 {
			t.Fatalf("result = %+v, %v, calls = %d; want %+v after one retry", got, err, calls, want)
		}
	}
}

func TestLineRecognizerChecksContextOnCacheHit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	calls := 0
	r := &lineRecognizer{rec: stubOCRLineFunc(func(context.Context, image.Image) (recognition.Result, error) {
		calls++
		return recognition.Result{Text: "Cached", Score: 0.9}, nil
	})}
	if _, err := r.recognizeLine(ctx, img); err != nil {
		t.Fatal(err)
	}
	cancel()
	if got, err := r.recognizeLine(ctx, img); !errors.Is(err, context.Canceled) || got != (recognition.Result{}) || calls != 1 {
		t.Fatalf("canceled result = %+v, %v, calls = %d; want an empty result and context.Canceled without retrying", got, err, calls)
	}
}

func TestLineRecognizerVerifiesPixelsOnDigestMatch(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	key := ocrLineKey{size: img.Rect.Size(), digest: sha256.Sum256(img.Pix)}
	want := recognition.Result{Text: "Exact"}
	// Seed the state that a digest collision would produce.
	r := &lineRecognizer{
		rec: stubOCRLineFunc(func(context.Context, image.Image) (recognition.Result, error) { return want, nil }),
		cache: map[ocrLineKey]cachedOCRLine{
			key: {pixels: []byte{1, 0, 0, 0}, result: recognition.Result{Text: "Other pixels"}},
		},
	}
	if got, err := r.recognizeLine(context.Background(), img); err != nil || got != want {
		t.Fatalf("result = %+v, %v; want %+v from fresh inference", got, err, want)
	}
}

func TestLineRecognizerRotatesCacheGenerationsOnOverflow(t *testing.T) {
	ctx := context.Background()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	calls := 0
	r := &lineRecognizer{rec: stubOCRLineFunc(func(context.Context, image.Image) (recognition.Result, error) {
		calls++
		return recognition.Result{}, nil
	})}
	recognize := func(i int) {
		t.Helper()
		img.Pix[0], img.Pix[1] = byte(i), byte(i>>8)
		if _, err := r.recognizeLine(ctx, img); err != nil {
			t.Fatal(err)
		}
	}
	for i := range ocrLineCacheCapacity {
		recognize(i)
	}
	recognize(0)
	if len(r.cache) != ocrLineCacheCapacity || calls != ocrLineCacheCapacity {
		t.Fatalf("at capacity: entries = %d, calls = %d; want %d of each", len(r.cache), calls, ocrLineCacheCapacity)
	}
	// Overflow rotates active generation into prevCache instead of wiping hot entries.
	recognize(ocrLineCacheCapacity)
	recognize(ocrLineCacheCapacity)
	if len(r.cache) != 1 || len(r.prevCache) != ocrLineCacheCapacity || calls != ocrLineCacheCapacity+1 {
		t.Fatalf("after first rotation: active=%d prev=%d calls=%d", len(r.cache), len(r.prevCache), calls)
	}
	// Hot key 0 is promoted from prevCache without re-running inference.
	recognize(0)
	if len(r.cache) != 2 || calls != ocrLineCacheCapacity+1 {
		t.Fatalf("after promoting hot key: active=%d calls=%d; want 2 and %d", len(r.cache), calls, ocrLineCacheCapacity+1)
	}
	// Fill another full generation; cold key 1 is now evicted while promoted key 0 survives in prevCache.
	for i := ocrLineCacheCapacity + 1; i < 2*ocrLineCacheCapacity; i++ {
		recognize(i)
	}
	recognize(0)
	if calls != 2*ocrLineCacheCapacity {
		t.Fatalf("promoted hot key 0 missed after second rotation: calls=%d want %d", calls, 2*ocrLineCacheCapacity)
	}
	recognize(1)
	if calls != 2*ocrLineCacheCapacity+1 {
		t.Fatalf("cold key 1 was not evicted after two generations: calls=%d want %d", calls, 2*ocrLineCacheCapacity+1)
	}
}

func TestLineRecognizerCachesConcurrently(t *testing.T) {
	const workers = 16
	ctx := context.Background()
	shared := image.NewRGBA(image.Rect(0, 0, 1, 1))
	var calls atomic.Int32
	r := &lineRecognizer{rec: stubOCRLineFunc(func(_ context.Context, img image.Image) (recognition.Result, error) {
		calls.Add(1)
		return recognition.Result{Score: float64(img.(*image.RGBA).Pix[0])}, nil
	})}
	if _, err := r.recognizeLine(ctx, shared); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			img := image.NewRGBA(shared.Rect)
			img.Pix[0] = byte(i + 1)
			<-start
			for _, input := range []*image.RGBA{img, shared, img} {
				if got, err := r.recognizeLine(ctx, input); err != nil || got.Score != float64(input.Pix[0]) {
					t.Errorf("worker %d: result = %+v, %v; want score %d", i, got, err, input.Pix[0])
				}
			}
		})
	}
	close(start)
	wg.Wait()
	if got := calls.Load(); got != workers+1 {
		t.Fatalf("underlying calls = %d, want %d", got, workers+1)
	}
}
