package main

import (
	"os"

	"github.com/steadyspacecorp/openroutines/internal/harness"
)

func main() {
	os.Exit(harness.Main(os.Stdout, os.Stderr))
}
