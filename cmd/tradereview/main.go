// Command tradereview turns a trade-history file into a one-page review: a static
// HTML page and a JSON file of the same rows. It works offline and is not part of
// the factortrail service or its image.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/mgh3326/factortrail/internal/tradereview"
)

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "tradereview:", err)
		os.Exit(1)
	}
}

func run(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("tradereview", flag.ContinueOnError)
	flags.SetOutput(stderr)
	trades := flags.String("trades", "", "trade-history CSV (required)")
	plan := flags.String("plan", "", "planned-price CSV (optional)")
	prices := flags.String("prices", "", "valuation-price CSV for open positions (optional)")
	out := flags.String("out", "", "directory for review.html and review.json (required)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *trades == "" || *out == "" || flags.NArg() > 0 {
		return errors.New("usage: tradereview -trades FILE [-plan FILE] [-prices FILE] -out DIR")
	}

	var in tradereview.Inputs
	for _, input := range []struct {
		path string
		to   *io.Reader
	}{{*trades, &in.Trades}, {*plan, &in.Plan}, {*prices, &in.Prices}} {
		if input.path == "" {
			continue
		}
		file, err := os.Open(input.path)
		if err != nil {
			return err
		}
		defer file.Close()
		*input.to = file
	}

	html, data, err := tradereview.Generate(in)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	if err := writePrivate(filepath.Join(*out, "review.html"), html); err != nil {
		return err
	}
	return writePrivate(filepath.Join(*out, "review.json"), data)
}

// writePrivate keeps the review, which is private trading data, readable by its
// owner only. WriteFile alone would keep the mode of a file that already exists.
func writePrivate(path string, content []byte) error {
	if err := os.WriteFile(path, content, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}
