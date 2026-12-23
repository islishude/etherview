// Package app wires the single CLI to the same component implementations used
// by monolith and split-role deployments.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/ethrpc"

	pgx "github.com/jackc/pgx/v5"
	pgtype "github.com/jackc/pgx/v5/pgtype"
	pgxpool "github.com/jackc/pgx/v5/pgxpool"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/adminstore"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/config"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/maintenance"
	"github.com/islishude/etherview/internal/store"
)

type Backend struct {
	Stdout  io.Writer
	Stderr  io.Writer
	Logger  *slog.Logger
	Version string
}

type repeatedStringFlag []string

func (values *repeatedStringFlag) String() string { return strings.Join(*values, ",") }

func (values *repeatedStringFlag) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func (b *Backend) output() io.Writer {
	if b.Stdout == nil {
		return io.Discard
	}
	return b.Stdout
}

func (b *Backend) logger() *slog.Logger {
	if b.Logger == nil {
		return slog.Default()
	}
	return b.Logger
}

func (b *Backend) Migrate(ctx context.Context, cfg config.Config, action string) error {
	db, err := openDatabase(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer func() { db.Close() }()
	switch action {
	case "up":
		if err := store.RunMigrations(ctx, db); err != nil {
			return err
		}
		status, err := store.ReadSchemaStatus(ctx, db)
		if err != nil {
			return err
		}
		return writeIndentedJSON(b.output(), map[string]any{"status": "compatible", "applied": status.Applied})
	case "status":
		status, err := store.ReadSchemaStatus(ctx, db)
		if err != nil {
			return err
		}
		state := "compatible"
		if len(status.Pending) != 0 {
			state = "incompatible"
		}
		if err := writeIndentedJSON(b.output(), map[string]any{
			"status": state, "applied": status.Applied, "pending": status.Pending,
		}); err != nil {
			return err
		}
		if state != "compatible" {
			return fmt.Errorf("%w: pending migrations %s", store.ErrSchemaIncompatible, strings.Join(status.Pending, ", "))
		}
		return nil
	default:
		return fmt.Errorf("unsupported migration action %q", action)
	}
}

func (b *Backend) Admin(ctx context.Context, cfg config.Config, resource, action string, args []string) error {
	db, err := openDatabase(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer func() { db.Close() }()
	if err := store.CheckSchema(ctx, db); err != nil {
		return err
	}
	switch resource {
	case "api-key":
		return b.adminAPIKey(ctx, db, cfg, action, args)
	case "label":
		return b.adminLabel(ctx, db, cfg, action, args)
	case "dataset":
		return b.adminDataset(ctx, db, cfg, action, args)
	case "repair":
		return b.adminRepair(ctx, db, cfg, action, args)
	case "user":
		return b.adminUser(ctx, db, cfg, action, args)
	case "billing":
		return b.adminBilling(ctx, db, cfg, action, args)
	case "derived-verification":
		return b.adminDerivedVerification(ctx, db, cfg, action, args)
	default:
		return fmt.Errorf("unsupported admin resource %q", resource)
	}
}

func (b *Backend) adminDerivedVerification(
	ctx context.Context,
	db *pgxpool.Pool,
	cfg config.Config,
	action string,
	args []string,
) error {
	if action != "backfill" {
		return fmt.Errorf("unsupported derived-verification admin action %q", action)
	}
	fs := flag.NewFlagSet("admin derived-verification backfill", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	address := fs.String("address", "", "optional factory address")
	reason := fs.String("reason", "", "operator audit reason")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || strings.TrimSpace(*reason) == "" || len(*reason) > 512 {
		return errors.New("derived-verification backfill requires a bounded --reason")
	}
	var addressBytes []byte
	if *address != "" {
		if !common.IsHexAddress(*address) {
			return errors.New("derived-verification backfill address is invalid")
		}
		addressBytes = common.HexToAddress(*address).Bytes()
	}
	var id int64
	var count int
	var requestedAt time.Time
	err := func() error {
		queryValue0 := dbaccess.NumericFromUint64(cfg.Chain.ID)
		queryRow, err := dbgen.New(db).DerivedVerifyRequestBackfill(ctx, queryValue0, addressBytes, strings.TrimSpace(*reason))
		if err != nil {
			return err
		}
		id = queryRow.ID
		count = int(queryRow.ScanCount)
		if !queryRow.RequestedAt.Valid {
			return errors.New("invalid stored query value")
		}
		if queryRow.RequestedAt.InfinityModifier != pgtype.Finite {
			return errors.New("invalid stored query value")
		}
		requestedAt = queryRow.RequestedAt.Time
		return nil
	}()
	if err != nil {
		return err
	}
	return writeIndentedJSON(b.output(), map[string]any{
		"id": id, "status": "queued", "scan_count": count,
		"requested_at": requestedAt.UTC(),
	})
}

func (b *Backend) adminRepair(ctx context.Context, db *pgxpool.Pool, cfg config.Config, action string, args []string) error {
	if action != "list" {
		return fmt.Errorf("unsupported repair admin action %q", action)
	}
	fs := flag.NewFlagSet("admin repair list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	limit := fs.Int("limit", 100, "maximum newest requests")
	format := fs.String("format", "json", "output format: json or table")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("repair list: unexpected arguments %s", strings.Join(fs.Args(), " "))
	}
	repository, err := adminstore.New(db, cfg.Chain.ID)
	if err != nil {
		return err
	}
	requests, err := repository.RepairRequests(ctx, *limit)
	if err != nil {
		return err
	}
	return writeRepairRequests(b.output(), *format, requests)
}

func writeRepairRequests(writer io.Writer, format string, requests []adminstore.RepairRequest) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		return writeIndentedJSON(writer, requests)
	case "table":
		table := tabwriter.NewWriter(writer, 0, 4, 2, ' ', 0)
		if _, err := fmt.Fprintln(table, "ID\tOPERATION\tSTAGE\tFROM\tTO\tONLY_MISSING\tSTATUS\tFAILURE_PRESENT\tREQUESTED_AT"); err != nil {
			return err
		}
		for _, request := range requests {
			if _, err := fmt.Fprintf(table, "%d\t%s\t%s\t%d\t%d\t%t\t%s\t%t\t%s\n",
				request.ID, request.Operation, request.Stage, request.FromBlock, request.ToBlock,
				request.OnlyMissing, request.Status, request.FailurePresent, request.RequestedAt.UTC().Format(time.RFC3339),
			); err != nil {
				return err
			}
		}
		return table.Flush()
	default:
		return errors.New("repair list format must be json or table")
	}
}

func (b *Backend) adminAPIKey(ctx context.Context, db *pgxpool.Pool, cfg config.Config, action string, args []string) error {
	if len(cfg.Security.APIKeyPepper) < 32 {
		return errors.New("security.api_key_pepper or ETHERVIEW_API_KEY_PEPPER_FILE is required for API key administration")
	}
	repository, err := auth.NewPostgresRepository(db)
	if err != nil {
		return err
	}
	manager := auth.Manager{Repository: repository, Pepper: []byte(cfg.Security.APIKeyPepper)}
	switch action {
	case "create":
		fs := flag.NewFlagSet("admin api-key create", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		name := fs.String("name", "", "operator-visible key name")
		rate := fs.Int("rate", 20, "requests per second")
		burst := fs.Int("burst", 40, "burst requests")
		var requestedScopes repeatedStringFlag
		fs.Var(&requestedScopes, "scope", "API key scope; repeat for multiple scopes")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("api-key create: unexpected arguments %s", strings.Join(fs.Args(), " "))
		}
		scopes := []auth.Scope{auth.ScopeRead, auth.ScopeVerification}
		if len(requestedScopes) > 0 {
			scopes = make([]auth.Scope, len(requestedScopes))
			for index, scope := range requestedScopes {
				scopes[index] = auth.Scope(scope)
			}
		}
		issued, err := manager.CreateScoped(ctx, *name, *rate, *burst, scopes)
		if err != nil {
			return err
		}
		return writeIndentedJSON(b.output(), map[string]any{
			"token": issued.Token, "prefix": issued.Record.Prefix, "name": issued.Record.Name,
			"rate": issued.Record.Rate, "burst": issued.Record.Burst,
			"scopes":     issued.Record.Scopes,
			"created_at": issued.Record.CreatedAt,
			"warning":    "this token is shown once and cannot be recovered",
		})
	case "revoke":
		if len(args) != 1 {
			return errors.New("api-key revoke requires exactly one key prefix")
		}
		if err := repository.Revoke(ctx, strings.ToLower(args[0]), time.Now().UTC()); err != nil {
			return err
		}
		return writeIndentedJSON(b.output(), map[string]string{"status": "revoked", "prefix": strings.ToLower(args[0])})
	case "rotate":
		if len(args) != 1 {
			return errors.New("api-key rotate requires exactly one active key prefix")
		}
		oldPrefix := strings.ToLower(strings.TrimSpace(args[0]))
		issued, err := manager.Rotate(ctx, oldPrefix)
		if err != nil {
			return err
		}
		return writeIndentedJSON(b.output(), map[string]any{
			"token": issued.Token, "prefix": issued.Record.Prefix,
			"rotated_from": oldPrefix, "name": issued.Record.Name,
			"rate": issued.Record.Rate, "burst": issued.Record.Burst,
			"scopes":     issued.Record.Scopes,
			"created_at": issued.Record.CreatedAt,
			"warning":    "this replacement token is shown once and cannot be recovered",
		})
	case "list":
		if len(args) != 0 {
			return errors.New("api-key list accepts no arguments")
		}
		items, err := repository.List(ctx)
		if err != nil {
			return err
		}
		return writeIndentedJSON(b.output(), items)
	default:
		return fmt.Errorf("unsupported api-key action %q", action)
	}
}

func (b *Backend) adminLabel(ctx context.Context, db *pgxpool.Pool, cfg config.Config, action string, args []string) error {
	repository, err := adminstore.New(db, cfg.Chain.ID)
	if err != nil {
		return err
	}
	switch action {
	case "set":
		if len(args) != 3 {
			return errors.New("label set requires kind, key, and label")
		}
		stored, err := repository.SetLabel(ctx, args[0], args[1], args[2])
		if err != nil {
			return err
		}
		return writeIndentedJSON(b.output(), map[string]string{"status": "set", "kind": stored.Kind, "key": stored.Key})
	case "delete":
		if len(args) != 2 {
			return errors.New("label delete requires kind and key")
		}
		stored, err := repository.DeleteLabel(ctx, args[0], args[1])
		if err != nil {
			return err
		}
		return writeIndentedJSON(b.output(), map[string]string{"status": "deleted", "kind": stored.Kind, "key": stored.Key})
	case "list":
		if len(args) != 0 {
			return errors.New("label list accepts no arguments")
		}
		items, err := repository.Labels(ctx)
		if err != nil {
			return err
		}
		return writeIndentedJSON(b.output(), items)
	default:
		return fmt.Errorf("unsupported label action %q", action)
	}
}

func (b *Backend) Repair(ctx context.Context, cfg config.Config, operation string, args []string) error {
	if operation == "ens" {
		return b.ensOperation(ctx, cfg, args)
	}
	fs := flag.NewFlagSet(operation, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	from := fs.Uint64("from", 0, "first block")
	to := fs.Uint64("to", 0, "last block")
	defaultStage := "core"
	if operation == "reindex" {
		defaultStage = ""
	}
	stage := fs.String("stage", defaultStage, "stage to replay")
	reason := fs.String("reason", "", "operator audit reason")
	allowFinalized := fs.Bool("allow-finalized", false, "explicit finalized override")
	onlyMissing := fs.Bool("only-missing", false, "schedule only uncovered native balance blocks")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%s: unexpected arguments %s", operation, strings.Join(fs.Args(), " "))
	}
	seen := make(map[string]bool)
	fs.Visit(func(item *flag.Flag) { seen[item.Name] = true })
	if !seen["from"] || !seen["to"] || strings.TrimSpace(*reason) == "" {
		return fmt.Errorf("%s requires --from, --to, and --reason", operation)
	}
	normalizedStage := strings.ToLower(strings.TrimSpace(*stage))
	if err := maintenance.ValidateOperationStage(maintenance.Operation(operation), normalizedStage, *onlyMissing, *allowFinalized); err != nil {
		return err
	}
	db, err := openDatabase(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer func() { db.Close() }()
	if err := store.CheckSchema(ctx, db); err != nil {
		return err
	}
	if !*allowFinalized {
		finalized, exists, err := finalizedHeight(ctx, db, cfg.Chain.ID)
		if err != nil {
			return err
		}
		if exists && *from <= finalized {
			return fmt.Errorf("requested range begins at %d at/below finalized height %d; pass --allow-finalized with an audit reason to override", *from, finalized)
		}
	}
	repository, err := adminstore.New(db, cfg.Chain.ID)
	if err != nil {
		return err
	}
	request, err := repository.EnqueueRepair(ctx, adminstore.RepairRequest{
		Operation: operation, Stage: normalizedStage, FromBlock: *from, ToBlock: *to,
		AllowFinalized: *allowFinalized, OnlyMissing: *onlyMissing, Reason: *reason,
	})
	if err != nil {
		return err
	}
	return writeIndentedJSON(b.output(), request)
}

func finalizedHeight(ctx context.Context, db *pgxpool.Pool, chainID uint64) (uint64, bool, error) {
	var raw pgtype.Text
	err := func() error {
		queryValue0 := dbaccess.NumericFromUint64(chainID)
		queryRow, err := dbgen.New(db).GetFinalizedHeight(ctx, queryValue0)
		if err != nil {
			return err
		}
		resultValue0, err := dbaccess.NumericText(queryRow)
		if err != nil {
			return err
		}
		raw = resultValue0
		return nil
	}()
	if err == pgx.ErrNoRows || (err == nil && !raw.Valid) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read finalized height: %w", err)
	}
	value, err := strconv.ParseUint(raw.String, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("decode finalized height: %w", err)
	}
	return value, true, nil
}

func writeIndentedJSON(writer io.Writer, value any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func (b *Backend) adminDataset(ctx context.Context, db *pgxpool.Pool, cfg config.Config, action string, args []string) error {
	if action != "rotate" && action != "resume-sync" {
		return errors.New("expected admin dataset rotate or resume-sync")
	}
	fs := flag.NewFlagSet("admin dataset "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	id := fs.String("expected-id", "", "dataset UUID recorded in the backup")
	var height, hash, reason string
	var term int64
	if action == "rotate" {
		fs.StringVar(&height, "finalized-number", "", "trusted finalized height")
		fs.StringVar(&hash, "finalized-hash", "", "trusted finalized hash")
	} else {
		fs.Int64Var(&term, "halt-term", 0, "term recorded by the safety halt")
		fs.StringVar(&reason, "reason", "", "audited reason for resuming sync")
	}
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return errors.New("invalid dataset arguments")
	}
	genesis, err := ethrpc.ParseHash(cfg.Chain.GenesisHash)
	if err != nil {
		return errors.New("dataset action requires the configured genesis hash")
	}
	expected, err := uuid.Parse(*id)
	if err != nil || expected.String() != *id {
		return errors.New("expected-id must be a dataset UUID")
	}
	if action == "resume-sync" {
		reason = strings.TrimSpace(reason)
		if term <= 0 || reason == "" || len(reason) > 512 {
			return errors.New("require a positive halt term and a reason of at most 512 bytes")
		}
		n, err := dbgen.New(db).ResumeHaltedWriter(ctx, dbgen.ResumeHaltedWriterParams{ChainID: strconv.FormatUint(cfg.Chain.ID, 10), ExpectedID: *id, GenesisHash: genesis.Bytes(), Term: term, Reason: reason})
		if err != nil {
			return errors.New("sync recovery failed, check the recorded halt before retrying")
		}
		if n != 1 {
			return errors.New("stop all serving roles and verify the dataset, genesis and halted writer term")
		}
		return json.NewEncoder(b.output()).Encode(map[string]string{"dataset_id": *id, "resumed_term": strconv.FormatInt(term, 10)})
	}
	number, err := decimal.ParseUint64(height)
	if err != nil {
		return errors.New("invalid finalized number")
	}
	finalized, err := ethrpc.ParseHash(hash)
	if err != nil {
		return errors.New("invalid finalized hash")
	}
	identity := store.ChainIdentity{ChainID: strconv.FormatUint(cfg.Chain.ID, 10), GenesisHash: genesis, DatasetID: *id}
	next, err := store.RotateRestoredDataset(ctx, db, identity, store.BlockRef{Number: number, Hash: finalized})
	switch {
	case errors.Is(err, store.ErrDatasetInUse):
		return store.ErrDatasetInUse
	case errors.Is(err, store.ErrDatasetMismatch):
		return store.ErrDatasetMismatch
	case errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrFinalityRegress):
		return errors.New("trusted anchor conflicts with restored history or finality")
	case err != nil:
		return errors.New("dataset rotation failed, check the restored identity before retrying")
	}
	return json.NewEncoder(b.output()).Encode(map[string]string{
		"chain_id": identity.ChainID, "genesis_hash": genesis.Hex(), "previous_dataset_id": *id, "dataset_id": next,
		"finalized_number": height, "finalized_hash": finalized.Hex(),
	})
}
