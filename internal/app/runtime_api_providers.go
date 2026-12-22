package app

import (
	"context"

	"github.com/islishude/etherview/internal/accelerator"
	"github.com/islishude/etherview/internal/config"
)

func newAPITraceCache(ctx context.Context, cfg config.Config) (accelerator.BlobStore, error) {
	if cfg.Adapters.S3Endpoint == "" {
		return nil, nil
	}
	return accelerator.NewS3BlobStore(ctx, cfg.Adapters.S3Endpoint, accelerator.S3Options{
		Bucket: cfg.Adapters.S3Bucket, Prefix: cfg.Adapters.S3Prefix, Region: cfg.Adapters.S3Region,
		AccessKey: cfg.Adapters.S3AccessKey, SecretKey: cfg.Adapters.S3SecretKey,
		SessionToken: cfg.Adapters.S3SessionToken, PathStyle: cfg.Adapters.S3PathStyle,
		OperationTimeout: cfg.Adapters.OperationTimeout, MaxObjectBytes: cfg.Adapters.S3MaxObjectBytes,
	})
}
