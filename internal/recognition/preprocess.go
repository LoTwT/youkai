package recognition

import (
	"fmt"
	"image"
	"math"
)

// Fixed input geometry and the width strategy, mirroring the pinned upstream
// preprocessing exactly (docs/specs/t3-ocr-runtime-model-samples.md §固定 small
// 制品的输入与解码, which follows RapidOCR's ch_ppocr_rec at the pinned
// commit): BGR color order, height 48, linear-interpolation resize, then
// float32 CHW normalization (px/255-0.5)/0.5, and right padding with the
// normalized value 0 — not black pixels.
const (
	// inputHeight is the model's fixed input height.
	inputHeight = 48
	// baseWidth is the upstream baseline width (rec_img_shape [3,48,320]): a
	// batch's padded width is int(48 * max(320/48, batch max w/h ratio)), so a
	// single line is never padded narrower than 320 and lines wider than the
	// baseline set their own width. Upstream batches several lines and widens
	// to the batch maximum; this package recognizes one line per call, which
	// is that rule with a batch of one. Batched small-batch inference is a
	// later optimization to compare with samples (T3 §效率判断与边界).
	baseWidth = 320
)

var normLUT = func() [256]float32 {
	var lut [256]float32
	for i := 0; i < 256; i++ {
		f := float32(i) / 255
		f -= 0.5
		f /= 0.5
		lut[i] = f
	}
	return lut
}()

// preprocess converts a text-line crop into the model's normalized float32
// CHW input and returns it together with the padded width.
//
// Steps, in upstream order: convert to BGR, resize to height 48 with the
// aspect-derived width using linear interpolation (with cv2-style uint8
// rounding), normalize, and right-pad with normalized 0. The returned slice
// has length 3*48*width laid out as [C][H][W] with B first.
func preprocess(img image.Image) ([]float32, int, error) {
	if img == nil {
		return nil, 0, fmt.Errorf("%w: image is nil", ErrInvalidImage)
	}
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, 0, fmt.Errorf("%w: empty bounds %v", ErrInvalidImage, b)
	}
	ratio := float64(srcW) / float64(srcH)
	width := int(float64(inputHeight) * math.Max(float64(baseWidth)/float64(inputHeight), ratio))
	data := make([]float32, 3*inputHeight*width)
	preprocessInto(img, srcW, srcH, width, data)
	return data, width, nil
}

func preprocessInto(img image.Image, srcW, srcH, width int, data []float32) {
	bgr := imageToBGR(img, srcW, srcH)

	ratio := float64(srcW) / float64(srcH)
	resizedW := int(math.Ceil(float64(inputHeight) * ratio))
	if resizedW > width {
		resizedW = width
	}
	if resizedW < 1 {
		resizedW = 1
	}

	// Precompute horizontal interpolation indices and weights once per image
	// instead of repeating them across all 48 output rows.
	x0s := make([]int, resizedW)
	x1s := make([]int, resizedW)
	fxs := make([]float64, resizedW)
	scaleX := float64(srcW) / float64(resizedW)
	maxSrcX := float64(srcW - 1)
	for x := 0; x < resizedW; x++ {
		sx := (float64(x)+0.5)*scaleX - 0.5
		if sx < 0 {
			sx = 0
		} else if sx > maxSrcX {
			sx = maxSrcX
		}
		x0 := int(sx)
		x1 := x0 + 1
		if x1 > srcW-1 {
			x1 = srcW - 1
		}
		x0s[x] = x0 * 3
		x1s[x] = x1 * 3
		fxs[x] = sx - float64(x0)
	}

	plane := inputHeight * width
	plane1 := plane
	plane2 := 2 * plane
	scaleY := float64(srcH) / float64(inputHeight)
	maxSrcY := float64(srcH - 1)
	rowStride := srcW * 3
	for y := 0; y < inputHeight; y++ {
		sy := (float64(y)+0.5)*scaleY - 0.5
		if sy < 0 {
			sy = 0
		} else if sy > maxSrcY {
			sy = maxSrcY
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y1 > srcH-1 {
			y1 = srcH - 1
		}
		fy := sy - float64(y0)
		invFy := 1 - fy
		row0 := bgr[y0*rowStride : (y0+1)*rowStride]
		row1 := bgr[y1*rowStride : (y1+1)*rowStride]
		dstRow := y * width
		for x := 0; x < resizedW; x++ {
			ox0 := x0s[x]
			ox1 := x1s[x]
			fx := fxs[x]
			invFx := 1 - fx
			dst := dstRow + x

			// Channel 0 (B)
			v0 := (float64(row0[ox0])*invFx+float64(row0[ox1])*fx)*invFy +
				(float64(row1[ox0])*invFx+float64(row1[ox1])*fx)*fy
			if v0 < 0 {
				v0 = 0
			} else if v0 > 255 {
				v0 = 255
			}
			data[dst] = normLUT[uint8(v0+0.5)]

			// Channel 1 (G)
			v1 := (float64(row0[ox0+1])*invFx+float64(row0[ox1+1])*fx)*invFy +
				(float64(row1[ox0+1])*invFx+float64(row1[ox1+1])*fx)*fy
			if v1 < 0 {
				v1 = 0
			} else if v1 > 255 {
				v1 = 255
			}
			data[plane1+dst] = normLUT[uint8(v1+0.5)]

			// Channel 2 (R)
			v2 := (float64(row0[ox0+2])*invFx+float64(row0[ox1+2])*fx)*invFy +
				(float64(row1[ox0+2])*invFx+float64(row1[ox1+2])*fx)*fy
			if v2 < 0 {
				v2 = 0
			} else if v2 > 255 {
				v2 = 255
			}
			data[plane2+dst] = normLUT[uint8(v2+0.5)]
		}
	}
}

// imageToBGR decodes img into tightly packed BGR rows. Fast paths read
// *image.RGBA and *image.NRGBA backing buffers directly without per-pixel
// interface boxing while preserving exact color.Color.RGBA() semantics.
func imageToBGR(img image.Image, w, h int) []byte {
	b := img.Bounds()
	out := make([]byte, w*h*3)
	switch src := img.(type) {
	case *image.RGBA:
		i := 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			off := src.PixOffset(b.Min.X, y)
			row := src.Pix[off : off+w*4]
			for x := 0; x < len(row); x += 4 {
				out[i] = row[x+2]
				out[i+1] = row[x+1]
				out[i+2] = row[x]
				i += 3
			}
		}
		return out
	case *image.NRGBA:
		i := 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			off := src.PixOffset(b.Min.X, y)
			row := src.Pix[off : off+w*4]
			for x := 0; x < len(row); x += 4 {
				a := uint32(row[x+3])
				if a == 0xff {
					out[i] = row[x+2]
					out[i+1] = row[x+1]
					out[i+2] = row[x]
				} else if a == 0 {
					// out is zero-initialized
				} else {
					out[i] = byte(((uint32(row[x+2]) * 0x101 * a) / 0xff) >> 8)
					out[i+1] = byte(((uint32(row[x+1]) * 0x101 * a) / 0xff) >> 8)
					out[i+2] = byte(((uint32(row[x]) * 0x101 * a) / 0xff) >> 8)
				}
				i += 3
			}
		}
		return out
	}
	i := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			out[i] = byte(bl >> 8)
			out[i+1] = byte(g >> 8)
			out[i+2] = byte(r >> 8)
			i += 3
		}
	}
	return out
}
