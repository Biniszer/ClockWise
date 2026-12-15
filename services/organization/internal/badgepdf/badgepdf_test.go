package badgepdf

import (
	"bytes"
	"fmt"
	"regexp"
	"testing"
)

var page = regexp.MustCompile(`/Type /Page\b[^s]`)

func cards(n int) []Card {
	out := make([]Card, n)
	for i := range out {
		out[i] = Card{FirstName: "Zażółć", LastName: fmt.Sprintf("Gęślą-Jaźń-Bardzo-Długie-Nazwisko %d", i), EmployeeNumber: fmt.Sprintf("E%05d", i),
			QR: "AQEjRWeJq83vASNFZ4mrze8BI0VniavN7wEjRWeJq83vASNFZ4mrze8BI0VniavN7wEjRWeJq83vASNFZ4mrze8BI0VniavN7wEjRWeJq83vASNFZ4mrze8BI0VniavN7wEjRWeJq83vASNFZ4"}
	}
	return out
}

func TestA4PutsTenCardsOnAPageAndCardOnePerPage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		layout Layout
		cards  int
		pages  int
	}{{LayoutA4, 11, 2}, {LayoutA4, 10, 1}, {LayoutCard, 3, 3}} {
		pdf, err := Render(cards(c.cards), c.layout)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(page.FindAll(pdf, -1)); got != c.pages || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
			t.Errorf("%s × %d: %d pages", c.layout, c.cards, got)
		}
	}
}
