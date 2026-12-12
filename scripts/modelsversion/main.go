// Command modelsversion prints the version (1 or 2) of a models.yaml file using config.ReadModelsFile and config.ParseModelsVersion.
package main

import (
	"fmt"
	"os"

	"github.com/strigov/strigov-locallm/internal/config"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: modelsversion <models.yaml>")
		os.Exit(2)
	}
	data, _, exists, err := config.ReadModelsFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if !exists {
		fmt.Fprintln(os.Stderr, "file does not exist:", os.Args[1])
		os.Exit(1)
	}
	ver, err := config.ParseModelsVersion(data)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(ver)
}
