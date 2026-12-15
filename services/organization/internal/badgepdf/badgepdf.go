// Package badgepdf renders badge cards (85.6 × 54 mm) as a PDF: an A4 sheet to cut or one card per page for a PVC
// card printer (brief 53).
package badgepdf

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/draw"
	"image/png"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
	"github.com/signintech/gopdf"
)

//go:embed DejaVuSansCondensed.ttf
var font []byte

//go:embed logo.png
var logoPNG []byte

type Layout string

const (
	LayoutA4   Layout = "a4"
	LayoutCard Layout = "card"
)

type Card struct {
	FirstName      string
	LastName       string
	EmployeeNumber string
	QR             string
}

const (
	cardW, cardH = 85.6, 54.0
	a4W, a4H     = 210.0, 297.0
	cols, rows   = 2, 5
	PerSheet     = cols * rows
	MaxCards     = 1000
	margin       = 4.0
	qrSize       = 40.0
	qrPixels     = 600
)

// Render draws the cards in order; a4 puts PerSheet cards on a page with thin cutting borders.
func Render(cards []Card, layout Layout) ([]byte, error) {
	logo, err := png.Decode(bytes.NewReader(logoPNG))
	if err != nil {
		return nil, fmt.Errorf("decode logo: %w", err)
	}
	pdf := gopdf.GoPdf{}
	page := gopdf.Rect{W: cardW, H: cardH}
	if layout == LayoutA4 {
		page = gopdf.Rect{W: a4W, H: a4H}
	}
	pdf.Start(gopdf.Config{Unit: gopdf.UnitMM, PageSize: page})
	if err := pdf.AddTTFFontData("dejavu", font); err != nil {
		return nil, fmt.Errorf("font: %w", err)
	}
	pdf.SetLineWidth(0.1)
	pdf.SetStrokeColor(160, 160, 160)
	for i, c := range cards {
		x, y := 0.0, 0.0
		if layout == LayoutA4 {
			slot := i % PerSheet
			if slot == 0 {
				pdf.AddPage()
			}
			x = (a4W-cols*cardW)/2 + float64(slot%cols)*cardW
			y = (a4H-rows*cardH)/2 + float64(slot/cols)*cardH
			pdf.RectFromUpperLeft(x, y, cardW, cardH)
		} else {
			pdf.AddPage()
		}
		if err := drawCard(&pdf, c, x, y, logo); err != nil {
			return nil, err
		}
	}
	var out bytes.Buffer
	if _, err := pdf.WriteTo(&out); err != nil {
		return nil, fmt.Errorf("write pdf: %w", err)
	}
	return out.Bytes(), nil
}

func drawCard(pdf *gopdf.GoPdf, c Card, x, y float64, logo image.Image) error {
	code, err := qr.Encode(c.QR, qr.M, qr.Auto)
	if err != nil {
		return fmt.Errorf("encode qr: %w", err)
	}
	scaled, err := barcode.Scale(code, qrPixels, qrPixels)
	if err != nil {
		return fmt.Errorf("scale qr: %w", err)
	}
	gray := image.NewGray(scaled.Bounds())
	draw.Draw(gray, gray.Bounds(), scaled, scaled.Bounds().Min, draw.Src)
	if err := pdf.ImageFrom(gray, x+cardW-margin-qrSize, y+(cardH-qrSize)/2, &gopdf.Rect{W: qrSize, H: qrSize}); err != nil {
		return fmt.Errorf("draw qr: %w", err)
	}
	b := logo.Bounds()
	logoW := 30.0
	if err := pdf.ImageFrom(logo, x+margin, y+margin+2, &gopdf.Rect{W: logoW, H: logoW * float64(b.Dy()) / float64(b.Dx())}); err != nil {
		return fmt.Errorf("draw logo: %w", err)
	}
	width := cardW - 3*margin - qrSize
	for _, line := range []struct {
		text string
		size float64
		top  float64
	}{{c.FirstName, 11, 22}, {c.LastName, 11, 28}, {c.EmployeeNumber, 9, 40}} {
		if err := fit(pdf, line.text, line.size, width); err != nil {
			return err
		}
		pdf.SetXY(x+margin, y+line.top)
		if err := pdf.Cell(nil, line.text); err != nil {
			return fmt.Errorf("draw text: %w", err)
		}
	}
	return nil
}

// fit sets the largest font size up to size at which text fits the width.
func fit(pdf *gopdf.GoPdf, text string, size, width float64) error {
	for ; size > 5; size -= 0.5 {
		if err := pdf.SetFont("dejavu", "", size); err != nil {
			return fmt.Errorf("font: %w", err)
		}
		if w, err := pdf.MeasureTextWidth(text); err != nil || w <= width {
			return err
		}
	}
	return nil
}
