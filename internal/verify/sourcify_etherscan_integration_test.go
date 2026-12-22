//go:build integration

package verify

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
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
	if _, err := db.Exec(t.Context(), `UPDATE verification_jobs SET lease_expires_at=now() WHERE status='running'`); err != nil {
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
