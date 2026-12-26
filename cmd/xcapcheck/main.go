// Command xcapcheck acts as a phone with a test SIM and checks that the XCAP
// server gives a user their own settings and nobody else's
// (docs/xcapcheck.md). It never changes any settings.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"vectorcore-tas/internal/config"
)

var version = "dev"

func main() {
	path := flag.String("c", "", "configuration file (config/xcapcheck.example.yaml)")
	show := flag.Bool("v", false, "print the version and stop")
	flag.Parse()
	if *show {
		fmt.Println(version)
		return
	}
	if *path == "" {
		flag.Usage()
		os.Exit(2)
	}
	var cfg Config
	if err := config.Load(*path, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, "xcapcheck:", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := cfg.Run(ctx, os.Stdout); err != nil {
		if !errors.Is(err, errFailed) {
			fmt.Fprintln(os.Stderr, "xcapcheck:", err)
		}
		os.Exit(1)
	}
}
