//go:build integration

package verify

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func TestSourcifyKeylessPostgresWorkerRestart(t *testing.T) {
	db := bytecodeDBPostgres(t)
	repository, err := NewPostgresRepository(db, RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(repository, 5<<20)
	if err != nil {
		t.Fatal(err)
	}
	request := SubmissionV2{Kind: JobSourcifyFromEtherscan, SourcifyRequest: json.RawMessage(sourcifyEtherscanTestRequest)}
	job, created, err := service.SubmitV2(t.Context(), request)
	if err != nil || !created {
		t.Fatalf("enqueue: created=%t err=%v", created, err)
	}
	again, created, err := service.SubmitV2(t.Context(), request)
	if err != nil || created || again.ID != job.ID {
		t.Fatalf("deduplication: created=%t err=%v", created, err)
	}
	// The durable boundary also rejects retired envelopes from old clients.
	for _, field := range []string{`"credential":{"version":1}`, `"etherscan_api_key":"retired"`} {
		request.SourcifyRequest = json.RawMessage(sourcifyEtherscanTestRequest[:len(sourcifyEtherscanTestRequest)-1] + "," + field + "}")
		if _, _, err = repository.SubmitV2(t.Context(), request); err == nil {
			t.Fatal("accepted credential-bearing task")
		}
	}
	const verificationID = "123e4567-e89b-42d3-a456-426614174000"
	var imports, polls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body == nil || len(body) != 0 || r.URL.RawQuery != "" || r.Header.Get("X-API-Key") != "" || r.URL.Path != "/v2/verify/etherscan/1/0x1111111111111111111111111111111111111111" {
				t.Error("unexpected upstream request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			imports.Add(1)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"verificationId":"` + verificationID + `"}`))
			return
		}
		if polls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"isJobCompleted":true,"verificationId":"` + verificationID + `","contract":{"match":"exact_match","creationMatch":"exact_match","runtimeMatch":"exact_match","chainId":"1","address":"0x1111111111111111111111111111111111111111"}}`))
	}))
	defer server.Close()
	// Resume the durable job in a separate worker.
	restarted, err := NewPostgresRepository(db, RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	client, err := newSourcifyClient(SourcifyOptions{BaseURL: server.URL, Attempts: 1}, server.Client(), nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	compiler := &verifyTestCompiler{provenance: testSolcJSProvenance()}
	worker, err := NewWorker(restarted, compiler, WorkerOptions{WorkerID: "sourcify-restart", Sourcify: client})
	if err != nil {
		t.Fatal(err)
	}
	found, err := worker.ProcessOne(t.Context())
	if err != nil || !found {
		t.Fatalf("process: found=%t err=%v", found, err)
	}
	if _, err := db.Exec(t.Context(), `UPDATE verification_jobs SET lease_expires_at=now(),attempt_count=max_attempts WHERE status='running'`); err != nil {
		t.Fatal(err)
	}
	resumed, err := NewWorker(repository, compiler, WorkerOptions{WorkerID: "resume-ticket", Sourcify: client})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := resumed.ProcessOne(t.Context()); err != nil || !found {
		t.Fatalf("resume ticket: %v %v", found, err)
	}
	completed, found, err := restarted.Job(t.Context(), job.ID)
	if err != nil || !found || completed.Status != JobSucceeded || !bytes.Contains(completed.Outcome, []byte("sourcify_success")) || imports.Load() != 1 || compiler.compileCalls != 0 {
		t.Fatalf("external workflow did not complete: found=%t status=%s err=%v", found, completed.Status, err)
	}
	var localResults int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM verified_contracts`).Scan(&localResults); err != nil {
		t.Fatal(err)
	}
	if localResults != 0 {
		t.Fatal("Sourcify result was published as a local verification")
	}

}

func TestSourcifyAcceptedWithoutResponseIsNeverPostedTwice(t *testing.T) {
	db := bytecodeDBPostgres(t)
	repo, err := NewPostgresRepository(db, RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	request := SubmissionV2{Kind: JobSourcifyFromEtherscan, SourcifyRequest: json.RawMessage(sourcifyEtherscanTestRequest)}
	job, created, err := repo.SubmitV2(t.Context(), request)
	if err != nil || !created {
		t.Fatalf("submit: %v %v", created, err)
	}
	var posts atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	remote, err := newSourcifyClient(SourcifyOptions{BaseURL: server.URL, Attempts: 3}, server.Client(), nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := NewWorker(repo, &verifyTestCompiler{provenance: testSolcJSProvenance()}, WorkerOptions{WorkerID: "lost-reply", Sourcify: remote})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := worker.ProcessOne(t.Context()); !found || err != nil {
		t.Fatalf("process %v %v", found, err)
	}
	again, created, err := repo.SubmitV2(t.Context(), request)
	if err != nil || created || again.ID != job.ID || again.ErrorCode != ErrorSourcifyUnknown || posts.Load() != 1 {
		t.Fatalf("identity=%v created=%v result=%v posts=%d err=%v", again.ID == job.ID, created, again.ErrorCode, posts.Load(), err)
	}
}

func TestSourcifyLastClaimRecoveryAndRetention(t *testing.T) {
	for _, ticket := range []bool{false, true} {
		t.Run(map[bool]string{true: "acknowledged", false: "unknown"}[ticket], func(t *testing.T) {
			ctx, db := t.Context(), bytecodeDBPostgres(t)
			repo, err := NewPostgresRepository(db, RepositoryOptions{MaxAttempts: 1})
			if err != nil {
				t.Fatal(err)
			}
			raw := strings.Replace(sourcifyEtherscanTestRequest, "0x11", "0xAb", 1)
			input := SubmissionV2{Kind: JobSourcifyFromEtherscan, SourcifyRequest: json.RawMessage(raw)}
			job, created, err := repo.SubmitV2(ctx, input)
			if err != nil || !created {
				t.Fatal(created, err)
			}
			lease, ok, err := repo.Claim(ctx, "start", time.Minute)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			const upstream = "https://fixture.invalid"
			if _, err := repo.startDispatch(ctx, lease, upstream); err != nil {
				t.Fatal(err)
			}
			const id = "123e4567-e89b-42d3-a456-426614174011"
			if ticket {
				if err := repo.acknowledgeDispatch(ctx, job.ID, id); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec(ctx, `UPDATE verification_jobs SET lease_expires_at=now() WHERE id=$1`, job.ID); err != nil {
				t.Fatal(err)
			}
			disabled, err := NewWorker(repo, &verifyTestCompiler{provenance: testSolcJSProvenance()}, WorkerOptions{WorkerID: "disabled"})
			if err != nil {
				t.Fatal(err)
			}
			if claimed, err := disabled.ProcessOne(ctx); err != nil || claimed {
				t.Fatalf("disabled worker claimed=%v err=%v", claimed, err)
			}
			var state string
			if err := db.QueryRow(ctx, "SELECT status FROM verification_jobs WHERE id=$1", job.ID).Scan(&state); err != nil || state != "running" {
				t.Fatalf("disabled worker exhausted %s: %v", state, err)
			}
			lease, ok, err = repo.Claim(ctx, "recovery", time.Minute)
			if err != nil || ok != ticket {
				t.Fatal(ok, err)
			}
			if ticket {
				if got, err := repo.startDispatch(ctx, lease, upstream); err != nil || got.ticket != id {
					t.Fatal(got, err)
				}
				if err := repo.Fail(ctx, lease, ErrorSourcifyUnavailable); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(ctx, `UPDATE verification_jobs SET updated_at=now()-interval '8 days' WHERE id=$1`, job.ID); err != nil {
					t.Fatal(err)
				}
				if count, err := dbgen.New(db).VerifyCleanupInputs(ctx); err != nil || count != 1 {
					t.Fatal(count, err)
				}
			}
			input.SourcifyRequest = json.RawMessage(strings.ToLower(raw))
			again, created, err := repo.SubmitV2(ctx, input)
			if err != nil || created || again.ID != job.ID || again.Status != JobFailed || (!ticket && again.ErrorCode != ErrorSourcifyUnknown) {
				t.Fatalf("created=%v status=%s code=%s err=%v", created, again.Status, again.ErrorCode, err)
			}
		})
	}
}

func TestSourcifyMetadataDispatchIdentity(t *testing.T) {
	repo, err := NewPostgresRepository(bytecodeDBPostgres(t), RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	submit := func(address, name, metadata string, wantNew bool) VerificationJob {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"chain_id": "1", "address": address,
			"files": map[string]string{name: metadata, "A.sol": "contract A {}"},
		})
		if err != nil {
			t.Fatal(err)
		}
		job, created, err := repo.SubmitV2(t.Context(), SubmissionV2{Kind: JobSourcify, SourcifyRequest: raw})
		if err != nil || created != wantNew {
			t.Fatalf("created=%v want=%v err=%v", created, wantNew, err)
		}
		return job
	}
	const address = "0xAb11111111111111111111111111111111111111"
	const metadata = `{"compiler":{},"settings":{"runs":9007199254740992},"output":{}}`
	first := submit(address, "metadata.json", metadata, true)
	again := submit(strings.ToLower(address), "other.json", `{ "output": {}, "settings":{"runs":9007199254740992}, "compiler":{} }`, false)
	changed := submit(address, "metadata.json", strings.Replace(metadata, "992", "993", 1), true)
	if again.ID != first.ID || changed.ID == first.ID {
		t.Fatal("dispatch identity did not follow the exact metadata sent upstream")
	}
}

func TestSourcifyLateTicketAfterUnknownAndCleanup(t *testing.T) {
	ctx, db := t.Context(), bytecodeDBPostgres(t)
	repo, err := NewPostgresRepository(db, RepositoryOptions{MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	input := SubmissionV2{Kind: JobSourcifyFromEtherscan, SourcifyRequest: json.RawMessage(sourcifyEtherscanTestRequest)}
	job, created, err := repo.SubmitV2(ctx, input)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	lease, ok, err := repo.Claim(ctx, "original", time.Minute)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	const ticket = "123e4567-e89b-42d3-a456-426614174011"
	var polls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/"+ticket) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		polls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"isJobCompleted":true,"verificationId":"` + ticket + `","contract":{"match":"exact_match","creationMatch":"exact_match","runtimeMatch":"exact_match","chainId":"1","address":"0x1111111111111111111111111111111111111111"}}`))
	}))
	defer server.Close()
	if _, err = repo.startDispatch(ctx, lease, server.URL); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, "UPDATE verification_jobs SET lease_expires_at=now() WHERE id=$1", job.ID); err != nil {
		t.Fatal(err)
	}
	compiler := &verifyTestCompiler{provenance: testSolcJSProvenance()}
	disabled, err := NewWorker(repo, compiler, WorkerOptions{WorkerID: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	skip := func() {
		t.Helper()
		if claimed, err := disabled.ProcessOne(ctx); err != nil || claimed {
			t.Fatalf("disabled worker claimed=%t err=%v", claimed, err)
		}
	}
	skip()
	if _, ok, err := repo.Claim(ctx, "timeout", time.Minute); err != nil || ok {
		t.Fatalf("timeout claimed=%t err=%v", ok, err)
	}
	if again, _, err := repo.Job(ctx, job.ID); err != nil || again.ErrorCode != ErrorSourcifyUnknown {
		t.Fatal(again.Status, again.ErrorCode, err)
	}
	if _, err = db.Exec(ctx, "UPDATE verification_jobs SET updated_at=now()-interval '8 days' WHERE id=$1", job.ID); err != nil {
		t.Fatal(err)
	}
	if count, err := dbgen.New(db).VerifyCleanupInputs(ctx); err != nil || count != 1 {
		t.Errorf("removed %d bodies: %v", count, err)
	}
	if err := repo.acknowledgeDispatch(ctx, job.ID, ticket); err != nil {
		t.Fatal(err)
	}
	skip()
	restarted, err := NewPostgresRepository(db, RepositoryOptions{MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	remote, err := newSourcifyClient(SourcifyOptions{BaseURL: server.URL, Attempts: 1}, server.Client(), nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	availability := CompilerAvailability{Sourcify: true, Upstream: server.URL + "/other"}
	if _, claimed, err := restarted.ClaimRunnable(ctx, "different-service", time.Minute, availability); err != nil || claimed {
		t.Fatalf("different upstream claimed=%t err=%v", claimed, err)
	}
	worker, err := NewWorker(restarted, compiler, WorkerOptions{WorkerID: "resumed", Sourcify: remote})
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err := worker.ProcessOne(ctx); err != nil || !claimed {
		t.Fatalf("read-only recovery claimed=%t err=%v", claimed, err)
	}
	summary, found, err := restarted.JobSummary(ctx, job.ID)
	if err != nil || !found || summary.Status != JobSucceeded || summary.ChainID != "1" || summary.Address != "0x1111111111111111111111111111111111111111" || !bytes.Contains(summary.Outcome, []byte(ticket)) {
		t.Fatalf("lost target or ticket in public status: %+v %v", summary, err)
	}
	again, created, err := restarted.SubmitV2(ctx, input)
	if err != nil || created || again.ID != job.ID || again.Status != JobSucceeded || polls.Load() != 1 {
		t.Fatalf("created=%t same=%t state=%s polls=%d err=%v", created, again.ID == job.ID, again.Status, polls.Load(), err)
	}
}
