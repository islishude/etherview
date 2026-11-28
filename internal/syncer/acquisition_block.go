package syncer

import (
	"encoding/json"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/islishude/etherview/internal/chainbundle"
	dbaccess "github.com/islishude/etherview/internal/db"
	"github.com/jackc/pgx/v5/pgtype"
)

// decodeAcquisitionBlock returns nil unless the stored block matches the claimed job.
func decodeAcquisitionBlock(raw json.RawMessage, number pgtype.Numeric, hash []byte) *types.Block {
	bundle, err := chainbundle.DecodeStoredBlock(raw)
	if err != nil || bundle.Block == nil || bundle.Block.Hash() != common.BytesToHash(hash) {
		return nil
	}
	height, err := dbaccess.NumericText(number)
	if err != nil || height.String != strconv.FormatUint(bundle.Block.NumberU64(), 10) {
		return nil
	}
	return bundle.Block
}
