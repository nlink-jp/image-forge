package engine

import (
	"fmt"
	"image"
)

// imagePixels flattens img to the interleaved U8 layout sd.cpp's image tensors
// use ([channels, width, height], channel fastest, rows top to bottom): RGB
// for channels 3, the red channel alone for a 1-channel mask.
func imagePixels(img image.Image, channels int) ([]byte, int, int) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	pix := make([]byte, 0, w*h*channels)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			if channels == 1 {
				pix = append(pix, byte(r>>8))
				continue
			}
			pix = append(pix, byte(r>>8), byte(g>>8), byte(bl>>8))
		}
	}
	return pix, w, h
}

// nrgbaFromPixels turns an interleaved RGB, RGBA or gray buffer back into an
// image for PNG encoding.
func nrgbaFromPixels(raw []byte, ch, w, h int) (*image.NRGBA, error) {
	if len(raw) < ch*w*h {
		return nil, fmt.Errorf("sdcpp: image buffer holds %d bytes, want %d", len(raw), ch*w*h)
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			si, di := (y*w+x)*ch, img.PixOffset(x, y)
			switch ch {
			case 3:
				img.Pix[di], img.Pix[di+1], img.Pix[di+2], img.Pix[di+3] = raw[si], raw[si+1], raw[si+2], 255
			case 4:
				copy(img.Pix[di:di+4], raw[si:si+4])
			case 1:
				img.Pix[di], img.Pix[di+1], img.Pix[di+2], img.Pix[di+3] = raw[si], raw[si], raw[si], 255
			default:
				return nil, fmt.Errorf("sdcpp: unsupported channel count %d", ch)
			}
		}
	}
	return img, nil
}
