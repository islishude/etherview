package components

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Role string

const (
	RoleAPI          Role = "api"
	RoleVerification Role = "verification"
	RoleSync         Role = "sync"
	RoleEnrich       Role = "enrich"
	RoleTrace        Role = "trace"
	RoleMetadata     Role = "metadata"
	RoleMaintenance  Role = "maintenance"
)

// Roles is a normalized runtime role selection in stable configuration order.
type Roles []Role

// Names returns the configuration and CLI representation of the selection.
func (roles Roles) Names() []string {
	names := make([]string, len(roles))
	for i, role := range roles {
		names[i] = string(role)
	}
	return names
}

// ParseRoles validates roles, expands all, removes duplicates, and returns
// roles in stable architectural order.
func ParseRoles(input []string) (Roles, error) {
	if len(input) == 0 {
		return nil, errors.New("runtime.roles cannot be empty")
	}
	order := [...]Role{RoleAPI, RoleSync, RoleEnrich, RoleTrace, RoleMetadata, RoleMaintenance, RoleVerification}
	wanted := make(map[Role]bool, len(input))
	for _, raw := range input {
		for name := range strings.SplitSeq(raw, ",") {
			role := Role(strings.ToLower(strings.TrimSpace(name)))
			if role == "" {
				continue
			}
			if role == "all" {
				for _, item := range order {
					wanted[item] = true
				}
				continue
			}
			if role == "verify" {
				return nil, errors.New(`runtime role "verify" was removed; use the verification role`)
			}
			if !slices.Contains(order[:], role) {
				return nil, fmt.Errorf("unsupported runtime role %q", role)
			}
			wanted[role] = true
		}
	}
	if len(wanted) == 0 {
		return nil, errors.New("runtime.roles cannot be empty")
	}
	out := make(Roles, 0, len(wanted))
	for _, role := range order {
		if wanted[role] {
			out = append(out, role)
		}
	}
	return out, nil
}
