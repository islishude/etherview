//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/enrich"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/testpgx"
	"github.com/jackc/pgx/v5"
)

// The reader has resolved the publication when pgx starts the frame query.
// Commit the replay on a separate pool before letting that query reach PostgreSQL.
type beforeTraceRows struct{ replay func() }

func (hook *beforeTraceRows) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if hook.replay != nil && strings.HasPrefix(data.SQL, "-- name: CatalogTransactionTrace :many") {
		hook.replay()
		hook.replay = nil
	}
	return ctx
}
func (*beforeTraceRows) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTraceSnapshotDuringPublicationReplay(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repository, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	block := traceStageBundle(t, false)
	commitCanonical(t, ctx, repository, block)
	transaction := block.Block.Transactions()[0]
	markTraceStageComplete(t, ctx, db, block)
	hook := &beforeTraceRows{replay: func() {
		var call map[string]any
		if err := json.Unmarshal(traceStageCallTracerResponse(t, transaction), &call); err != nil {
			t.Fatal(err)
		}
		call["output"] = "0x01"
		response, err := json.Marshal(call)
		if err != nil {
			t.Fatal(err)
		}
		discardTraceInput(t, ctx, db, block.Block.Hash())
		publishTraceFixture(t, ctx, db, block, response, enrich.ReplaySource{Kind: "snapshot-test", Key: "second"})
	}}
	config := db.Config().ConnConfig
	config.Tracer = hook
	readerPool := testpgx.Pool(t, config, 1)
	defer readerPool.Close()
	reader, err := catalog.NewPostgres(readerPool, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"0x", "0x01"} {
		trace, err := reader.TransactionTrace(ctx, "1", transaction.Hash().Hex())
		if err != nil || hook.replay != nil || trace.BlockHash != block.Block.Hash().Hex() || len(trace.Frames) != 1 || trace.Frames[0].Output == nil || *trace.Frames[0].Output != want {
			t.Fatalf("trace after replay = %+v, err=%v, want root output %s", trace, err, want)
		}
	}
}
