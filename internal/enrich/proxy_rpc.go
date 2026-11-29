package enrich

import (
	"context"
	"errors"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/abidecode"
)

type rpcProxyDetector struct {
	memo             *proxyDetectionRPCMemo
	detectionContext *ProxyDetectionContext
	caller           rpcCaller
	limits           ProxyLimits
	artifact         func(context.Context, common.Address, common.Hash) (proxyArtifactEvidence, bool, error)
	cloneCreation    func(context.Context, common.Address, []byte) (bool, error)
	safeEnabled      bool
	diamondEnabled   bool
	observer         ProxyDetectionObserver
}

func (detector rpcProxyDetector) detectBlock(ctx context.Context, job Job, candidates []proxyCandidate) ([]proxyDetection, error) {
	if detector.caller == nil {
		return nil, errors.New("proxy RPC detector is not configured")
	}
	if detector.memo == nil {
		detector.memo = &proxyDetectionRPCMemo{}
	}
	result := make([]proxyDetection, 0, len(candidates))
	var pending pendingInputs
	for _, candidate := range candidates {
		started := time.Now()
		detectionContext, err := newProxyDetectionContext(
			job.ChainID, candidate.address, job.BlockNumber, job.BlockHash,
			ProxyDetectionBulk, detector.caller, detector.limits.MaxCodeBytes, detector.memo,
		)
		if err != nil {
			return nil, err
		}
		beforeCounters := detectionContext.Counters()
		standard := &standardProxyDetector{scanner: detector, candidate: candidate}
		cwiaDetector := &soladyLegacyCWIAProxyDetector{candidate: candidate}
		detectors := []ProxyDetector{cwiaDetector, standard}
		if detector.diamondEnabled {
			detectors = append(detectors, newDiamondProxyDetector(candidate))
		}
		if detector.safeEnabled {
			detectors = append(detectors, newSafeProxyDetector())
		}
		resolved, err := RunProxyDetectors(ctx, detectionContext, detectors)
		if pending.deferPending(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if resolved.observation == nil {
			return nil, Permanent(errors.New("proxy detector framework omitted its authoritative observation"))
		}
		detection := *resolved.observation
		resolved.observation = nil
		detection.resolution = resolved
		if detector.observer != nil {
			counters := detectionContext.Counters().since(beforeCounters)
			detector.observer.ObserveProxyDetectionRun(
				time.Since(started), counters.GetCode, counters.GetStorageAt, counters.Call,
				counters.GetCodeErrors, counters.GetStorageAtErrors, counters.CallErrors,
				len(resolved.Conflicts) != 0,
			)
			for _, outcome := range resolved.Outcomes {
				detector.observer.RecordProxyDetectionResult(
					outcome.Detector, string(outcome.Family), string(outcome.Status),
					string(outcome.Confidence),
				)
			}
		}
		result = append(result, detection)
	}
	if pending.err != nil {
		return nil, pending.err
	}
	return result, nil
}

func (detector rpcProxyDetector) recognizeStandard(
	ctx context.Context,
	candidate proxyCandidate,
) (proxyDetection, error) {
	code, err := detector.getCode(ctx, candidate.address)
	if err != nil {
		return proxyDetection{}, err
	}
	detection := proxyDetection{candidate: candidate, code: code, codeHash: codeHash(code)}
	if len(code) == 0 {
		return detection, nil
	}
	if minimal, ok := DetectEIP1167(code); ok {
		if minimal.Implementation == (common.Address{}) {
			detection.rejected = "minimal_zero_implementation"
			return detection, nil
		}
		if minimal.ImmutableArgsTooLarge {
			detection.rejected = "immutable_args_too_large"
			return detection, nil
		}
		if minimal.Implementation == candidate.address {
			detection.rejected = "self_implementation"
			return detection, nil
		}
		immutableArgsExact := false
		if len(minimal.TrailingData) != 0 {
			if detector.cloneCreation != nil {
				immutableArgsExact, err = detector.cloneCreation(ctx, candidate.address, code)
				if err != nil {
					return proxyDetection{}, err
				}
			}
			if !immutableArgsExact {
				// A canonical EIP-1167 prefix with trailing bytes is only a
				// candidate until a published CREATE/CREATE2 trace proves that
				// the exact OpenZeppelin initcode returned this runtime. Keep the
				// negative generation so a later Trace publication can promote it
				// without mutating an earlier proxy observation.
				detection.rejected = "immutable_args_creation_unverified"
				return detection, nil
			}
		}
		implementationCode, err := detector.getCode(ctx, minimal.Implementation)
		if err != nil {
			return proxyDetection{}, err
		}
		detection.proxy = &proxyResolution{
			kind: ProxyMinimal1167, pattern: ProxyPatternClone, evidenceState: "exact",
			implementation:     minimal.Implementation,
			implementationCode: implementationCode, implementationHash: codeHash(implementationCode),
			minimalExact: minimal.Exact, immutableArgsExact: immutableArgsExact,
			immutableArgs: common.CopyBytes(minimal.TrailingData),
		}
		return detection, nil
	}
	var pending pendingInputs
	implementationWord, err := detector.getStorage(ctx, candidate.address, EIP1967ImplementationSlot)
	if err != nil && !pending.deferPending(err) {
		return proxyDetection{}, err
	}
	beaconWord, err := detector.getStorage(ctx, candidate.address, EIP1967BeaconSlot)
	if err != nil && !pending.deferPending(err) {
		return proxyDetection{}, err
	}
	adminWord, err := detector.getStorage(ctx, candidate.address, EIP1967AdminSlot)
	if err != nil && !pending.deferPending(err) {
		return proxyDetection{}, err
	}
	if pending.err != nil {
		return proxyDetection{}, pending.err
	}
	implementationSlot, implementationSlotValid := strictStorageAddress(implementationWord)
	beaconSlot, beaconSlotValid := strictStorageAddress(beaconWord)
	adminSlot, adminSlotValid := strictStorageAddress(adminWord)

	var proxyArtifact proxyArtifactEvidence
	var artifactFound bool
	if detector.artifact != nil {
		proxyArtifact, artifactFound, err = detector.artifact(ctx, candidate.address, detection.codeHash)
		if err != nil {
			return proxyDetection{}, err
		}
	}
	if artifactFound {
		detection.exact, err = detector.resolveAuthenticatedArtifact(
			ctx, candidate, detection.codeHash, proxyArtifact,
			implementationSlot, implementationSlotValid,
			beaconSlot, beaconSlotValid, adminSlot, adminSlotValid,
		)
		if err != nil {
			return proxyDetection{}, err
		}
	}

	references, slotsErr := ParseEIP1967Storage(implementationWord, beaconWord)
	if slotsErr != nil || len(references) > 1 {
		if detection.exact == nil {
			if slotsErr != nil {
				detection.rejected = "invalid_slot_address"
			} else {
				detection.rejected = "ambiguous_slots"
			}
			return detection, nil
		}
		detection.proxy = genericResolutionFromArtifact(detection.exact, adminSlot, adminSlotValid, beaconSlot, beaconSlotValid)
		return detection, nil
	}
	if len(references) == 0 {
		if detection.exact != nil {
			detection.proxy = genericResolutionFromArtifact(detection.exact, adminSlot, adminSlotValid, beaconSlot, beaconSlotValid)
		}
		return detection, nil
	}
	reference := references[0]
	resolution := &proxyResolution{kind: reference.Kind, pattern: ProxyPatternUnknown, evidenceState: "generic"}
	implementation := reference.Target
	if reference.Kind == ProxyBeacon {
		beaconAddress := reference.Target
		beaconCode, codeErr := detector.getCode(ctx, beaconAddress)
		if codeErr != nil {
			return proxyDetection{}, codeErr
		}
		if len(beaconCode) == 0 {
			if detection.exact != nil {
				detection.proxy = genericResolutionFromArtifact(detection.exact, adminSlot, adminSlotValid, beaconSlot, beaconSlotValid)
				return detection, nil
			}
			detection.rejected = "beacon_has_no_code"
			return detection, nil
		}
		var valid bool
		implementation, valid, err = detector.beaconImplementation(ctx, beaconAddress)
		if err != nil {
			return proxyDetection{}, err
		}
		if !valid {
			if detection.exact != nil {
				detection.proxy = genericResolutionFromArtifact(detection.exact, adminSlot, adminSlotValid, beaconSlot, beaconSlotValid)
				return detection, nil
			}
			detection.rejected = "invalid_beacon_implementation"
			return detection, nil
		}
		resolution.evidenceState = "partial"
		resolution.beacon = &beaconAddress
		resolution.beaconCode = beaconCode
		resolution.beaconHash = codeHash(beaconCode)
	}
	if implementation == candidate.address {
		detection.rejected = "self_implementation"
		return detection, nil
	}
	implementationCode, err := detector.getCode(ctx, implementation)
	if err != nil {
		return proxyDetection{}, err
	}
	if len(implementationCode) == 0 {
		if detection.exact != nil {
			detection.proxy = genericResolutionFromArtifact(detection.exact, adminSlot, adminSlotValid, beaconSlot, beaconSlotValid)
			return detection, nil
		}
		detection.rejected = "implementation_has_no_code"
		return detection, nil
	}
	resolution.implementation = implementation
	resolution.implementationCode = implementationCode
	resolution.implementationHash = codeHash(implementationCode)
	if reference.Kind == ProxyEIP1967 && adminSlotValid && adminSlot != (common.Address{}) {
		adminCode, codeErr := detector.getCode(ctx, adminSlot)
		if codeErr != nil {
			return proxyDetection{}, codeErr
		}
		resolution.admin = &adminSlot
		resolution.adminCode = adminCode
		resolution.adminHash = codeHash(adminCode)
		resolution.evidenceState = "partial"
	}
	detection.proxy = resolution
	return detection, nil
}

func strictStorageAddress(word common.Hash) (common.Address, bool) {
	if word == (common.Hash{}) {
		return common.Address{}, true
	}
	address, err := abidecode.AddressFromWord(word)
	return address, err == nil
}

func genericResolutionFromArtifact(
	exact *proxyArtifactResolution,
	adminSlot common.Address,
	adminSlotValid bool,
	beaconSlot common.Address,
	beaconSlotValid bool,
) *proxyResolution {
	_ = adminSlot
	_ = adminSlotValid
	_ = beaconSlot
	_ = beaconSlotValid
	resolution := exact.proxyResolution
	resolution.pattern = ProxyPatternUnknown
	resolution.standardVersion = ""
	resolution.evidenceState = "generic"
	resolution.admin = nil
	resolution.adminCode = nil
	resolution.adminHash = common.Hash{}
	resolution.beacon = nil
	resolution.beaconCode = nil
	resolution.beaconHash = common.Hash{}
	return &resolution
}

func (detector rpcProxyDetector) resolveAuthenticatedArtifact(
	ctx context.Context,
	candidate proxyCandidate,
	proxyCodeHash common.Hash,
	artifact proxyArtifactEvidence,
	implementationSlot common.Address,
	implementationSlotValid bool,
	beaconSlot common.Address,
	beaconSlotValid bool,
	adminSlot common.Address,
	adminSlotValid bool,
) (*proxyArtifactResolution, error) {
	if artifact.standardVersion != OpenZeppelin561Standard {
		return nil, Permanent(errors.New("authenticated proxy artifact has an unsupported version"))
	}
	exact := &proxyArtifactResolution{
		proxyArtifactJob: artifact.verificationJob,
		evidence:         map[string]any{"official_sources": true},
	}
	loadImplementation := func(address common.Address) (bool, error) {
		if address == (common.Address{}) || address == candidate.address {
			return false, nil
		}
		implementationCode, err := detector.getCode(ctx, address)
		if err != nil {
			return false, err
		}
		if len(implementationCode) == 0 {
			return false, nil
		}
		exact.implementation = address
		exact.implementationCode = implementationCode
		exact.implementationHash = codeHash(implementationCode)
		return true, nil
	}
	switch artifact.kind {
	case "transparent_proxy":
		if artifact.runtimeImmutable == nil || !implementationSlotValid {
			return nil, nil
		}
		ok, err := loadImplementation(implementationSlot)
		if err != nil || !ok {
			return nil, err
		}
		adminCode, err := detector.getCode(ctx, *artifact.runtimeImmutable)
		if err != nil {
			return nil, err
		}
		if len(adminCode) == 0 {
			return nil, nil
		}
		admin := *artifact.runtimeImmutable
		exact.kind, exact.pattern = ProxyEIP1967, ProxyPatternTransparent
		exact.standardVersion, exact.evidenceState = OpenZeppelin561Standard, "exact"
		exact.admin = &admin
		exact.adminCode, exact.adminHash = adminCode, codeHash(adminCode)
		exact.evidence["admin_authority"] = "runtime_immutable"
		exact.evidence["admin_slot_matches"] = adminSlotValid && adminSlot == admin
	case "beacon_proxy":
		if artifact.runtimeImmutable == nil {
			return nil, nil
		}
		beacon := *artifact.runtimeImmutable
		beaconCode, err := detector.getCode(ctx, beacon)
		if err != nil {
			return nil, err
		}
		if len(beaconCode) == 0 {
			return nil, nil
		}
		implementation, valid, err := detector.beaconImplementation(ctx, beacon)
		if err != nil || !valid {
			return nil, err
		}
		ok, err := loadImplementation(implementation)
		if err != nil || !ok {
			return nil, err
		}
		exact.kind, exact.pattern = ProxyBeacon, ProxyPatternBeacon
		exact.standardVersion, exact.evidenceState = OpenZeppelin561Standard, "exact"
		exact.beacon = &beacon
		exact.beaconCode, exact.beaconHash = beaconCode, codeHash(beaconCode)
		exact.evidence["beacon_authority"] = "runtime_immutable"
		exact.evidence["beacon_slot_matches"] = beaconSlotValid && beaconSlot == beacon
	case "erc1967_proxy":
		if !implementationSlotValid {
			return nil, nil
		}
		ok, err := loadImplementation(implementationSlot)
		if err != nil || !ok {
			return nil, err
		}
		exact.kind, exact.pattern = ProxyEIP1967, ProxyPatternERC1967
		exact.standardVersion, exact.evidenceState = OpenZeppelin561Standard, "exact"
	default:
		return nil, nil
	}
	exact.evidence["proxy_code_hash"] = proxyCodeHash.Hex()
	return exact, nil
}

func (detector rpcProxyDetector) detectBeaconBlock(
	ctx context.Context,
	job Job,
	candidates []proxyCandidate,
) ([]beaconDetection, error) {
	if detector.caller == nil {
		return nil, errors.New("proxy RPC detector is not configured")
	}
	if detector.memo == nil {
		detector.memo = &proxyDetectionRPCMemo{}
	}
	result := make([]beaconDetection, 0, len(candidates))
	var pending pendingInputs
	for _, candidate := range candidates {
		detectionContext, err := newProxyDetectionContext(job.ChainID, candidate.address, job.BlockNumber, job.BlockHash, ProxyDetectionBulk, detector.caller, detector.limits.MaxCodeBytes, detector.memo)
		if err != nil {
			return nil, err
		}
		detector.detectionContext = detectionContext
		detection, err := detector.detectBeacon(ctx, candidate)
		if pending.deferPending(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		result = append(result, detection)
	}
	if pending.err != nil {
		return nil, pending.err
	}
	return result, nil
}

func (detector rpcProxyDetector) detectBeacon(
	ctx context.Context,
	candidate proxyCandidate,
) (beaconDetection, error) {
	code, err := detector.getCode(ctx, candidate.address)
	if err != nil {
		return beaconDetection{}, err
	}
	detection := beaconDetection{candidate: candidate, code: code, codeHash: codeHash(code)}
	if len(code) == 0 {
		return detection, nil
	}
	implementation, valid, err := detector.beaconImplementation(ctx, candidate.address)
	if err != nil {
		return beaconDetection{}, err
	}
	if !valid {
		detection.rejected = "invalid_beacon_implementation"
		return detection, nil
	}
	if implementation == candidate.address {
		detection.rejected = "self_implementation"
		return detection, nil
	}
	implementationCode, err := detector.getCode(ctx, implementation)
	if err != nil {
		return beaconDetection{}, err
	}
	if len(implementationCode) == 0 {
		detection.rejected = "implementation_has_no_code"
		return detection, nil
	}
	detection.implementation = implementation
	detection.implementationCode = implementationCode
	detection.implementationHash = codeHash(implementationCode)
	return detection, nil
}

func (detector rpcProxyDetector) getCode(ctx context.Context, address common.Address) ([]byte, error) {
	return detector.detectionContext.GetCode(ctx, address)
}

func (detector rpcProxyDetector) getStorage(ctx context.Context, address common.Address, slot common.Hash) (common.Hash, error) {
	return detector.detectionContext.GetStorageAt(ctx, address, slot)
}

func (detector rpcProxyDetector) beaconImplementation(ctx context.Context, beacon common.Address) (common.Address, bool, error) {
	input, err := packStateProbe("implementation")
	if err != nil {
		return common.Address{}, false, Permanent(err)
	}
	result, err := detector.detectionContext.Call(ctx, ProxyCallInput{To: beacon, Data: input, MaxReturnBytes: common.HashLength})
	if err != nil {
		return common.Address{}, false, err
	}
	if !result.Success {
		return common.Address{}, false, nil
	}
	implementation, err := ParseBeaconImplementation(result.Data)
	if err != nil {
		return common.Address{}, false, nil
	}
	return implementation, true, nil
}
