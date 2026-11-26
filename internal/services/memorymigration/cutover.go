package memorymigration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/services/memorytarget"
)

type cutoverTrial struct {
	store     *workcontext.Store
	authority memorytarget.Authority
	scope     workcontext.Scope
	desktop   string
	operation string
	directory string
}

type cutoverReport struct {
	workcontext.FactCutover
	Plan *migrationReport `json:"projection,omitempty"`
}

func runCutover(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("cutover requires prepare, commit, change, export, audit, rollback, status or cancel")
	}
	action := args[0]
	flags := flag.NewFlagSet("godex-memory-migrate cutover "+action, flag.ContinueOnError)
	path := flags.String("desktop-db", "", "existing work-context SQLite database for the trial")
	tenant := flags.String("tenant", "", "tenant owning the desktop")
	owner := flags.String("owner", "", "owner of the desktop")
	desktop := flags.String("desktop", "", "exact desktop ID")
	operation := flags.String("operation", "", "stable operation UUID")
	dir := flags.String("trial-dir", "", "private directory for the frozen source and projection")
	expected := flags.String("expect-hash", "", "projection hash returned by prepare")
	changePath := flags.String("change-file", "", "JSON fact change for a committed trial")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	id, err := uuid.Parse(*operation)
	if err != nil || id == uuid.Nil || *path == "" || *tenant != strings.TrimSpace(*tenant) ||
		!validPartitionID(*owner) || !validPartitionID(*desktop) || flags.NArg() != 0 {
		return errors.New("cutover requires a desktop database, owner, desktop and operation UUID")
	}
	switch action {
	case "prepare":
		if *dir == "" || *expected != "" {
			return errors.New("prepare requires -trial-dir")
		}
	case "commit":
		if *dir == "" || *expected == "" {
			return errors.New("commit requires -trial-dir and the prepared -expect-hash")
		}
	case "change":
		if *dir == "" || *changePath == "" {
			return errors.New("change requires -trial-dir and -change-file")
		}
	case "rollback", "export", "audit":
		if *dir == "" {
			return fmt.Errorf("%s requires -trial-dir", action)
		}
	case "status", "cancel":
	default:
		return fmt.Errorf("unknown cutover action %q", action)
	}
	source, err := filepath.Abs(*path)
	if err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("desktop database must be an existing regular file")
	}
	s, err := workcontext.Open(source)
	if err != nil {
		return err
	}
	defer s.Close()
	t := cutoverTrial{store: s, scope: workcontext.Scope{TenantID: *tenant, OwnerID: *owner}, desktop: *desktop, operation: id.String()}
	t.authority = memorytarget.New(t.scope, t.desktop, t.operation, "")
	if action != "status" && action != "cancel" {
		*dir, err = filepath.Abs(*dir)
		if err != nil {
			return err
		}
		if err := ensurePrivateDir(*dir); err != nil {
			return err
		}
		t.directory = filepath.Join(*dir, id.String())
		t.authority = memorytarget.New(t.scope, t.desktop, t.operation, t.directory)
		if err := ensurePrivateDir(t.directory); err != nil {
			return err
		}
	}
	return t.run(ctx, action, *expected, *changePath, out)
}

func (t cutoverTrial) run(ctx context.Context, action, expected, changePath string, out io.Writer) error {
	var result cutoverReport
	var err error
	switch action {
	case "prepare":
		result, err = t.prepare(ctx)
	case "commit":
		result, err = t.commit(ctx, expected)
	case "change":
		return t.runChange(ctx, changePath, out)
	case "export":
		return t.export(ctx, out)
	case "audit":
		return t.audit(ctx, out)
	case "rollback":
		result.FactCutover, err = t.rollback(ctx)
	case "status":
		result.FactCutover, err = t.store.FactCutover(ctx, t.scope, t.desktop, t.operation)
	case "cancel":
		result.FactCutover, err = t.store.CancelFactCutover(ctx, t.scope, t.desktop, t.operation)
	}
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}

func (t cutoverTrial) key() string {
	return PartitionKey(t.operation, PartitionSpec{Kind: "desktop", TenantID: t.scope.TenantID, OwnerID: t.scope.OwnerID, ID: t.desktop})
}

func (t cutoverTrial) prepare(ctx context.Context) (cutoverReport, error) {
	c, err := t.store.FreezeFactCutover(ctx, t.scope, t.desktop, t.operation)
	if err != nil || c.Phase != workcontext.FactCutoverFrozen {
		return cutoverReport{FactCutover: c}, err
	}
	facts, err := t.store.FrozenFacts(ctx, t.scope, t.desktop, t.operation)
	if err != nil {
		return cutoverReport{}, err
	}
	return t.prepareProjection(ctx, c, facts)
}

func (t cutoverTrial) prepareProjection(ctx context.Context, c workcontext.FactCutover, facts []workcontext.Fact) (cutoverReport, error) {
	source := filepath.Join(t.directory, "source")
	if err := ensurePrivateDir(source); err != nil {
		return cutoverReport{}, err
	}
	spec := PartitionSpec{Kind: "desktop", TenantID: t.scope.TenantID, OwnerID: t.scope.OwnerID, ID: t.desktop, FactsFile: "facts.json"}
	manifest := Manifest{WorkspaceID: t.operation, FrozenAt: c.FrozenAt, Partitions: []PartitionSpec{spec}}
	snapshot := DesktopSnapshot{Context: workcontext.Context{ID: t.desktop}, Facts: facts}
	if err := publishCutoverJSON(source, "facts.json", snapshot); err != nil {
		return cutoverReport{}, err
	}
	if err := publishCutoverJSON(source, "manifest.json", manifest); err != nil {
		return cutoverReport{}, err
	}
	plan, err := t.plan(ctx)
	if err != nil {
		return cutoverReport{}, err
	}
	if err := Import(ctx, source, filepath.Join(t.directory, "import"), plan); err != nil {
		return cutoverReport{}, err
	}
	return cutoverReport{FactCutover: c, Plan: &plan.Report}, nil
}

func (t cutoverTrial) plan(ctx context.Context) (Plan, error) {
	path := filepath.Join(t.directory, "source")
	if err := checkPrivateDir(path); err != nil {
		return Plan{}, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return Plan{}, err
	}
	defer root.Close()
	return BuildPlan(ctx, root, "manifest.json")
}

func (t cutoverTrial) commit(ctx context.Context, expected string) (cutoverReport, error) {
	c, err := t.store.FactCutover(ctx, t.scope, t.desktop, t.operation)
	if err != nil {
		return cutoverReport{}, err
	}
	plan, err := t.plan(ctx)
	if err != nil {
		return cutoverReport{}, err
	}
	key := t.key()
	if plan.Report.MappingHash != expected || len(plan.Partitions) != 1 || plan.Partitions[0].Report.Key != key ||
		plan.Partitions[0].Spec.Excluded || !plan.Report.FrozenAt.Equal(c.FrozenAt) {
		return cutoverReport{}, errors.New("prepared projection does not match this cutover")
	}
	facts, err := t.store.FrozenFacts(ctx, t.scope, t.desktop, t.operation)
	if err != nil {
		return cutoverReport{}, err
	}
	// The backup must still be the exact frozen revision, even if somebody
	// replaced the manifest and rebuilt the projection with a different hash.
	backup, err := os.ReadFile(filepath.Join(t.directory, "source", "facts.json"))
	if err != nil {
		return cutoverReport{}, err
	}
	expectedBackup, err := encodeCutoverJSON(DesktopSnapshot{Context: workcontext.Context{ID: t.desktop}, Facts: facts})
	if err != nil {
		return cutoverReport{}, err
	}
	if !bytes.Equal(backup, expectedBackup) || plan.Partitions[0].Report.Source != "facts.json" ||
		plan.Partitions[0].Report.SourceHashes["facts.json"] != hash(expectedBackup) {
		return cutoverReport{}, errors.New("desktop backup differs from the frozen source revision")
	}
	if _, err := t.target(ctx, expected); err != nil {
		return cutoverReport{}, err
	}
	c, err = t.store.CommitFactCutover(ctx, t.scope, t.desktop, t.operation, c.SourceHash, expected)
	return cutoverReport{FactCutover: c, Plan: &plan.Report}, err
}

func (t cutoverTrial) target(ctx context.Context, mapping string) (string, error) {
	key := t.key()
	dir := filepath.Join(t.directory, "import", mapping)
	for _, path := range []string{filepath.Dir(dir), dir} {
		if err := checkPrivateDir(path); err != nil {
			return "", err
		}
	}
	db := filepath.Join(dir, key+".sqlite")
	return db, checkReceipt(ctx, db, mapping+":"+key)
}

func publishCutoverJSON(dir, name string, value any) error {
	data, err := encodeCutoverJSON(value)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".cutover-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(data)
	if err := errors.Join(err, temp.Sync(), temp.Close()); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if err := os.Link(temp.Name(), path); !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("cutover backup must be a private regular file")
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(data, old) {
		return errors.New("cutover backup already exists with different contents")
	}
	return nil
}

func encodeCutoverJSON(value any) ([]byte, error) {
	return json.MarshalIndent(value, "", "  ")
}
