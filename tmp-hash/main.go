package main

import (
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

func main() {
	for _, pw := range []string{"Test1234!", "ChangeMe123!"} {
		h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
		if err != nil {
			panic(err)
		}
		fmt.Printf("%s %s\n", pw, string(h))
	}
}
