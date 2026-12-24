package chainbundle

import (
	"encoding/json"
	"fmt"
)

const (
	storedMetadataField  = "_etherviewChainBundle"
	storedMetadataFormat = "etherview.chainbundle.uncles.v1"
)

type storedBlockMetadata struct {
	Format    string            `json:"format"`
	RawUncles []json.RawMessage `json:"rawUncles"`
}

// EncodeStoredBlock preserves the block's existing top-level JSON shape so
// established JSONB paths such as raw->>'miner' keep working. PoW-only uncle
// headers are attached under a reserved, versioned metadata field and removed
// again by DecodeStoredBlock before the RPC payload is exposed.
func EncodeStoredBlock(bundle Bundle) (json.RawMessage, error) {
	if err := Validate(bundle); err != nil {
		return nil, err
	}
	return encodeStoredBlock(bundle)
}

// EncodeOwnedStoredBlock encodes a bundle returned by Clone without repeating
// its full root decode and alignment check. It is intended only for the
// immediate persistence path that owns the cloned value.
func EncodeOwnedStoredBlock(bundle Bundle) (json.RawMessage, error) {
	if !bundle.owned {
		return nil, validation("block", "must be owned before persistence encoding")
	}
	return encodeStoredBlock(bundle)
}

func encodeStoredBlock(bundle Bundle) (json.RawMessage, error) {
	fields, err := decodeObject(bundle.RawBlock, "block")
	if err != nil {
		return nil, err
	}
	if _, exists := fields[storedMetadataField]; exists {
		return nil, fmt.Errorf(
			"%w: %q",
			ErrReservedStoredMetadata,
			storedMetadataField,
		)
	}
	if len(bundle.RawUncles) == 0 {
		return cloneRaw(bundle.RawBlock), nil
	}
	metadata, err := json.Marshal(storedBlockMetadata{
		Format:    storedMetadataFormat,
		RawUncles: cloneRawSlice(bundle.RawUncles),
	})
	if err != nil {
		return nil, fmt.Errorf("encode stored chain bundle metadata: %w", err)
	}
	fields[storedMetadataField] = metadata
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode stored chain bundle block: %w", err)
	}
	return data, nil
}

// DecodeStoredBlock restores the optional PoW uncle headers before validation.
func DecodeStoredBlock(raw json.RawMessage) (Bundle, error) {
	fields, err := decodeObject(raw, "storedBlock")
	if err != nil {
		return Bundle{}, err
	}
	if metadataRaw, exists := fields[storedMetadataField]; exists {
		metadataFields, err := decodeObject(metadataRaw, "storedBlock.metadata")
		if err == nil {
			var metadataFormat string
			if json.Unmarshal(metadataFields["format"], &metadataFormat) == nil &&
				metadataFormat == storedMetadataFormat {
				rawUncles, err := requiredArray(
					metadataFields,
					"rawUncles",
					"storedBlock.metadata.rawUncles",
				)
				if err != nil {
					return Bundle{}, err
				}
				delete(fields, storedMetadataField)
				rawBlock, err := json.Marshal(fields)
				if err != nil {
					return Bundle{}, fmt.Errorf("decode stored chain bundle block: %w", err)
				}
				return DecodeBlock(rawBlock, rawUncles)
			}
		}
	}

	hashes, err := UncleHashes(raw)
	if err != nil {
		return Bundle{}, err
	}
	if len(hashes) != 0 {
		return Bundle{}, ErrStoredUncleHeadersUnavailable
	}
	return DecodeBlock(raw, nil)
}
