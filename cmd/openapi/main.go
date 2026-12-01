package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/henrysha/personal-media-hub/internal/api"
)

func main() {
	outPath := flag.String("out", "", "Output path for OpenAPI 3.1 JSON spec (defaults to stdout)")
	flag.Parse()

	spec, err := api.OpenAPISpec()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to generate OpenAPI spec: %v\n", err)
		os.Exit(1)
	}
	spec = append(spec, '\n')

	if *outPath == "" {
		_, _ = os.Stdout.Write(spec)
		return
	}

	if err := os.WriteFile(*outPath, spec, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "failed to write %s: %v\n", *outPath, err)
		os.Exit(1)
	}
}
