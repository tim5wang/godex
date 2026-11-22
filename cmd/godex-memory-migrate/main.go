//go:build gmem_probe

// Command godex-memory-migrate plans and imports a frozen GoDex memory snapshot.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("godex-memory-migrate", flag.ContinueOnError)
	input := flags.String("manifest", "", "path to the frozen source manifest")
	output := flags.String("import-dir", "", "separate directory for offline gmem output")
	expected := flags.String("expect-hash", "", "mapping hash from the dry run, required for import")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *input == "" || flags.NArg() != 0 || (*output == "") != (*expected == "") {
		return errors.New("supply -manifest and, for import, both -import-dir and -expect-hash")
	}
	root, err := os.OpenRoot(filepath.Dir(*input))
	if err != nil {
		return err
	}
	defer root.Close()
	plan, err := buildPlan(ctx, root, filepath.Base(*input))
	if err != nil {
		return err
	}
	report := json.NewEncoder(stdout)
	report.SetIndent("", "  ")
	if err := report.Encode(plan.Report); err != nil {
		return err
	}
	if *output == "" {
		return nil
	}
	if plan.Report.MappingHash != *expected {
		return errors.New("mapping hash changed since dry run")
	}
	return importPlan(ctx, root.Name(), *output, plan)
}
