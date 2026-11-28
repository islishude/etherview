package config

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSharedPreviewConfigSecurity(t *testing.T) {
	data, err := os.ReadFile("../../preview/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var preview Config
	if err := yaml.Unmarshal(data, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Metadata.UnsafeAllowPrivateNetworks {
		t.Fatal("shared Preview config enables private metadata networks")
	}
	origins := preview.Metadata.ImageNavigationAllowedOrigins
	if len(origins) != 1 || origins[0] != "https://ipfs.etherview.localhost" {
		t.Fatal("Preview image navigation must be confined to its IPFS gateway")
	}
	if preview.Consensus.URL != "" || len(preview.Consensus.Headers) != 0 {
		t.Fatal("shared Preview config contains a Beacon endpoint or headers")
	}
	blobs := preview.Consensus.Blobs
	if blobs.AccessKey != "" || blobs.SecretKey != "" || blobs.SessionToken != "" {
		t.Fatal("shared Preview config contains archive credentials")
	}
}

func TestDeFiDefaultsToDisabled(t *testing.T) {
	if Default().DeFi.Enabled {
		t.Fatal("production DeFi must remain opt-in")
	}
}
