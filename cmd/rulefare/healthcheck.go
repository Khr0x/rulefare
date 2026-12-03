package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"
)

// defaultHealthcheckURL is the local readiness endpoint. The distroless image
// has no shell or curl, so Compose runs `rulefare healthcheck` instead.
const defaultHealthcheckURL = "http://127.0.0.1:8080/readyz"

// healthcheck probes the local /readyz endpoint and exits 0 only for HTTP 200.
// It is a container health probe, not a public command: it reads no
// RULEFARE_* configuration so it also works while the server config is broken.
func healthcheck(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("rulefare healthcheck", flag.ContinueOnError)
	flags.SetOutput(stderr)
	url := flags.String("url", defaultHealthcheckURL, "readiness endpoint URL")
	timeout := flags.Duration("timeout", 4*time.Second, "request timeout")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "rulefare healthcheck takes no positional arguments")
		return 2
	}
	if *timeout <= 0 {
		fmt.Fprintln(stderr, "rulefare healthcheck: --timeout must be positive")
		return 2
	}

	client := &http.Client{Timeout: *timeout}
	resp, err := client.Get(*url)
	if err != nil {
		fmt.Fprintln(stderr, "rulefare healthcheck:", err)
		return 1
	}
	defer resp.Body.Close()
	// The body is never needed and must not be copied to the logs.
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "rulefare healthcheck: %s returned %s\n", *url, resp.Status)
		return 1
	}
	return 0
}
