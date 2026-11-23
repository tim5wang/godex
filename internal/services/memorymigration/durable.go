//go:build gmem_probe

package memorymigration

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/tim5wang/godex/internal/core/memory"
	"github.com/tim5wang/godex/internal/sessionstore"
)

func runDurableCutover(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "cutover" && args[0] != "rollback") {
		return errors.New("durable requires cutover or rollback")
	}
	flags := flag.NewFlagSet("godex-memory-migrate durable "+args[0], flag.ContinueOnError)
	base := flags.String("memory-dir", "", "absolute GoDex memory base directory")
	tenant := flags.String("tenant", "", "tenant owning the partition")
	owner := flags.String("owner", "", "owner of the partition")
	id := flags.String("operation", "", "unique cutover operation UUID")
	root := flags.Bool("root", false, "instance-wide memory instead of an owner or session partition")
	sessionID := flags.String("session", "", "exact session ID, for a session partition")
	node := flags.String("owner-node", "", "persisted owner node of the session")
	sessions := flags.String("sessions-dir", "", "absolute JSON session store directory")
	sessionDB := flags.String("sessions-db", "", "absolute SQLite session store file")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	operation, err := uuid.Parse(*id)
	if err != nil || operation == uuid.Nil || !filepath.IsAbs(*base) || (!*root && !validPartitionID(*owner)) ||
		strings.TrimSpace(*tenant) != *tenant || flags.NArg() != 0 {
		return errors.New("durable cutover requires an absolute memory directory, owner, and operation UUID")
	}
	info, err := os.Stat(*base)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("memory: the configured memory root is not a directory")
	}
	boundary := memory.Owner{TenantID: *tenant, UserID: *owner}
	manager := memory.PersonalManager(*base, boundary)
	if *root {
		if *tenant != "" || *owner != "" || *sessionID != "" || *node != "" || *sessions != "" || *sessionDB != "" {
			return errors.New("root memory does not accept an owner or session")
		}
		manager = memory.NewManager(*base)
	}
	if *sessionID != "" || *node != "" || *sessions != "" || *sessionDB != "" {
		manager, err = durableSessionManager(ctx, *base, *sessions, *sessionDB, *sessionID, *node, boundary)
		if err != nil {
			return err
		}
	}
	var receipt memory.DurableCutoverReceipt
	if args[0] == "cutover" {
		receipt, err = manager.CutoverDurable(ctx, operation)
	} else {
		receipt, err = manager.RollbackDurable(operation)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(receipt)
}

func durableSessionManager(ctx context.Context, base, sessions, sessionDB, id, node string, owner memory.Owner) (*memory.Manager, error) {
	if (sessions == "") == (sessionDB == "") ||
		(sessions != "" && !filepath.IsAbs(sessions)) || (sessionDB != "" && !filepath.IsAbs(sessionDB)) ||
		!validPartitionID(node) || !validPartitionID(id) ||
		!filepath.IsLocal(id) || filepath.Base(id) != id || strings.ContainsAny(id, ":\\") || id == "." {
		return nil, errors.New("memory: session cutover requires one session store, the exact session ID and owner node")
	}
	var raw json.RawMessage
	var found bool
	var err error
	if sessions != "" {
		raw, found, err = sessionstore.NewJSONStore(sessions).LoadManifest(ctx, id)
	} else {
		raw, found, err = sessionstore.ReadSQLiteManifest(ctx, sessionDB, id)
	}
	if err != nil {
		return nil, err
	}
	var bound struct {
		Owner memory.Owner `json:"memory_owner"`
		Node  string       `json:"owner_node_id"`
		ID    string       `json:"session_id"`
	}
	if !found || json.Unmarshal(raw, &bound) != nil || bound.ID != id || bound.Node != node || bound.Owner != owner {
		return nil, errors.New("memory: stored session identity does not match the requested partition")
	}
	return memory.BoundSessionManager(base, owner, node, id), nil
}
