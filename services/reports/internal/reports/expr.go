package reports

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	reportsv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/reports/v1"
)

type ExpressionError struct {
	Column   string
	Position int
	Message  string
}

func (e *ExpressionError) Error() string {
	return fmt.Sprintf("column %s at %d: %s", e.Column, e.Position, e.Message)
}

type parser struct {
	text     string
	pos      int
	measures map[string]bool
	column   string
}

func ParseExpression(column, text string, measures map[string]bool) (*reportsv1.Expression, error) {
	p := &parser{text: text, measures: measures, column: column}
	e, err := p.sum()
	if err != nil {
		return nil, err
	}
	p.space()
	if p.pos < len(p.text) {
		return nil, p.fail("unexpected %q", string(p.text[p.pos]))
	}
	return e, nil
}

func (p *parser) fail(format string, args ...any) error {
	return &ExpressionError{Column: p.column, Position: p.pos, Message: fmt.Sprintf(format, args...)}
}

func (p *parser) space() {
	for p.pos < len(p.text) && p.text[p.pos] == ' ' {
		p.pos++
	}
}

func (p *parser) operator(ops string) (byte, bool) {
	p.space()
	if p.pos < len(p.text) && strings.IndexByte(ops, p.text[p.pos]) >= 0 {
		op := p.text[p.pos]
		p.pos++
		return op, true
	}
	return 0, false
}

var operators = map[byte]reportsv1.Operator{
	'+': reportsv1.Operator_OPERATOR_ADD,
	'-': reportsv1.Operator_OPERATOR_SUBTRACT,
	'*': reportsv1.Operator_OPERATOR_MULTIPLY,
	'/': reportsv1.Operator_OPERATOR_DIVIDE,
}

func binary(op byte, left, right *reportsv1.Expression) *reportsv1.Expression {
	return &reportsv1.Expression{Kind: &reportsv1.Expression_Binary{Binary: &reportsv1.Binary{
		Operator: operators[op], Left: left, Right: right}}}
}

func (p *parser) sum() (*reportsv1.Expression, error) {
	left, err := p.product()
	if err != nil {
		return nil, err
	}
	for {
		op, ok := p.operator("+-")
		if !ok {
			return left, nil
		}
		right, err := p.product()
		if err != nil {
			return nil, err
		}
		left = binary(op, left, right)
	}
}

func (p *parser) product() (*reportsv1.Expression, error) {
	left, err := p.factor()
	if err != nil {
		return nil, err
	}
	for {
		op, ok := p.operator("*/")
		if !ok {
			return left, nil
		}
		right, err := p.factor()
		if err != nil {
			return nil, err
		}
		left = binary(op, left, right)
	}
}

func constant(v float64) *reportsv1.Expression {
	return &reportsv1.Expression{Kind: &reportsv1.Expression_Constant{Constant: v}}
}

func (p *parser) factor() (*reportsv1.Expression, error) {
	if _, ok := p.operator("-"); ok {
		inner, err := p.factor()
		if err != nil {
			return nil, err
		}
		return binary('-', constant(0), inner), nil
	}
	if _, ok := p.operator("("); ok {
		inner, err := p.sum()
		if err != nil {
			return nil, err
		}
		if _, ok := p.operator(")"); !ok {
			return nil, p.fail("missing )")
		}
		return inner, nil
	}
	p.space()
	start := p.pos
	if p.pos < len(p.text) && (unicode.IsDigit(rune(p.text[p.pos])) || p.text[p.pos] == '.') {
		for p.pos < len(p.text) && (unicode.IsDigit(rune(p.text[p.pos])) || p.text[p.pos] == '.') {
			p.pos++
		}
		v, err := strconv.ParseFloat(p.text[start:p.pos], 64)
		if err != nil {
			p.pos = start
			return nil, p.fail("invalid number %q", p.text[start:p.pos])
		}
		return constant(v), nil
	}
	for p.pos < len(p.text) && (unicode.IsLetter(rune(p.text[p.pos])) || unicode.IsDigit(rune(p.text[p.pos])) ||
		p.text[p.pos] == '_' || p.text[p.pos] == '.') {
		p.pos++
	}
	if start == p.pos {
		if p.pos == len(p.text) {
			return nil, p.fail("unexpected end")
		}
		return nil, p.fail("unexpected %q", string(p.text[p.pos]))
	}
	code := p.text[start:p.pos]
	if !p.measures[code] {
		p.pos = start
		return nil, p.fail("unknown measure %q", code)
	}
	return &reportsv1.Expression{Kind: &reportsv1.Expression_Measure{Measure: code}}, nil
}

func Eval(e *reportsv1.Expression, value func(measure string) float64) (float64, bool) {
	switch k := e.GetKind().(type) {
	case *reportsv1.Expression_Measure:
		return value(k.Measure), true
	case *reportsv1.Expression_Constant:
		return k.Constant, true
	case *reportsv1.Expression_Binary:
		left, ok := Eval(k.Binary.GetLeft(), value)
		if !ok {
			return 0, false
		}
		right, ok := Eval(k.Binary.GetRight(), value)
		if !ok {
			return 0, false
		}
		switch k.Binary.GetOperator() {
		case reportsv1.Operator_OPERATOR_ADD:
			return left + right, true
		case reportsv1.Operator_OPERATOR_SUBTRACT:
			return left - right, true
		case reportsv1.Operator_OPERATOR_MULTIPLY:
			return left * right, true
		case reportsv1.Operator_OPERATOR_DIVIDE:
			if right == 0 {
				return 0, false
			}
			return left / right, true
		case reportsv1.Operator_OPERATOR_UNSPECIFIED:
		}
	}
	return 0, false
}

func Measures(e *reportsv1.Expression) []string {
	switch k := e.GetKind().(type) {
	case *reportsv1.Expression_Measure:
		return []string{k.Measure}
	case *reportsv1.Expression_Binary:
		return append(Measures(k.Binary.GetLeft()), Measures(k.Binary.GetRight())...)
	}
	return nil
}
