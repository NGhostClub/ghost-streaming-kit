package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "runner: no engine implementation yet")
	os.Exit(1)
}
