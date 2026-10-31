// Package img decodes covers and makes thumbnails with the standard library
// only (ADR 0002): JPEG and PNG in, JPEG out.
package img

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
)

// ThumbWidth is the width of catalog thumbnails.
const ThumbWidth = 300

// ToJPEG re-encodes any supported image as JPEG at full size.
func ToJPEG(r io.Reader) ([]byte, error) {
	im, _, err := image.Decode(r)
	if err != nil {
		return nil, err
	}
	return encode(im)
}

// Thumbnail decodes the image and scales it to ThumbWidth, keeping the
// aspect ratio. Images already narrower are re-encoded as they are.
func Thumbnail(r io.Reader) ([]byte, error) {
	im, _, err := image.Decode(r)
	if err != nil {
		return nil, err
	}
	b := im.Bounds()
	if b.Dx() <= ThumbWidth {
		return encode(im)
	}
	h := b.Dy() * ThumbWidth / b.Dx()
	if h < 1 {
		h = 1
	}
	return encode(scale(im, ThumbWidth, h))
}

func encode(im image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, im, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// scale is a box filter: every destination pixel averages the source
// pixels it covers. Good enough for downscaling covers.
func scale(src image.Image, w, h int) *image.RGBA {
	sb := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sy0 := sb.Min.Y + y*sb.Dy()/h
		sy1 := sb.Min.Y + (y+1)*sb.Dy()/h
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		for x := 0; x < w; x++ {
			sx0 := sb.Min.X + x*sb.Dx()/w
			sx1 := sb.Min.X + (x+1)*sb.Dx()/w
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			var r, g, b, a, n uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA()
					r += uint64(cr)
					g += uint64(cg)
					b += uint64(cb)
					a += uint64(ca)
					n++
				}
			}
			dst.Set(x, y, color.RGBA64{R: uint16(r / n), G: uint16(g / n), B: uint16(b / n), A: uint16(a / n)})
		}
	}
	return dst
}
