package enssync

import (
	"bytes"
	"context"

	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func (w *Worker) verifySource(ctx context.Context) error {
	source, e := dbgen.New(w.repo.db).GetENSSyncSource(ctx, w.options.SourceID)
	if e != nil {
		return ErrStorage
	}
	m := w.options.Manifest
	chain, ok := unsignedNumeric(m.SourceChainID)
	if !ok {
		return ErrSourceIdentity
	}
	target, ok := unsignedNumeric(m.TargetChainID)
	if !ok {
		return ErrSourceIdentity
	}
	if !bytes.Equal(source.GenesisHash, m.Genesis.Bytes()) || !bytes.Equal(source.PolicyDigest, m.Policy.Bytes()) || !bytes.Equal(source.ManifestDigest, w.digest.Bytes()) || !equalUnsignedNumeric(source.SourceChainID, chain) || !equalUnsignedNumeric(source.TargetChainID, target) {
		return ErrSourceIdentity
	}
	return nil
}
