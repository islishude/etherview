// Package decimal parses canonical decimal quantities shared by explorer protocols.
package decimal

import "strconv"

// ParseUint64 accepts "0" or an unsigned base-ten integer without leading zeros.
func ParseUint64(value string) (uint64, error) {
	if value == "" || len(value) > 1 && value[0] == '0' {
		return 0, strconv.ErrSyntax
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return 0, strconv.ErrSyntax
		}
	}
	return strconv.ParseUint(value, 10, 64)
}
