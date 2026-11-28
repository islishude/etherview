//go:build integration

package integration_test

import (
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	dbgen "github.com/islishude/etherview/internal/db/gen"
	"github.com/islishude/etherview/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestRawBlockByIdentity(t *testing.T) {
	db := newMigratedPostgres(t)
	ctx := t.Context()
	repo, err := store.NewPostgresRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ConfigureIndex(ctx, "1", 0); err != nil {
		t.Fatal(err)
	}
	// A retained block remains readable without an entry in canonical_blocks.
	hash := common.HexToHash("0x1234")
	const raw = `{"retained": true}`
	execFixture(t, ctx, db, `INSERT INTO blocks(chain_id,number,hash,parent_hash,timestamp,raw)
		VALUES(1,2,$1,$2,1,$3)`, hash.Bytes(), common.Hash{}.Bytes(), raw)
	var one, two pgtype.Numeric
	if err := one.Scan("1"); err != nil {
		t.Fatal(err)
	}
	if err := two.Scan("2"); err != nil {
		t.Fatal(err)
	}
	q := dbgen.New(db)
	got, err := q.GetRawBlockByIdentity(ctx, one, two, hash.Bytes())
	if err != nil || string(got) != raw {
		t.Fatalf("retained block = %s, %v", got, err)
	}
	for _, tc := range []struct {
		name          string
		chain, height pgtype.Numeric
		hash          common.Hash
	}{
		{"wrong chain", two, two, hash},
		{"wrong height", one, one, hash},
		{"wrong hash", one, two, common.Hash{}},
	} {
		if _, err := q.GetRawBlockByIdentity(ctx, tc.chain, tc.height, tc.hash.Bytes()); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: got %v, want pgx.ErrNoRows", tc.name, err)
		}
	}
}
