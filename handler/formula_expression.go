package handler

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// formulaParser accepts only arithmetic expressions over existing numeric
// custom fields. It never evaluates SQL, JavaScript or arbitrary functions.
type formulaParser struct {
	input  []rune
	pos    int
	fields map[string]bool
}

func validateFormulaExpression(expression string, numericFields map[string]bool) error {
	if strings.TrimSpace(expression) == "" || len(expression) > 500 {
		return fmt.Errorf("formula must contain 1-500 characters")
	}
	parser := &formulaParser{input: []rune(expression), fields: numericFields}
	if err := parser.expression(); err != nil {
		return err
	}
	parser.space()
	if parser.pos != len(parser.input) {
		return fmt.Errorf("unexpected formula token near %q", string(parser.input[parser.pos:]))
	}
	return nil
}

func (p *formulaParser) space() {
	for p.pos < len(p.input) && unicode.IsSpace(p.input[p.pos]) {
		p.pos++
	}
}
func (p *formulaParser) take(symbol rune) bool {
	p.space()
	if p.pos < len(p.input) && p.input[p.pos] == symbol {
		p.pos++
		return true
	}
	return false
}
func (p *formulaParser) expression() error {
	if err := p.term(); err != nil {
		return err
	}
	for {
		if p.take('+') || p.take('-') {
			if err := p.term(); err != nil {
				return err
			}
		} else {
			return nil
		}
	}
}
func (p *formulaParser) term() error {
	if err := p.factor(); err != nil {
		return err
	}
	for {
		if p.take('*') || p.take('/') {
			if err := p.factor(); err != nil {
				return err
			}
		} else {
			return nil
		}
	}
}
func (p *formulaParser) factor() error {
	p.space()
	if p.take('+') || p.take('-') {
		return p.factor()
	}
	if p.take('(') {
		if err := p.expression(); err != nil {
			return err
		}
		if !p.take(')') {
			return fmt.Errorf("formula has an unclosed parenthesis")
		}
		return nil
	}
	start := p.pos
	for p.pos < len(p.input) && unicode.IsDigit(p.input[p.pos]) {
		p.pos++
	}
	if p.pos < len(p.input) && p.input[p.pos] == '.' {
		p.pos++
		for p.pos < len(p.input) && unicode.IsDigit(p.input[p.pos]) {
			p.pos++
		}
	}
	if p.pos > start {
		if _, err := strconv.ParseFloat(string(p.input[start:p.pos]), 64); err != nil {
			return fmt.Errorf("invalid number in formula")
		}
		return nil
	}
	if p.pos < len(p.input) && (p.input[p.pos] == '_' || unicode.IsLetter(p.input[p.pos])) {
		p.pos++
		for p.pos < len(p.input) && (p.input[p.pos] == '_' || unicode.IsLetter(p.input[p.pos]) || unicode.IsDigit(p.input[p.pos])) {
			p.pos++
		}
		name := string(p.input[start:p.pos])
		if !p.fields[name] {
			return fmt.Errorf("formula field %s must reference an existing number or currency field", name)
		}
		return nil
	}
	return fmt.Errorf("expected a number, numeric field or parenthesized expression")
}
