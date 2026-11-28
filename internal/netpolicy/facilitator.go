package netpolicy

import "strings"

// ReservedFacilitatorHeader identifies transport and payment protocol fields
// that operator-supplied facilitator credentials may not override. The caller
// supplies a canonical HTTP field name.
func ReservedFacilitatorHeader(name string) bool {
	switch name {
	case "Host", "Connection", "Content-Length", "Transfer-Encoding",
		"Proxy-Authorization", "Proxy-Authenticate", "Trailer", "Upgrade":
		return true
	default:
		return strings.HasPrefix(strings.ToLower(name), "payment-")
	}
}
