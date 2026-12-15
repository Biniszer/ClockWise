package sheet

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/xuri/excelize/v2"
)

const unzipLimit = 64 << 20

func Read(file io.Reader, dateColumns ...string) ([][]string, error) {
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(raw, []byte("PK\x03\x04")) {
		return readXLSX(raw, dateColumns)
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	if first, _, _ := bytes.Cut(raw, []byte("\n")); bytes.Count(first, []byte(";")) > bytes.Count(first, []byte(",")) {
		reader.Comma = ';'
	}
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		return nil, errors.New("the file is neither XLSX nor valid CSV: " + err.Error())
	}
	return records, nil
}

func readXLSX(raw []byte, dateColumns []string) ([][]string, error) {
	f, err := excelize.OpenReader(bytes.NewReader(raw), excelize.Options{RawCellValue: true, UnzipSizeLimit: unzipLimit})
	if err != nil {
		return nil, errors.New("invalid XLSX file: " + err.Error())
	}
	defer func() { _ = f.Close() }()
	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, errors.New("the XLSX file has no sheets")
	}
	records, err := f.GetRows(sheets[0])
	if err != nil {
		return nil, errors.New("invalid XLSX sheet: " + err.Error())
	}
	if len(records) == 0 {
		return records, nil
	}
	for i, name := range records[0] {
		if !slices.Contains(dateColumns, name) {
			continue
		}
		for _, rec := range records[1:] {
			if i >= len(rec) {
				continue
			}
			if serial, err := strconv.ParseFloat(rec[i], 64); err == nil {
				if t, err := excelize.ExcelDateToTime(serial, false); err == nil {
					rec[i] = t.Format(time.DateOnly)
				}
			}
		}
	}
	return records, nil
}
