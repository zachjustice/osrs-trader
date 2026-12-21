// This executable proves that go build retains auth's production hashing costs.
package main

import (
	"fmt"
	"log"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func main() {
	hash, err := auth.HashPassword([]byte("correct horse battery staple"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(hash)
}
