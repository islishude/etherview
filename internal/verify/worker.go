package verify

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	vyper "github.com/islishude/etherview/compiler/vyper"
	"github.com/islishude/etherview/internal/polling"

	"github.com/islishude/etherview/internal/geascompiler"
)

type WorkerOptions struct {
	Wake           <-chan struct{}
	Importer       SourceImporter
	ServiceName    string
	WorkerID       string
	LeaseDuration  time.Duration
	PollInterval   time.Duration
	MaxOutputBytes int
	Observer       VerificationObserver
	Sourcify       *SourcifyClient
}

var errDispatchUnknown = errors.New("sourcify submission outcome unknown")

type sourcifyDispatchStore interface {
	startDispatch(context.Context, VerificationLease, string) (sourcifyPoll, error)
	acknowledgeDispatch(context.Context, string, string) error
}

type JobEvent string

const (
	JobEventStarted         JobEvent = "started"
	JobEventTransitioned    JobEvent = "transitioned"
	JobEventExecutionFailed JobEvent = "execution_failed"
)

type JobTransition struct {
	Event     JobEvent
	Component string
	WorkerID  string
	Job       VerificationJob
	Result    string
	Outcome   string
	ErrorCode ErrorCode
	Duration  time.Duration
}

// VerificationObserver receives only controlled job identity and result
// fields, never source documents, compiler output, or nested errors.
type VerificationObserver interface {
	RecordVerificationJob(JobTransition)
}

type verificationAvailabilityObserver interface {
	RecordVerificationCompiler(family string, available bool)
}

func (options *WorkerOptions) defaults() {
	if options.ServiceName == "" {
		options.ServiceName = "contract-verification-worker"
	}
	if options.LeaseDuration <= 0 {
		options.LeaseDuration = 2 * time.Minute
	}
	if options.PollInterval <= 0 {
		options.PollInterval = time.Second
	}
	if options.MaxOutputBytes <= 0 {
		options.MaxOutputBytes = 64 << 20
	}
}

type Worker struct {
	repository WorkerRepository
	compiler   Compiler
	options    WorkerOptions
}

func NewWorker(repository WorkerRepository, compiler Compiler, options WorkerOptions) (*Worker, error) {
	if repository == nil {
		return nil, errors.New("verification worker requires a repository")
	}
	if compiler == nil {
		return nil, errors.New("verification worker requires a compiler")
	}
	options.defaults()
	options.ServiceName = strings.TrimSpace(options.ServiceName)
	options.WorkerID = strings.TrimSpace(options.WorkerID)
	if options.ServiceName == "" || options.WorkerID == "" {
		return nil, errors.New("verification worker service and worker IDs are required")
	}
	if len(options.ServiceName) > 128 || len(options.WorkerID) > 128 {
		return nil, errors.New("verification worker service or worker ID exceeds 128 bytes")
	}
	if options.LeaseDuration < 3*time.Millisecond {
		return nil, errors.New("verification worker limits are invalid")
	}
	return &Worker{repository: repository, compiler: compiler, options: options}, nil
}

func (worker *Worker) Name() string {
	return worker.options.ServiceName
}

func (worker *Worker) Run(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		found, err := worker.processOneRunnable(ctx, worker.compilerAvailability(ctx))
		leaseLost := recoverableVerificationLeaseLoss(err) || errors.Is(err, errImportRetry)
		if err != nil && !leaseLost {
			return err
		}
		if !found || leaseLost {
			if err := polling.Wait(ctx, worker.options.PollInterval, worker.options.Wake); err != nil {
				return err
			}
		}
	}
}

func (worker *Worker) ProcessOne(ctx context.Context) (bool, error) {
	return worker.processOneRunnable(ctx, CompilerAvailability{SolcJS: true, Geas: true, Vyper: true})
}

// WorkerRepository expresses every durable capability required before work is claimed.
// Read-only service queries deliberately belong to a separate interface.
type WorkerRepository interface {
	ClaimRunnable(context.Context, string, time.Duration, CompilerAvailability) (VerificationLease, bool, error)
	Renew(context.Context, VerificationLease, time.Duration) error
	BindCompiler(context.Context, VerificationLease, CompilerProvenance) error
	Fail(context.Context, VerificationLease, ErrorCode) error
	CompleteV2(context.Context, VerificationLease, string, json.RawMessage, ...AuthenticatedCompilation) error
	CompleteProxyV2(context.Context, VerificationLease) error
}

var _ WorkerRepository = (*PostgresRepository)(nil)

func (worker *Worker) compilerAvailability(ctx context.Context) CompilerAvailability {
	if runtime, ok := worker.compiler.(interface {
		Availability(context.Context) CompilerAvailability
	}); ok {
		return runtime.Availability(ctx)
	}
	if runtime, ok := worker.compiler.(interface {
		CompilerAvailable(context.Context) bool
	}); ok {
		available := runtime.CompilerAvailable(ctx)
		return CompilerAvailability{SolcJS: available, Geas: available, Vyper: available}
	}
	runtime, ok := worker.compiler.(interface{ Ready() bool })
	if !ok {
		return CompilerAvailability{SolcJS: true, Geas: true, Vyper: true}
	}
	available := runtime.Ready()
	return CompilerAvailability{SolcJS: available, Geas: available, Vyper: available}
}

func (worker *Worker) processOneRunnable(
	ctx context.Context,
	availability CompilerAvailability,
) (bool, error) {
	if observer, ok := worker.options.Observer.(verificationAvailabilityObserver); ok {
		observer.RecordVerificationCompiler(string(CompilerFamilySolcJS), availability.SolcJS)
		observer.RecordVerificationCompiler(string(CompilerFamilyGeas), availability.Geas)
		observer.RecordVerificationCompiler(string(CompilerFamilyVyper), availability.Vyper)
	}
	if client := worker.options.Sourcify; client != nil {
		availability.Sourcify = true
		availability.Upstream = client.baseURL.String()
	}
	lease, found, err := worker.repository.ClaimRunnable(
		ctx, worker.options.WorkerID, worker.options.LeaseDuration, availability,
	)
	if err != nil || !found {
		return found, err
	}
	lease.startedAt = time.Now()
	worker.observe(lease, JobEventStarted, "", "", "")
	err = worker.processLease(ctx, lease)
	if err != nil && ctx.Err() == nil {
		worker.observe(lease, JobEventExecutionFailed, "error", "", "")
	}
	return true, err
}

func (worker *Worker) processLease(ctx context.Context, lease VerificationLease) error {
	if lease.Job.RequestV2 == nil {
		return errors.New("verification job payload is invalid")
	}
	if lease.Job.RequestV2.Kind == JobSourcifyImport {
		prepared, err := worker.prepareImport(ctx, lease)
		if errors.Is(err, errImportFinished) {
			return nil
		}
		if err != nil {
			return err
		}
		lease = prepared
	}
	return worker.processLeaseV2(ctx, lease)
}

func (worker *Worker) processLeaseV2(ctx context.Context, lease VerificationLease) error {
	repository := worker.repository
	request := lease.Job.RequestV2
	if request.Language == LanguageVyper {
		recipe, err := vyper.Lookup(request.CompilerVersion)
		if err != nil || request.VyperLockDigest != recipe.Digest() {
			return worker.failLease(ctx, lease, ErrorCompilerProvenanceMismatch)
		}
	}
	if request.Kind == JobProxy {
		if err := repository.CompleteProxyV2(ctx, lease); err != nil {
			if errors.Is(err, ErrTargetNotCanonical) {
				return worker.failLease(ctx, lease, ErrorTargetNotCanonical)
			}
			return err
		}
		worker.observe(lease, JobEventTransitioned, "succeeded", "proxy_success", "")
		return nil
	}
	if request.Kind == JobSourcify || request.Kind == JobSourcifyFromEtherscan {
		client := worker.options.Sourcify
		dispatches, ok := repository.(sourcifyDispatchStore)
		if client == nil || !ok {
			return worker.failLease(ctx, lease, ErrorSourcifyUnavailable)
		}
		result, err := runWithLeaseHeartbeat(ctx, worker, lease, func(ctx context.Context) (SourcifyWorkflowResult, error) {
			target, err := dispatches.startDispatch(ctx, lease, client.baseURL.String())
			if err != nil {
				return SourcifyWorkflowResult{}, err
			}
			if target.ticket != "" {
				return client.pollTicket(ctx, target)
			}
			return client.runV2(ctx, request.Kind, request.SourcifyRequest, func(id string) error {
				save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				return dispatches.acknowledgeDispatch(save, lease.Job.ID, id)
			})
		})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, ErrLeaseLost) {
				return ErrLeaseLost
			}
			if errors.Is(err, errDispatchUnknown) {
				return worker.failLease(ctx, lease, ErrorSourcifyUnknown)
			}
			if errors.Is(err, ErrSourcifyInvalidResponse) {
				return worker.failLease(ctx, lease, ErrorSourcifyMismatch)
			}
			// A subsequent claim resumes GETs only. Preserve the ticket even
			// after the automatic polling budget has been exhausted.
			if lease.Job.AttemptCount < lease.Job.MaxAttempts {
				return nil
			}
			return worker.failLease(ctx, lease, ErrorSourcifyUnavailable)
		}
		if !result.Successful {
			return worker.completeOutcomeV2(ctx, repository, lease, "verification_failure", map[string]any{
				"kind": "verification_failure",
			})
		}
		return worker.completeOutcomeV2(ctx, repository, lease, "sourcify_success", map[string]any{
			"kind": "sourcify_success", "verification_id": result.VerificationID,
		})
	}
	provenance, err := worker.resolveCompilerV2(ctx, lease)
	if err != nil {
		if errors.Is(err, ErrCompilerVersionUnavailable) {
			return worker.failLease(ctx, lease, ErrorCompilerUnavailable)
		}
		if fatalCompilerError(err) || errors.Is(err, ErrLeaseLost) || transientCompilerError(err) || errors.Is(err, context.Canceled) {
			return err
		}
		if download, ok := errors.AsType[CompilerDownloadError](err); ok {
			return worker.failLease(ctx, lease, download.Code)
		}
		return worker.failLease(ctx, lease, ErrorCompilerUnavailable)
	}
	if provenance.CatalogGeneration > 0 &&
		request.CompilerPlatform != "" && provenance.Platform != request.CompilerPlatform {
		return worker.failLease(ctx, lease, ErrorCompilerProvenanceMismatch)
	}
	if err := worker.repository.BindCompiler(ctx, lease, provenance); err != nil {
		if errors.Is(err, ErrLeaseLost) {
			return err
		}
		return worker.failLease(ctx, lease, ErrorCompilerProvenanceMismatch)
	}
	if request.Language == LanguageGeas {
		return worker.processGeasV2(ctx, repository, lease, provenance)
	}
	var compiledVariants []compiledVariant
	var sawCompilationFailure bool
	for _, input := range request.StandardJSONVariants {
		modified, err := PerturbVerifierSources(input, worker.options.MaxOutputBytes)
		if err != nil {
			return worker.failLease(ctx, lease, ErrorCompilerOutput)
		}
		first, second, err := worker.compilePairV2WithRetry(
			ctx, lease, request, provenance, input, modified,
		)
		if err != nil {
			if fatalCompilerError(err) || errors.Is(err, ErrLeaseLost) || transientCompilerError(err) || errors.Is(err, context.Canceled) {
				return err
			}
			// Compiler-process, cache, sandbox, timeout, cancellation, and
			// transport failures are infrastructure failures. Source-level
			// compilation diagnostics arrive as a valid compiler JSON document
			// and are classified by ExtractCandidatesV2 below.
			if download, ok := errors.AsType[CompilerDownloadError](err); ok {
				return worker.failLease(ctx, lease, download.Code)
			}
			return worker.failLease(ctx, lease, ErrorCompilerUnavailable)
		}
		candidates, err := extractCandidatesV2WithInput(
			first, second, request.Language, request.CompilerVersion,
			input,
			request.Kind == JobAddress && request.Target != nil && request.Target.GenesisPredeploy,
		)
		if err != nil {
			if _, ok := errors.AsType[CompilationFailure](err); ok {
				sawCompilationFailure = true
				continue
			}
			return worker.failLease(ctx, lease, ErrorCompilerOutput)
		}
		compiledVariants = append(compiledVariants, compiledVariant{input: input, candidates: candidates})
	}
	if len(compiledVariants) == 0 {
		if sawCompilationFailure {
			return worker.completeOutcomeV2(ctx, repository, lease, "compilation_failure", map[string]any{
				"kind": "compilation_failure",
			})
		}
		return worker.failLease(ctx, lease, ErrorCompilerOutput)
	}
	results := make([]any, 0, len(request.Bytecodes))
	var authenticatedCompilation *AuthenticatedCompilation
	for _, bytecodes := range request.Bytecodes {
		selected, found, err := selectCompiledVariant(
			compiledVariants, bytecodes, request.ContractNameHint, request.Kind == JobAddress,
		)
		if err != nil {
			return worker.failLease(ctx, lease, ErrorMatchFailed)
		}
		if !found {
			results = append(results, map[string]any{"kind": "verification_failure"})
			continue
		}
		if request.Kind == JobAddress && request.Language == LanguageSolidity {
			authenticatedCompilation = &AuthenticatedCompilation{
				StandardJSON: selected.compilation.input,
				Candidates:   selected.compilation.candidates,
			}
		}
		results = append(results, verificationSuccessOutcome(selected))
	}
	if request.Kind == JobSolidityBatchMultipart || request.Kind == JobSolidityBatchStandardJSON {
		return worker.completeOutcomeV2(ctx, repository, lease, "batch_results", map[string]any{
			"kind": "batch_results", "results": results,
		})
	}
	if len(results) == 0 {
		return worker.completeOutcomeV2(ctx, repository, lease, "verification_failure", map[string]any{
			"kind": "verification_failure",
		})
	}
	if failure, ok := results[0].(map[string]any); ok && failure["kind"] == "verification_failure" {
		return worker.completeOutcomeV2(ctx, repository, lease, "verification_failure", failure)
	}
	if authenticatedCompilation != nil {
		return worker.completeOutcomeV2(
			ctx, repository, lease, "verification_success", results[0], *authenticatedCompilation,
		)
	}
	return worker.completeOutcomeV2(ctx, repository, lease, "verification_success", results[0])
}

// A candidate set remains paired with the exact input that produced it, even
// when earlier variants fail compilation or do not match the target bytecode.
type compiledVariant struct {
	input      json.RawMessage
	candidates []CandidateArtifact
}

type verifiedVariant struct {
	compilation compiledVariant
	candidate   CandidateVerification
}

func selectCompiledVariant(
	variants []compiledVariant,
	bytecodes BytecodePair,
	contractNameHint string,
	requireRuntime bool,
) (verifiedVariant, bool, error) {
	for _, variant := range variants {
		matches, err := VerifyCandidateArtifacts(variant.candidates, bytecodes, contractNameHint, requireRuntime)
		if err != nil {
			return verifiedVariant{}, false, err
		}
		if len(matches) != 0 {
			return verifiedVariant{compilation: variant, candidate: matches[0]}, true, nil
		}
	}
	return verifiedVariant{}, false, nil
}

type geasEntrypointCompiler interface {
	CompileGeasEntrypointPinned(
		context.Context,
		string,
		CompilerProvenance,
		map[string]string,
		string,
	) (geascompiler.Response, error)
}

func (worker *Worker) processGeasV2(
	ctx context.Context,
	repository WorkerRepository,
	lease VerificationLease,
	provenance CompilerProvenance,
) error {
	request := lease.Job.RequestV2
	compiler, ok := worker.compiler.(geasEntrypointCompiler)
	if !ok || request == nil || request.Geas == nil || len(request.Bytecodes) != 1 {
		return worker.failLease(ctx, lease, ErrorCompilerUnavailable)
	}
	compile := func(entrypoint string) (geascompiler.Response, error) {
		return runWithLeaseHeartbeat(
			ctx, worker, lease,
			func(operationContext context.Context) (geascompiler.Response, error) {
				return compiler.CompileGeasEntrypointPinned(
					operationContext, request.CompilerVersion, provenance,
					request.Geas.Sources, entrypoint,
				)
			},
		)
	}
	runtime, err := compile(request.Geas.RuntimeEntrypoint)
	if err != nil {
		return worker.handleGeasCompilerError(ctx, lease, err)
	}
	if !runtime.Successful {
		return worker.completeOutcomeV2(ctx, repository, lease, "compilation_failure", map[string]any{
			"kind": "compilation_failure",
		})
	}
	compiledRuntime, runtimeErr := optionalBytecode(runtime.Bytecode)
	targetRuntime, targetRuntimeErr := optionalBytecode(request.Bytecodes[0].Runtime)
	if runtimeErr != nil || targetRuntimeErr != nil || !bytes.Equal(compiledRuntime, targetRuntime) {
		return worker.completeOutcomeV2(ctx, repository, lease, "verification_failure", map[string]any{
			"kind": "verification_failure",
		})
	}
	usedSources := make(map[string]struct{}, len(runtime.Sources))
	for _, name := range runtime.Sources {
		usedSources[name] = struct{}{}
	}
	fullMatch := &VerificationMatchDetails{
		MatchType: VerificationMatchFull, Transformations: make([]Transformation, 0),
	}
	var creationMatch *VerificationMatchDetails
	if request.Geas.CreationEntrypoint != "" {
		creation, compileErr := compile(request.Geas.CreationEntrypoint)
		if compileErr != nil {
			return worker.handleGeasCompilerError(ctx, lease, compileErr)
		}
		if !creation.Successful {
			return worker.completeOutcomeV2(ctx, repository, lease, "compilation_failure", map[string]any{
				"kind": "compilation_failure",
			})
		}
		compiledCreation, compiledErr := optionalBytecode(creation.Bytecode)
		targetCreation, targetErr := optionalBytecode(request.Bytecodes[0].Creation)
		if compiledErr != nil || targetErr != nil || len(targetCreation) == 0 ||
			!bytes.Equal(compiledCreation, targetCreation) {
			return worker.completeOutcomeV2(ctx, repository, lease, "verification_failure", map[string]any{
				"kind": "verification_failure",
			})
		}
		for _, name := range creation.Sources {
			usedSources[name] = struct{}{}
		}
		creationMatch = fullMatch
	}
	sources := make(map[string]any, len(usedSources))
	for name := range usedSources {
		content, exists := request.Geas.Sources[name]
		if !exists {
			return worker.failLease(ctx, lease, ErrorCompilerOutput)
		}
		sources[name] = map[string]string{"content": content}
	}
	settings := map[string]any{
		"runtime_entrypoint": request.Geas.RuntimeEntrypoint,
		"stack_check":        true,
	}
	if request.Geas.CreationEntrypoint != "" {
		settings["creation_entrypoint"] = request.Geas.CreationEntrypoint
	}
	outcome := map[string]any{
		"kind":                    "verification_success",
		"file_name":               request.Geas.RuntimeEntrypoint,
		"contract_name":           request.ContractNameHint,
		"language":                LanguageGeas,
		"compiler_version":        GeasCompilerVersion,
		"settings":                settings,
		"sources":                 sources,
		"abi":                     []any{},
		"compilation_artifacts":   map[string]any{},
		"creation_code_artifacts": map[string]any{},
		"runtime_code_artifacts":  map[string]any{},
		"runtime_match":           fullMatch,
		"libraries":               map[string]string{},
		"is_blueprint":            false,
	}
	if creationMatch != nil {
		outcome["creation_match"] = creationMatch
	}
	return worker.completeOutcomeV2(ctx, repository, lease, "verification_success", outcome)
}

func (worker *Worker) handleGeasCompilerError(
	ctx context.Context,
	lease VerificationLease,
	err error,
) error {
	if fatalCompilerError(err) || errors.Is(err, ErrLeaseLost) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return err
	}
	if errors.Is(err, ErrCompilerNondeterministic) {
		return worker.failLease(ctx, lease, ErrorCompilerOutput)
	}
	if errors.Is(err, ErrCompilerProvenanceConflict) {
		return worker.failLease(ctx, lease, ErrorCompilerProvenanceMismatch)
	}
	return worker.failLease(ctx, lease, ErrorCompilerUnavailable)
}

func (worker *Worker) compilePairV2(
	ctx context.Context,
	request *SubmissionV2,
	provenance CompilerProvenance,
	firstInput, secondInput []byte,
) ([]byte, []byte, error) {
	if paired, ok := worker.compiler.(PinnedPairCompiler); ok {
		return paired.CompilePairPinned(
			ctx, request.Language, request.CompilerVersion, provenance, firstInput, secondInput,
		)
	}
	compile := func(input []byte) ([]byte, error) {
		if pinned, ok := worker.compiler.(PinnedCompiler); ok {
			return pinned.CompilePinned(ctx, request.Language, request.CompilerVersion, provenance, input)
		}
		return worker.compiler.Compile(ctx, request.Language, request.CompilerVersion, input)
	}
	first, err := compile(firstInput)
	if err != nil {
		return nil, nil, err
	}
	second, err := compile(secondInput)
	if err != nil {
		return nil, nil, err
	}
	return first, second, nil
}

func (worker *Worker) resolveCompilerV2(
	ctx context.Context,
	lease VerificationLease,
) (CompilerProvenance, error) {
	if lease.Job.Compiler != nil {
		return *lease.Job.Compiler, nil
	}
	request := lease.Job.RequestV2
	delay := time.Second
	downloadFailures := 0
	for {
		provenance, err := runWithLeaseHeartbeat(
			ctx, worker, lease,
			func(operationContext context.Context) (CompilerProvenance, error) {
				if pinned, ok := worker.compiler.(PinnedCompiler); ok {
					return pinned.Resolve(
						operationContext, request.Language, request.CompilerVersion,
					)
				}
				return worker.compiler.Provenance(request.Language, request.CompilerVersion)
			},
		)
		if err == nil && request.BytecodeDB != nil && hex.EncodeToString(bytecodeDBSupportDigest(provenance)) != request.BytecodeDB.Support {
			return CompilerProvenance{}, ErrCompilerProvenanceConflict
		}
		var download CompilerDownloadError
		wait := delay
		if errors.As(err, &download) && download.retryable() {
			downloadFailures++
			if downloadFailures >= 3 {
				return provenance, err
			}
			wait = max(wait, download.RetryAfter)
		} else if !transientCompilerError(err) {
			return provenance, err
		}
		if err := worker.waitForCompilerRetry(ctx, lease, wait); err != nil {
			return CompilerProvenance{}, err
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (worker *Worker) compilePairV2WithRetry(
	ctx context.Context,
	lease VerificationLease,
	request *SubmissionV2,
	provenance CompilerProvenance,
	firstInput, secondInput []byte,
) ([]byte, []byte, error) {
	delay := time.Second
	downloadFailures := 0
	for {
		type pair struct {
			first  []byte
			second []byte
		}
		outputs, err := runWithLeaseHeartbeat(
			ctx, worker, lease,
			func(operationContext context.Context) (pair, error) {
				first, second, compileErr := worker.compilePairV2(
					operationContext, request, provenance, firstInput, secondInput,
				)
				return pair{first: first, second: second}, compileErr
			},
		)
		var download CompilerDownloadError
		wait := delay
		if errors.As(err, &download) && download.retryable() {
			downloadFailures++
			if downloadFailures >= 3 {
				return outputs.first, outputs.second, err
			}
			wait = max(wait, download.RetryAfter)
		} else if !transientCompilerError(err) {
			return outputs.first, outputs.second, err
		}
		if err := worker.waitForCompilerRetry(ctx, lease, wait); err != nil {
			return nil, nil, err
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func transientCompilerError(err error) bool {
	return errors.Is(err, ErrCompilerCatalogStale) ||
		errors.Is(err, ErrCompilerCatalogUnavailable)
}

func (worker *Worker) waitForCompilerRetry(
	ctx context.Context,
	lease VerificationLease,
	delay time.Duration,
) error {
	_, err := runWithLeaseHeartbeat(
		ctx, worker, lease,
		func(operationContext context.Context) (struct{}, error) {
			return struct{}{}, polling.Delay(operationContext, delay)
		},
	)
	return err
}

func runWithLeaseHeartbeat[T any](
	ctx context.Context,
	worker *Worker,
	lease VerificationLease,
	operation func(context.Context) (T, error),
) (T, error) {
	var zero T
	operationContext, cancel := context.WithCancel(ctx)
	renewed := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(worker.options.LeaseDuration / 3)
		defer ticker.Stop()
		for {
			select {
			case <-operationContext.Done():
				renewed <- nil
				return
			case <-ticker.C:
				if err := worker.repository.Renew(
					ctx, lease, worker.options.LeaseDuration,
				); err != nil {
					cancel()
					renewed <- err
					return
				}
			}
		}
	}()
	value, err := operation(operationContext)
	cancel()
	if renewalErr := <-renewed; renewalErr != nil {
		return zero, errors.Join(renewalErr, err)
	}
	return value, err
}

func verificationSuccessOutcome(selected verifiedVariant) map[string]any {
	result := selected.candidate
	var sources map[string]any
	var settings map[string]any
	var document struct {
		Sources    map[string]any `json:"sources"`
		Interfaces map[string]any `json:"interfaces"`
		Settings   map[string]any `json:"settings"`
	}
	_ = json.Unmarshal(selected.compilation.input, &document)
	sources, settings = document.Sources, document.Settings
	if result.Candidate.Language == LanguageVyper {
		maps.Copy(sources, document.Interfaces)
	}
	libraries := make(map[string]string)
	constructor := ""
	if result.Creation != nil {
		maps.Copy(libraries, result.Creation.Values.Libraries)
		constructor = result.Creation.Values.ConstructorArguments
	}
	if result.Runtime != nil {
		maps.Copy(libraries, result.Runtime.Values.Libraries)
	}
	outcome := map[string]any{
		"kind":             "verification_success",
		"file_name":        result.Candidate.FileName,
		"contract_name":    result.Candidate.ContractName,
		"language":         result.Candidate.Language,
		"compiler_version": result.Candidate.CompilerVersion,
		"settings":         settings, "sources": sources,
		"abi":                     json.RawMessage(result.Candidate.ABI),
		"compilation_artifacts":   json.RawMessage(result.Candidate.CompilationArtifacts),
		"creation_code_artifacts": json.RawMessage(result.Candidate.CreationCodeArtifacts),
		"runtime_code_artifacts":  json.RawMessage(result.Candidate.RuntimeCodeArtifacts),
		"runtime_match":           result.Runtime,
		"libraries":               libraries, "is_blueprint": result.Blueprint,
	}
	if result.Creation != nil {
		outcome["creation_match"] = result.Creation
	}
	if constructor != "" {
		outcome["constructor_arguments"] = constructor
	}
	return outcome
}

func (worker *Worker) completeOutcomeV2(
	ctx context.Context,
	repository WorkerRepository,
	lease VerificationLease,
	kind string,
	value any,
	compilations ...AuthenticatedCompilation,
) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := repository.CompleteV2(ctx, lease, kind, encoded, compilations...); err != nil {
		if errors.Is(err, ErrTargetNotCanonical) {
			worker.observe(lease, JobEventTransitioned, "stale_target", kind, ErrorTargetNotCanonical)
			return nil
		}
		return err
	}
	worker.observe(lease, JobEventTransitioned, "succeeded", kind, "")
	return nil
}

func (worker *Worker) failLease(ctx context.Context, lease VerificationLease, code ErrorCode) error {
	if err := worker.repository.Fail(ctx, lease, code); err != nil {
		return fmt.Errorf("fail verification job: %w", err)
	}
	result := "failed"
	switch code {
	case ErrorCompilerTooLarge, ErrorCompilerArtifactTooLarge:
		result = "resource_exhausted"
	case ErrorCompilerUnavailable, ErrorCompilerDownloadUnavailable, ErrorCompilerDownloadTimeout, ErrorCompilerDownloadRateLimited:
		result = "unavailable"
	case ErrorTargetNotCanonical:
		result = "stale_target"
	}
	worker.observe(lease, JobEventTransitioned, result, "", code)
	return nil
}

func (worker *Worker) observe(
	lease VerificationLease,
	event JobEvent,
	result, outcome string,
	code ErrorCode,
) {
	if worker.options.Observer != nil {
		worker.options.Observer.RecordVerificationJob(JobTransition{
			Event: event, Component: worker.Name(), WorkerID: worker.options.WorkerID,
			Job: lease.Job, Result: result, Outcome: outcome, ErrorCode: code,
			Duration: time.Since(lease.startedAt),
		})
	}
}

func fatalCompilerError(err error) bool {
	return errors.Is(err, ErrCompilerCleanup) || errors.Is(err, ErrCompilerRuntime)
}

func recoverableVerificationLeaseLoss(err error) bool {
	if !errors.Is(err, ErrLeaseLost) {
		return false
	}
	var onlyOwnershipOrCancellation func(error) bool
	onlyOwnershipOrCancellation = func(value error) bool {
		if value == ErrLeaseLost || value == context.Canceled {
			return true
		}
		if joined, ok := value.(interface{ Unwrap() []error }); ok {
			for _, child := range joined.Unwrap() {
				if !onlyOwnershipOrCancellation(child) {
					return false
				}
			}
			return true
		}
		if wrapped := errors.Unwrap(value); wrapped != nil {
			return onlyOwnershipOrCancellation(wrapped)
		}
		return false
	}
	return onlyOwnershipOrCancellation(err)
}
