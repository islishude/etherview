package app

import (
	"context"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/httpapi"
	"github.com/islishude/etherview/internal/publicquery"
)

// A reader can lag a Core repair even when both hashes still match.
// Route the whole page to the writer, including its revision check.
// Search also consumes name observations made during the same request.
type snapshotRoutingReader struct {
	httpapi.Reader
	writer httpapi.Reader
}

func (reader snapshotRoutingReader) Blocks(ctx context.Context, cursor string, limit int) ([]gen.Block, publicquery.PageInfo, error) {
	return reader.writer.Blocks(ctx, cursor, limit)
}

func (reader snapshotRoutingReader) Transactions(ctx context.Context, cursor string, limit int) ([]gen.Transaction, publicquery.PageInfo, error) {
	return reader.writer.Transactions(ctx, cursor, limit)
}

func (reader snapshotRoutingReader) BlockTransactions(ctx context.Context, id, cursor string, limit int) ([]gen.Transaction, string, error) {
	return reader.writer.BlockTransactions(ctx, id, cursor, limit)
}

func (reader snapshotRoutingReader) Search(ctx context.Context, value string, limit int) ([]gen.SearchResult, error) {
	return reader.writer.Search(ctx, value, limit)
}

func selectTransactionDetailReader(
	mempoolEnabled bool,
	ordinary httpapi.TransactionReader,
	authoritative httpapi.TransactionReader,
) httpapi.TransactionReader {
	if mempoolEnabled {
		return authoritative
	}
	return ordinary
}
