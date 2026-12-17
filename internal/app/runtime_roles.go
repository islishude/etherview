package app

import (
	"github.com/islishude/etherview/internal/components"
	"github.com/islishude/etherview/internal/config"
)

func componentRoles(names []string) ([]components.Role, map[components.Role]bool, error) {
	roles, err := components.ParseRoles(names)
	if err != nil {
		return nil, nil, err
	}
	set := make(map[components.Role]bool, len(roles))
	for _, role := range roles {
		set[role] = true
	}
	return roles, set, nil
}

func needsRPC(roles map[components.Role]bool) bool {
	return roles[components.RoleSync]
}

func traceWorkersEnabled(features config.FeatureConfig) bool {
	return features.Trace || features.StateDiff
}

func roleUsesNATSWake(role components.Role, cfg config.Config) bool {
	return role == components.RoleVerification && cfg.Features.Verification || role == components.RoleAPI || role == components.RoleSync || role == components.RoleEnrich ||
		role == components.RoleTrace && traceWorkersEnabled(cfg.Features)
}

func rolesUseNATSWake(roles []components.Role, cfg config.Config) bool {
	for _, role := range roles {
		if roleUsesNATSWake(role, cfg) {
			return true
		}
	}
	return false
}
