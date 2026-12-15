package reports

import (
	_ "embed"
	"encoding/csv"
	"fmt"
	"html/template"
	"io"
	"strconv"

	"github.com/signintech/gopdf"
	"github.com/xuri/excelize/v2"
)

const (
	MaxPrintRows = 10000
	MaxSheetRows = 1048575
)

//go:embed fonts/DejaVuSansCondensed.ttf
var font []byte

func (c Cell) String() string {
	switch {
	case c.Text != nil:
		return *c.Text
	case c.Number != nil:
		v := *c.Number
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return strconv.FormatFloat(v, 'f', 2, 64)
	}
	return ""
}

func labels(columns []Column) []string {
	out := make([]string, len(columns))
	for i, c := range columns {
		out[i] = c.Label
	}
	return out
}

func WriteCSV(w io.Writer, columns []Column, read func(func(Row) error) error) error {
	out := csv.NewWriter(w)
	if err := out.Write(labels(columns)); err != nil {
		return err
	}
	err := read(func(r Row) error {
		record := make([]string, len(r.Cells))
		for i, c := range r.Cells {
			record[i] = c.String()
		}
		return out.Write(record)
	})
	if err != nil {
		return err
	}
	out.Flush()
	return out.Error()
}

func WriteXLSX(w io.Writer, columns []Column, read func(func(Row) error) error) error {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	sw, err := f.NewStreamWriter("Sheet1")
	if err != nil {
		return err
	}
	header := make([]any, len(columns))
	for i, l := range labels(columns) {
		header[i] = l
	}
	if err := sw.SetRow("A1", header); err != nil {
		return err
	}
	n := 1
	err = read(func(r Row) error {
		n++
		values := make([]any, len(r.Cells))
		for i, c := range r.Cells {
			switch {
			case c.Number != nil:
				values[i] = *c.Number
			case c.Text != nil:
				values[i] = *c.Text
			}
		}
		cell, err := excelize.CoordinatesToCellName(1, n)
		if err != nil {
			return err
		}
		return sw.SetRow(cell, values)
	})
	if err != nil {
		return err
	}
	if err := sw.Flush(); err != nil {
		return err
	}
	return f.Write(w)
}

var page = template.Must(template.New("report").Parse(`<!doctype html>
<html lang="pl"><head><meta charset="utf-8"><title>{{.Title}}</title>
<style>body{font-family:sans-serif}table{border-collapse:collapse}td,th{border:1px solid #999;padding:2px 6px}
tr.subtotal,tr.total{font-weight:bold}td.n{text-align:right}</style></head><body>
<h1>{{.Title}}</h1><table><thead><tr>{{range .Labels}}<th>{{.}}</th>{{end}}</tr></thead><tbody>
{{range .Rows}}<tr class="{{.Kind}}">{{range .Cells}}<td{{if .Number}} class="n"{{end}}>{{.String}}</td>{{end}}</tr>
{{end}}</tbody></table></body></html>
`))

func collect(read func(func(Row) error) error) ([]Row, error) {
	var rows []Row
	err := read(func(r Row) error {
		if len(rows) == MaxPrintRows+2 {
			return fmt.Errorf("more than %d rows", MaxPrintRows)
		}
		rows = append(rows, r)
		return nil
	})
	return rows, err
}

func WriteHTML(w io.Writer, title string, columns []Column, read func(func(Row) error) error) error {
	rows, err := collect(read)
	if err != nil {
		return err
	}
	return page.Execute(w, map[string]any{"Title": title, "Labels": labels(columns), "Rows": rows})
}

func WritePDF(w io.Writer, title string, columns []Column, read func(func(Row) error) error) error {
	rows, err := collect(read)
	if err != nil {
		return err
	}
	pdf := gopdf.GoPdf{}
	size := gopdf.Rect{W: gopdf.PageSizeA4.H, H: gopdf.PageSizeA4.W}
	pdf.Start(gopdf.Config{PageSize: size})
	if err := pdf.AddTTFFontData("dejavu", font); err != nil {
		return err
	}
	const margin, line = 20.0, 14.0
	width := (size.W - 2*margin) / float64(max(len(columns), 1))
	y := size.H
	put := func(texts []string, bold bool) error {
		if y+line > size.H-margin {
			pdf.AddPage()
			y = margin
			if err := pdf.SetFont("dejavu", "", 11); err != nil {
				return err
			}
			pdf.SetXY(margin, y)
			if err := pdf.Cell(nil, title); err != nil {
				return err
			}
			y += line * 1.5
		}
		size := 8
		if bold {
			size = 9
		}
		if err := pdf.SetFont("dejavu", "", size); err != nil {
			return err
		}
		for i, t := range texts {
			pdf.SetXY(margin+float64(i)*width, y)
			if err := pdf.CellWithOption(&gopdf.Rect{W: width, H: line}, t, gopdf.CellOption{Border: gopdf.AllBorders,
				Align: gopdf.Left | gopdf.Middle}); err != nil {
				return err
			}
		}
		y += line
		return nil
	}
	if err := put(labels(columns), true); err != nil {
		return err
	}
	for _, r := range rows {
		texts := make([]string, len(r.Cells))
		for i, c := range r.Cells {
			texts[i] = c.String()
		}
		if err := put(texts, r.Kind != "row"); err != nil {
			return err
		}
	}
	_, err = pdf.WriteTo(w)
	return err
}
