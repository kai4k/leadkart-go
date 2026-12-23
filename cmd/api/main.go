// Command api is the LeadKart HTTP API: a thin entrypoint over internal/host, which wires the modules.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/leadkart/leadkart-go/cmd/internal/selfprobe"
	"github.com/leadkart/leadkart-go/internal/host"
)

func main() {
	// Distroless container HEALTHCHECK probe: the image has no shell, wget or curl, so the binary is its own probe.
	// It hits the admin listener's /alive endpoint (the public listener never carries probes).
	if len(os.Args) >= 2 && (os.Args[1] == "-healthcheck" || os.Args[1] == "--healthcheck") {
		if err := selfprobe.Healthcheck(); err != nil {
			fmt.Fprintf(os.Stderr, "leadkart-api healthcheck: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := host.Run(context.Background(), os.Stdout, os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "leadkart-api: %v\n", err)
		os.Exit(1)
	}
}
