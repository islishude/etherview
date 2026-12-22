//go:build integration

package integration_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/google/uuid"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/chainbundle"
	"github.com/islishude/etherview/internal/chainbundle/testfixture"
	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/islishude/etherview/internal/store"
	"github.com/islishude/etherview/internal/watchlist"
	"github.com/jackc/pgx/v5"
)

func TestWatchlistExportFinalityAndWithdrawal(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, _ := watchRepository(t, db)
	stamp := uint64(time.Now().Add(-time.Hour).Unix())
	genesis, _ := testfixture.New(testfixture.Options{Number: 0, Timestamp: stamp})
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	block, _ := testfixture.New(testfixture.Options{Number: 1, ParentHash: genesis.Block.Hash(), Timestamp: stamp + 10, TransactionTypes: []uint8{types.LegacyTxType}})
	commitCanonical(t, ctx, repo, block)
	user := uuid.NewString()
	execFixture(t, ctx, db, `INSERT INTO users(id,chain_id,address,role,status,created_at,updated_at) VALUES($1,1,decode(repeat('77',20),'hex'),'user','active',now(),now())`, user)
	service, _ := watchlist.New(db, 1, watchlist.PushOptions{})
	session := watchTestSession(t, db, user)
	request := gen.AddressExportRequest{Address: common.Address{19: 2}.Hex(), Kind: "transaction", Direction: "both", From: time.Unix(int64(stamp), 0), To: time.Unix(int64(stamp+11), 0)}
	reject := func(s *watchlist.Service) error {
		t.Helper()
		file, err := s.Export(ctx, user, session, request)
		if !errors.Is(err, watchlist.ErrUnavailable) || len(file.Bytes) != 0 {
			t.Fatalf("invalid export returned %d bytes: %v", len(file.Bytes), err)
		}
		return err
	}
	_ = reject(service)
	watchFinalize(t, db, repo, block)
	var interval *watchlist.ExportRangeError
	if !errors.As(reject(service), &interval) || interval.From.Unix() != int64(stamp+10) {
		t.Fatal("missing lower cutoff")
	}
	prependHistory(t, ctx, repo, []chainbundle.Bundle{genesis})
	tail, _ := testfixture.New(testfixture.Options{Number: 2, ParentHash: block.Block.Hash(), Timestamp: stamp + 11, TransactionTypes: []uint8{types.LegacyTxType}})
	commitCanonical(t, ctx, repo, tail)
	watchLive(t, db)
	request.To = request.To.Add(time.Nanosecond)
	if !errors.As(reject(service), &interval) || interval.To.Unix() != int64(stamp+11) {
		t.Fatal("unfinalized tail silently clipped")
	}
	request.To = interval.To
	file, err := service.Export(ctx, user, session, request)
	if err != nil || file.BlockHash != block.Block.Hash().Hex() || !strings.Contains(string(file.Bytes), file.BlockHash) || strings.Contains(string(file.Bytes), tail.Block.Hash().Hex()) {
		t.Fatalf("finalized export %s %v", file.Bytes, err)
	}
	for _, withdraw := range []string{"core", "token", "session"} {
		t.Run(withdraw, func(t *testing.T) {
			execFixture(t, ctx, db, `DELETE FROM address_export_admissions WHERE released`)
			if withdraw == "token" {
				markTokenStageComplete(t, ctx, db, block)
				request.Kind = "all"
				request.From = time.Unix(int64(stamp+10), 0)
			} else {
				request.Kind = "transaction"
			}
			observed := &watchSnapshotDatabase{Database: db, afterSnapshot: func() {
				switch withdraw {
				case "core":
					repaired, err := withIntegrationBlockRawField(block, "providerNote", "corrected")
					if err != nil {
						t.Fatal(err)
					}
					if err = repo.RefreshCanonical(ctx, "1", repaired, store.RefreshOptions{AllowFinalized: true}); err != nil {
						t.Fatal(err)
					}
				case "token":
					execFixture(t, ctx, db, `DELETE FROM block_stage_results WHERE stage='token' AND block_number=1`)
				case "session":
					execFixture(t, ctx, db, `UPDATE user_sessions SET revoked_at=now() WHERE id=$1`, session)
				}
			}}
			fenced, _ := watchlist.New(observed, 1, watchlist.PushOptions{})
			_ = reject(fenced)
			if observed.afterSnapshot != nil {
				t.Fatal("export never pinned inputs")
			}
		})
	}
}

// The first writer read pins the range after the admission transaction.
type watchSnapshotDatabase struct {
	dbaccess.Database
	afterSnapshot func()
}

func (d *watchSnapshotDatabase) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	row := d.Database.QueryRow(ctx, query, args...)
	if d.afterSnapshot == nil {
		return row
	}
	return watchSnapshotRow{Row: row, afterScan: func() { d.afterSnapshot(); d.afterSnapshot = nil }}
}

type watchSnapshotRow struct {
	pgx.Row
	afterScan func()
}

func (r watchSnapshotRow) Scan(dest ...any) error {
	if err := r.Row.Scan(dest...); err != nil {
		return err
	}
	r.afterScan()
	return nil
}
