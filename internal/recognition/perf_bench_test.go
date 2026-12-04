package recognition

import (
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/LoTwT/youkai/internal/ocrlayout"
)

func loadBenchDiscCrops(tb testing.TB) []image.Image {
	tb.Helper()
	names := []string{
		"disc1_name.png",
		"disc1_level.png",
		"disc1_main.png",
		"disc1_sub1.png",
		"disc1_sub2.png",
		"disc1_sub3.png",
		"disc1_sub4.png",
	}
	imgs := make([]image.Image, 0, len(names))
	for _, name := range names {
		f, err := os.Open(filepath.Join("testdata", name))
		if err != nil {
			tb.Fatalf("open %s: %v", name, err)
		}
		img, err := png.Decode(f)
		_ = f.Close()
		if err != nil {
			tb.Fatalf("decode %s: %v", name, err)
		}
		imgs = append(imgs, img)
	}
	return imgs
}

func benchResourcePaths(tb testing.TB) (string, string) {
	tb.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		tb.Fatalf("abs root: %v", err)
	}
	var libRel string
	switch runtime.GOOS {
	case "darwin":
		libRel = filepath.Join("resources", "darwin-arm64", "onnxruntime", ocrlayout.RuntimeLibName("darwin"))
	case "windows":
		libRel = filepath.Join("resources", "windows-amd64", "onnxruntime", "onnxruntime.dll")
	default:
		tb.Skipf("unsupported benchmark platform %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	libPath := filepath.Join(root, libRel)
	modelPath := filepath.Join(root, "resources", "models", "PP-OCRv6_rec_small.onnx")
	if _, err := os.Stat(libPath); err != nil {
		tb.Skipf("ONNX runtime library missing: %v", err)
	}
	if _, err := os.Stat(modelPath); err != nil {
		tb.Skipf("recognition model missing: %v", err)
	}
	return libPath, modelPath
}

func BenchmarkPreprocess7Lines(b *testing.B) {
	imgs := loadBenchDiscCrops(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, img := range imgs {
			if _, _, err := preprocess(img); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkRecognize7LinesSequential(b *testing.B) {
	libPath, modelPath := benchResourcePaths(b)
	imgs := loadBenchDiscCrops(b)
	rec, err := New(Resources{LibraryPath: libPath, ModelPath: modelPath})
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		_ = rec.Close()
	}()
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, img := range imgs {
			if _, err := rec.Recognize(ctx, img); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkRecognize7LinesParallelPerLine(b *testing.B) {
	libPath, modelPath := benchResourcePaths(b)
	imgs := loadBenchDiscCrops(b)
	rec, err := New(Resources{LibraryPath: libPath, ModelPath: modelPath})
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		_ = rec.Close()
	}()
	ctx := context.Background()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			for _, img := range imgs {
				if _, err := rec.Recognize(ctx, img); err != nil {
					b.Error(err)
					return
				}
			}
		}
	})
}

func TestRecognizeConcurrentMatchesSequential(t *testing.T) {
	libPath, modelPath := benchResourcePaths(t)
	imgs := loadBenchDiscCrops(t)
	rec, err := New(Resources{LibraryPath: libPath, ModelPath: modelPath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = rec.Close()
	}()
	ctx := context.Background()
	seq := make([]Result, len(imgs))
	for i, img := range imgs {
		res, err := rec.Recognize(ctx, img)
		if err != nil {
			t.Fatalf("Recognize(%d): %v", i, err)
		}
		seq[i] = res
	}
	got := make([]Result, len(imgs))
	errs := make([]error, len(imgs))
	var wg sync.WaitGroup
	for i, img := range imgs {
		wg.Add(1)
		go func(idx int, crop image.Image) {
			defer wg.Done()
			got[idx], errs[idx] = rec.Recognize(ctx, crop)
		}(i, img)
	}
	wg.Wait()
	for i := range seq {
		if errs[i] != nil {
			t.Fatalf("concurrent Recognize(%d): %v", i, errs[i])
		}
		if got[i].Text != seq[i].Text {
			t.Errorf("line %d text mismatch: concurrent=%q seq=%q (scores %.4f vs %.4f)",
				i, got[i].Text, seq[i].Text, got[i].Score, seq[i].Score)
		}
	}
}
