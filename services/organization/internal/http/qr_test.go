package http

import (
	"bytes"
	"image/png"
	"testing"
)

const testPublicURL = "https://clockwise.test"

func expectQR(t *testing.T, got []byte, content string) {
	t.Helper()
	want, err := qrPNG(content)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("qr does not encode %q", content)
	}
	img, err := png.Decode(bytes.NewReader(got))
	if err != nil || img.Bounds().Dx() != qrPixels {
		t.Fatalf("qr png: %v, bounds %v", err, img)
	}
}
