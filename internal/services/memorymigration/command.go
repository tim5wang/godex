//go:build gmem_probe

// Package memorymigration projects frozen GoDex memory into disposable gmem databases.
package memorymigration

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
)

func Run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "dev" {
		return runDevMigration(ctx, args[1:], stdout)
	}
	if len(args) > 0 && args[0] == "cutover" {
		return runCutover(ctx, args[1:], stdout)
	}
	if len(args) > 0 && args[0] == "durable" {
		return runDurableCutover(ctx, args[1:], stdout)
	}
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
	plan, err := BuildPlan(ctx, root, filepath.Base(*input))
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
	return Import(ctx, root.Name(), *output, plan)
}
