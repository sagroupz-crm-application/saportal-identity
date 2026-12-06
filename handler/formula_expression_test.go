package handler

import "testing"

func TestValidateFormulaExpression(t *testing.T) {
	fields := map[string]bool{"amount": true, "rate": true}
	valid := []string{"amount * rate", "(amount + 10) / 2", "-amount + rate * 1.5"}
	for _, expression := range valid {
		if err := validateFormulaExpression(expression, fields); err != nil {
			t.Errorf("valid %q: %v", expression, err)
		}
	}
	invalid := []string{"", "amount +", "unknown * 2", "amount; DROP TABLE users", "pow(amount,2)", "(amount", "amount ** 2"}
	for _, expression := range invalid {
		if err := validateFormulaExpression(expression, fields); err == nil {
			t.Errorf("invalid %q accepted", expression)
		}
	}
}
