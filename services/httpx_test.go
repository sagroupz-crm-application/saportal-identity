package services

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeStrictJSON(t *testing.T) {
	type input struct {
		Name string `json:"name"`
	}
	for _, test := range []struct {
		name, body string
		valid      bool
	}{
		{"valid", `{"name":"SA"}`, true},
		{"unknown key", `{"name":"SA","token":"hidden"}`, false},
		{"second value", `{"name":"SA"}{"name":"other"}`, false},
		{"trailing junk", `{"name":"SA"} true`, false},
		{"empty", ``, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(test.body))
			var value input
			err := Decode(r, &value)
			if test.valid && (err != nil || value.Name != "SA") {
				t.Fatalf("valid input rejected: %#v, %v", value, err)
			}
			if !test.valid && err == nil {
				t.Fatal("invalid input accepted")
			}
		})
	}
}
