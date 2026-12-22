package app

import (
	"context"
	"testing"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/publicquery"
)

type transactionRoutingReader struct{ hash string }

func (reader transactionRoutingReader) Transaction(context.Context, string) (gen.Transaction, error) {
	return gen.Transaction{Hash: reader.hash}, nil
}

func TestTransactionDetailRoutingUsesWriterOnlyWithMempool(t *testing.T) {
	t.Parallel()
	ordinary := transactionRoutingReader{hash: "ordinary"}
	authoritative := transactionRoutingReader{hash: "writer"}
	for _, test := range []struct {
		enabled bool
		want    string
	}{{enabled: false, want: "ordinary"}, {enabled: true, want: "writer"}} {
		transaction, err := selectTransactionDetailReader(test.enabled, ordinary, authoritative).Transaction(t.Context(), "ignored")
		if err != nil || transaction.Hash != test.want {
			t.Fatalf("enabled=%v transaction=%+v error=%v", test.enabled, transaction, err)
		}
	}
}

type routingTestReader struct {
	httpapi.Reader
	statusCalls int
	searchCalls int
	revision    string
}

func (reader *routingTestReader) Blocks(context.Context, string, int) ([]gen.Block, publicquery.PageInfo, error) {
	return nil, publicquery.PageInfo{NextCursor: reader.revision}, nil
}

func (reader *routingTestReader) Transactions(context.Context, string, int) ([]gen.Transaction, publicquery.PageInfo, error) {
	return nil, publicquery.PageInfo{NextCursor: reader.revision}, nil
}

func (reader *routingTestReader) BlockTransactions(context.Context, string, string, int) ([]gen.Transaction, string, error) {
	return nil, reader.revision, nil
}

func (reader *routingTestReader) Status(context.Context) (httpapi.StatusSnapshot, error) {
	reader.statusCalls++
	return httpapi.StatusSnapshot{}, nil
}

func (reader *routingTestReader) Search(context.Context, string, int) ([]gen.SearchResult, error) {
	reader.searchCalls++
	return nil, nil
}

func TestRoutingKeepsPositionPagesAndNameSearchOnWriter(t *testing.T) {
	t.Parallel()
	replica := &routingTestReader{revision: "before-repair"}
	writer := &routingTestReader{revision: "after-repair"}
	reader := snapshotRoutingReader{Reader: replica, writer: writer}
	for _, cursor := range []string{"", "next"} {
		if _, info, err := reader.Blocks(t.Context(), cursor, 10); err != nil || info.NextCursor != writer.revision {
			t.Errorf("blocks cursor=%q revision=%q err=%v", cursor, info.NextCursor, err)
		}
		if _, info, err := reader.Transactions(t.Context(), cursor, 10); err != nil || info.NextCursor != writer.revision {
			t.Errorf("transactions cursor=%q revision=%q err=%v", cursor, info.NextCursor, err)
		}
		if _, revision, err := reader.BlockTransactions(t.Context(), "1", cursor, 10); err != nil || revision != writer.revision {
			t.Errorf("block transactions cursor=%q revision=%q err=%v", cursor, revision, err)
		}
	}
	if _, err := reader.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Search(context.Background(), "alice.eth", 10); err != nil {
		t.Fatal(err)
	}
	if replica.statusCalls != 1 || replica.searchCalls != 0 || writer.searchCalls != 1 {
		t.Fatalf(
			"calls replica status=%d search=%d writer search=%d",
			replica.statusCalls, replica.searchCalls, writer.searchCalls,
		)
	}
}
