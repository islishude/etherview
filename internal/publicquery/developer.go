package publicquery

import (
	"context"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/browsing"
	"github.com/islishude/etherview/internal/catalog"
)

const MaxLogBlocks uint64 = 100_000

type ActivityKind string

const (
	Transactions         ActivityKind = "transactions"
	InternalTransactions ActivityKind = "internal"
	Withdrawals          ActivityKind = "withdrawals"
	Logs                 ActivityKind = "logs"
	ERC20                ActivityKind = "erc20"
	ERC721               ActivityKind = "erc721"
	ERC1155              ActivityKind = "erc1155"
)

type ActivityFilter struct {
	Kind                                         ActivityKind
	FromBlock                                    uint64
	ToBlock                                      *uint64
	Address, From, To, Contract, TransactionHash string
	Either, Descending                           bool
	Topics                                       [4]*common.Hash
	Or                                           [4]bool
}

type ActivityPage struct {
	Browsing     *browsing.Status
	Next         string
	Transactions []gen.Transaction
	Calls        []catalog.AddressInternalTransaction
	Withdrawals  []gen.AddressWithdrawal
	Transfers    []gen.DeveloperTransfer
	Logs         []gen.DeveloperLog
}

type DeveloperReader interface {
	Activity(context.Context, ActivityFilter, string, int) (ActivityPage, error)
	ContractArtifact(context.Context, common.Address, bool) (gen.DeveloperSource, error)
	ContractCreations(context.Context, []common.Address) (gen.DeveloperCreations, error)
}

func (f ActivityFilter) MaxBlocks() uint64 {
	if f.Kind == Logs {
		return MaxLogBlocks
	}
	return 10_000
}
