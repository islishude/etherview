package previewmetadatae2e

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/core"
	"github.com/islishude/etherview/internal/config"
	"gopkg.in/yaml.v3"
)

// The custom Preview genesis must include the system contracts installed by
// the pinned Geth developer genesis; enabling forks alone cannot deploy them.
func TestPreviewGenesisSystemContracts(t *testing.T) {
	data, err := os.ReadFile("../../preview/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"../../preview/genesis.json", "../../preview/reth/genesis.json"} {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var genesis core.Genesis
			if err := json.Unmarshal(data, &genesis); err != nil {
				t.Fatal(err)
			}
			if genesis.Config.AmsterdamTime == nil || *genesis.Config.AmsterdamTime != 0 {
				t.Fatal("Preview must activate Amsterdam at genesis")
			}
			if cfg.Chain.AmsterdamTime == nil || *cfg.Chain.AmsterdamTime != *genesis.Config.AmsterdamTime {
				t.Fatal("explorer and Preview execution node disagree on Amsterdam activation")
			}
			for address, want := range core.SystemContractAllocs() {
				got, ok := genesis.Alloc[address]
				if !ok {
					t.Errorf("missing system contract %s", address)
					continue
				}
				if !bytes.Equal(got.Code, want.Code) || got.Nonce != want.Nonce || got.Balance == nil || got.Balance.Cmp(want.Balance) != 0 {
					t.Errorf("system contract %s differs from pinned Geth developer allocation", address)
				}
			}
		})
	}
}
