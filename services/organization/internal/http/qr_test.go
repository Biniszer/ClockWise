package http

import (
	"bytes"
	"image/png"
	"strings"
	"testing"
)

const testPublicURL = "https://clockwise.test"

const testInstanceCA = "98c71e026932fd907fa8589ec80fab711ea42a2e11a1d97cd8c3a4b66f0e6ae3"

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

func TestPairingQRCarriesTheInstanceCAOnlyWhenConfigured(t *testing.T) {
	with, err := pairingQR(testPublicURL, "ABCD-EFGH", testInstanceCA)
	if err != nil || string(with) != `{"url":"https://clockwise.test","code":"ABCD-EFGH","ca":"`+testInstanceCA+`"}` {
		t.Fatalf("with CA: %s, %v", with, err)
	}
	without, err := pairingQR(testPublicURL, "ABCD-EFGH", "")
	if err != nil || string(without) != `{"url":"https://clockwise.test","code":"ABCD-EFGH"}` {
		t.Fatalf("without CA: %s, %v", without, err)
	}
}

func TestInstanceCAMustBeALowercaseSHA256(t *testing.T) {
	for _, ok := range []string{"", testInstanceCA} {
		if _, err := InstanceCA(ok); err != nil {
			t.Fatalf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"abc", strings.ToUpper(testInstanceCA), testInstanceCA + "0", "g" + testInstanceCA[1:]} {
		if _, err := InstanceCA(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}
