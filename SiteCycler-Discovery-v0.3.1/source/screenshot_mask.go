package main

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
)

// Mask only the actual credential/redaction field rectangles and external
// iframe rectangles. The rest of the page is still available for learning.
func maskScreenshot(pngBytes []byte, info SnapshotSummary) ([]byte, error) {
	if len(info.MaskRects) == 0 {
		return pngBytes, nil
	}
	source, e := png.Decode(bytes.NewReader(pngBytes))
	if e != nil {
		return nil, e
	}
	bound := source.Bounds()
	imageOut := image.NewRGBA(bound)
	draw.Draw(imageOut, bound, source, bound.Min, draw.Src)
	sx, sy := 1.0, 1.0
	if info.Viewport.Width > 0 {
		sx = float64(bound.Dx()) / info.Viewport.Width
	}
	if info.Viewport.Height > 0 {
		sy = float64(bound.Dy()) / info.Viewport.Height
	}
	for _, r := range info.MaskRects {
		if r.W <= 0 || r.H <= 0 || math.IsNaN(r.X) || math.IsNaN(r.Y) || math.IsNaN(r.W) || math.IsNaN(r.H) {
			continue
		}
		box := image.Rect(int(math.Floor(r.X*sx)), int(math.Floor(r.Y*sy)), int(math.Ceil((r.X+r.W)*sx)), int(math.Ceil((r.Y+r.H)*sy)))
		box = box.Intersect(bound)
		if !box.Empty() {
			draw.Draw(imageOut, box, &image.Uniform{C: color.RGBA{R: 30, G: 40, B: 53, A: 255}}, image.Point{}, draw.Src)
		}
	}
	var out bytes.Buffer
	if e = png.Encode(&out, imageOut); e != nil {
		return nil, e
	}
	return out.Bytes(), nil
}
