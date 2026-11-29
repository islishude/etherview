package etherscan

import (
	"context"
	"encoding/hex"
	"errors"
	"net/url"

	"github.com/islishude/etherview/internal/decimal"
)

var ErrBlobUnavailable = errors.New("blob content unavailable")

func validateBlobParameters(values url.Values) error {
	_, err := parseBlobIndex(values)
	return err
}

func parseBlobIndex(values url.Values) (uint64, error) {
	index, err := decimal.ParseUint64(values.Get("index"))
	if !hashPattern.MatchString(values.Get("blockhash")) || err != nil {
		return 0, invalidParameter("invalid blob blockhash or index")
	}
	return index, nil
}

func (b *PostgresBackend) blobContent(ctx context.Context, values url.Values) (any, error) {
	index, err := parseBlobIndex(values)
	if err != nil {
		return nil, err
	}
	if b.blobReader == nil {
		return nil, ErrBlobUnavailable
	}
	data, err := b.blobReader.BlobContent(ctx, values.Get("blockhash"), index)
	if err != nil {
		return nil, ErrBlobUnavailable
	}
	if len(data) != 131072 {
		return nil, ErrBlobUnavailable
	}
	return "0x" + hex.EncodeToString(data), nil
}
