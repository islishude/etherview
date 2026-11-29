package netpolicy

import (
	"net/url"
	"strings"
)

// HasInvalidPathSegment reports malformed escapes or a parent segment after
// unescaping each slash-delimited segment once.
func HasInvalidPathSegment(value string) bool {
	for segment := range strings.SplitSeq(value, "/") {
		decoded, err := url.PathUnescape(segment)
		if err != nil || decoded == ".." {
			return true
		}
	}
	return false
}
