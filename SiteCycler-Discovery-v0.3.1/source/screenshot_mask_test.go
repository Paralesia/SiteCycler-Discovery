package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestScreenshotMasksOnlyTargetRectangle(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			im.SetRGBA(x, y, color.RGBA{R: 255, G: 40, B: 10, A: 255})
		}
	}
	var buf bytes.Buffer
	if e := png.Encode(&buf, im); e != nil {
		t.Fatal(e)
	}
	var summary SnapshotSummary
	summary.Viewport.Width = 100
	summary.Viewport.Height = 100
	summary.MaskRects = []CaptureMask{{X: 20, Y: 20, W: 30, H: 30, Reason: "redaction-rule"}}
	b, e := maskScreenshot(buf.Bytes(), summary)
	if e != nil {
		t.Fatal(e)
	}
	decoded, e := png.Decode(bytes.NewReader(b))
	if e != nil {
		t.Fatal(e)
	}
	original := color.RGBAModel.Convert(decoded.At(5, 5)).(color.RGBA)
	secret := color.RGBAModel.Convert(decoded.At(35, 35)).(color.RGBA)
	if original.R != 255 || original.G != 40 {
		t.Fatalf("non-secret content was hidden: %+v", original)
	}
	if secret.R == 255 {
		t.Fatalf("sensitive area not masked: %+v", secret)
	}
}
