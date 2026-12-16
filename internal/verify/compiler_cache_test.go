package verify

import (
	"context"
	"crypto/sha256"
)

type immediateCompilerCacheInstallLocker struct{}

func (immediateCompilerCacheInstallLocker) WithCompilerCacheInstallLock(
	_ context.Context,
	_ [sha256.Size]byte,
	action func() error,
) error {
	return action()
}

var testCompilerCacheInstallLocker CompilerCacheInstallLocker = immediateCompilerCacheInstallLocker{}
