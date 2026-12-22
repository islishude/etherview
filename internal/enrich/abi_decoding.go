package enrich

import (
	"context"
	"fmt"
	"slices"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/abicontract"
	"github.com/islishude/etherview/internal/abidecode"
	pgx "github.com/jackc/pgx/v5"
)

type abiDecodeSummary struct {
	counts        map[abidecode.DecodeStatus]int
	unbound       int
	diamondRouted int
	bindings      int
}

func (processor *PostgresABIProcessor) decodeObservations(
	ctx context.Context,
	tx pgx.Tx,
	job Job,
	observations []abiObservation,
	registry *abidecode.Registry,
	baseBindings map[abidecode.Identity][]persistedABIBinding,
	persistedBindings map[string]struct{},
	diamondAuxiliaryWarnings map[abidecode.Identity]string,
	bindingsCount int,
) (abiDecodeSummary, error) {
	counts := map[abidecode.DecodeStatus]int{}
	unbound, diamondRouted := 0, 0
	routeCache := make(map[diamondABIRouteKey]diamondABIRoute)
	facetBindingCache := make(map[diamondABIRouteKey]*persistedABIBinding)
	var err error
	mutable := make(map[abidecode.Identity]bool, len(baseBindings))
	for identity, bindings := range baseBindings {
		mutable[identity] = slices.ContainsFunc(bindings, func(b persistedABIBinding) bool {
			return b.binding.Source == abicontract.SourceProxyImplementation && !b.fixedImplementation
		})
	}
	for _, observation := range observations {
		if !observation.identityResolved {
			unbound++
			continue
		}
		identity := observation.identity
		activeRegistry := registry
		routeWarning := diamondAuxiliaryWarnings[identity]
		if selector, functionObservation := diamondFunctionObservation(observation); functionObservation {
			key := routeKeyForObservation(observation, selector)
			route, cached := routeCache[key]
			if !cached {
				route, err = resolveDiamondABIRoute(ctx, tx, job, observation, selector)
				if err != nil {
					return abiDecodeSummary{}, err
				}
				routeCache[key] = route
			}
			if route.detected {
				diamondRouted++
				routeWarning = route.warning
				routeRegistry, registryErr := abidecode.NewRegistryWithLimits(processor.limits)
				if registryErr != nil {
					return abiDecodeSummary{}, Permanent(registryErr)
				}
				candidates := []persistedABIBinding{}
				if route.exact && route.facet != (common.Address{}) {
					candidates, registryErr = diamondFunctionCandidates(
						baseBindings[identity], route, selector, processor.limits,
					)
					if registryErr != nil {
						return abiDecodeSummary{}, Permanent(fmt.Errorf("filter target ABI for Diamond route: %w", registryErr))
					}
					if route.facet != observation.target {
						facetCandidate, bindingCached := facetBindingCache[key]
						if !bindingCached {
							candidate, candidateFound, loadErr := loadDiamondFacetABIBinding(
								ctx, tx, identity, route, selector, processor.limits,
							)
							if loadErr != nil {
								return abiDecodeSummary{}, loadErr
							}
							if candidateFound {
								facetCandidate = &candidate
							}
							facetBindingCache[key] = facetCandidate
						}
						if facetCandidate != nil {
							candidates = append(candidates, *facetCandidate)
							bindingKey := abiBindingKey(*facetCandidate)
							if _, alreadyPersisted := persistedBindings[bindingKey]; !alreadyPersisted {
								if err := persistABIBinding(ctx, tx, *facetCandidate); err != nil {
									return abiDecodeSummary{}, err
								}
								persistedBindings[bindingKey] = struct{}{}
								bindingsCount++
							}
						} else if routeWarning == "" {
							routeWarning = "active Diamond facet has no selector-matching verified ABI"
						}
					}
				}
				for _, candidate := range candidates {
					if err := routeRegistry.RegisterJSON(candidate.binding, candidate.abi); err != nil {
						return abiDecodeSummary{}, Permanent(fmt.Errorf("register Diamond-routed ABI binding: %w", err))
					}
				}
				activeRegistry = routeRegistry
			}
		}
		// Keep the selector route for Diamond calls whose position within a
		// block determines the facet. Ordinary frames and revert payloads
		// are displayed only in trace details. Their ABI bindings above
		// suffice, so do not decode and store every frame here.
		if observation.objectKind == abiObjectTraceRevert || (observation.objectKind == abiObjectTraceCalldata && activeRegistry == registry) {
			continue
		}
		result := decodeABIObservation(activeRegistry, identity, observation, mutable[identity])
		appendDecodeWarning(&result, routeWarning)
		if err := persistABIDecoding(ctx, tx, job, identity, observation, result); err != nil {
			return abiDecodeSummary{}, err
		}
		counts[result.result.Status]++
	}
	return abiDecodeSummary{
		counts: counts, unbound: unbound, diamondRouted: diamondRouted, bindings: bindingsCount,
	}, nil
}
