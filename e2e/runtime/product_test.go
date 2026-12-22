//go:build runtimee2e && producte2e

package runtimee2e

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestProductionProduct(t *testing.T) { runProduct(t, "products") }
func TestProductionCharts(t *testing.T)  { runProduct(t, "charts") }
func TestProductionRoutes(t *testing.T)  { runProduct(t, "routes") }

func runProduct(t *testing.T, suite string) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	root := repositoryRoot(t)
	runVerificationTopologies(t, ctx, func(t *testing.T, mode string) map[string]any {
		cert, key, _ := writeRuntimeTLSKeyPair(t)
		cmd := exec.CommandContext(ctx, "node", "product/run.mjs", cert, key, suite)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = stdin.Close()
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		lines := bufio.NewScanner(out)
		if !lines.Scan() {
			t.Fatalf("local HTTPS fixture failed: %v", cmd.Wait())
		}
		port, err := strconv.ParseUint(lines.Text(), 10, 16)
		if err != nil || port == 0 {
			t.Fatal("invalid fixture port")
		}
		origin := "https://host.docker.internal:" + lines.Text()
		h := startVerificationTopology(t, ctx, root, mode, suite, "", func(h *harness) {
			const midnight = 1789948800
			h.baseTimestamp = midnight + 1
			h.project.Env = runtimeEnvironment(root, midnight, false)
			h.project.Env["ANVIL_ARGS"] += " --slots-in-an-epoch 1"
			if suite == "charts" {
				return
			}
			// Keep fixture trust local to the consumers. In the monolith the
			// verifier, metadata worker and API share one service.
			pem, err := os.ReadFile(cert)
			if err != nil {
				t.Fatal(err)
			}
			rootFile := filepath.Join(h.artifacts, "products.pem")
			if err := os.WriteFile(rootFile, pem, 0644); err != nil {
				t.Fatal(err)
			}
			services := map[string]any{}
			overlay := map[string]any{"services": services}
			verifier := map[string]string{
				"ETHERVIEW_VERIFICATION_SOLIDITY_CATALOG_URL":     origin + "/list.json",
				"ETHERVIEW_VERIFICATION_ALLOWED_DOWNLOAD_ORIGINS": origin,
			}
			consumers := map[string]map[string]string{h.verificationService(): verifier}
			if suite == "products" {
				h.project.Env["ETHERVIEW_RUNTIME_SOURCIFY"] = "true"
				verifier["ETHERVIEW_SOURCIFY_BASE_URL"] = origin
				verifier["ETHERVIEW_SOURCIFY_UNSAFE_ALLOW_PRIVATE_NETWORKS"] = "true"
				verifier["ETHERVIEW_SOURCIFY_POLL_INTERVAL"] = "250ms"
				if mode == "distributed" {
					consumers[h.apiService] = map[string]string{}
					consumers["metadata"] = map[string]string{}
				}
				// Only this isolated bridge resolves picture.example. Exercise
				// production media address checks without a private-IP exception.
				subnet := map[string]string{"monolith": "11.255.251.0/24", "distributed": "11.255.252.0/24"}[mode]
				overlay["networks"] = map[string]any{"picture": map[string]any{
					"internal": true, "ipam": map[string]any{"config": []map[string]string{{"subnet": subnet}}},
				}}
				services["picture"] = map[string]any{
					"image": "node:26.15.0-slim", "read_only": true,
					"command": []string{"node", "/fixture/picture.mjs"},
					"volumes": []string{
						filepath.Join(root, "e2e/runtime/product/picture.mjs") + ":/fixture/picture.mjs:ro",
						cert + ":/fixture/cert.pem:ro", key + ":/fixture/key.pem:ro",
					},
					"networks": map[string]any{"picture": map[string]any{"aliases": []string{"picture.example"}}},
				}
			}
			for service, env := range consumers {
				env["SSL_CERT_FILE"] = "/fixture/root.pem"
				component := map[string]any{"environment": env, "volumes": []string{rootFile + ":/fixture/root.pem:ro"}}
				if suite == "products" && (service == h.apiService || service == "metadata") {
					component["networks"] = map[string]any{"default": nil, "picture": nil}
				}
				services[service] = component
			}
			data, err := json.Marshal(overlay)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(h.artifacts, "product.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			h.project.Files = append(h.project.Files, path)
		})
		token := createVerificationAPIKey(t, ctx, h)
		h.secrets = append(h.secrets, token)
		if err := json.NewEncoder(stdin).Encode(map[string]string{"api": h.baseURL, "node": h.rpcProxy.upstream, "key": token, "origin": "https://picture.example"}); err != nil {
			t.Fatal(err)
		}
		if suite != "products" && suite != "routes" {
			if err := stdin.Close(); err != nil {
				t.Fatal(err)
			}
		}
		var evidence map[string]any
		for lines.Scan() {
			summary := lines.Text()
			if suite == "routes" && (summary == "hold storage" || summary == "release storage") {
				if summary == "hold storage" {
					gate := make(chan struct{})
					h.rpcProxy.holdStorage.Store(&gate)
				} else {
					gate := h.rpcProxy.holdStorage.Swap(nil)
					close(*gate)
				}
				if _, err := stdin.Write([]byte("ready\n")); err != nil {
					t.Fatal(err)
				}
				if summary == "release storage" {
					if err := stdin.Close(); err != nil {
						t.Fatal(err)
					}
				}
				continue
			}
			if data, ok := strings.CutPrefix(summary, "evidence "); ok {
				if evidence != nil || json.Unmarshal([]byte(data), &evidence) != nil {
					t.Fatal("invalid product evidence")
				}
				continue
			}
			if number, ok := strings.CutPrefix(summary, "repair "); ok {
				h.repairProductABI(ctx, mode, number)
				if _, err := stdin.Write([]byte("published\n")); err != nil {
					t.Fatal(err)
				}
				if err := stdin.Close(); err != nil {
					t.Fatal(err)
				}
			}
			t.Log(summary)
		}
		if err := lines.Err(); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		if suite == "products" {
			var unknown, ticketed, total int
			err := h.db.QueryRow(ctx, `SELECT count(*) FILTER(WHERE j.error_code='sourcify_outcome_unknown' AND d.verification_id IS NULL),
                count(*) FILTER(WHERE j.status='succeeded' AND d.verification_id='00000000-0000-4000-8000-000000000002' AND d.verification_id=j.outcome->>'verification_id'),
                count(*) FROM sourcify_dispatches d JOIN verification_jobs j ON j.id=d.job_id`).Scan(&unknown, &ticketed, &total)
			if err != nil || unknown != 1 || ticketed != 1 || total != 2 {
				t.Fatalf("dispatch ledger unknown=%d acknowledged=%d total=%d err=%v", unknown, ticketed, total, err)
			}
		}
		transactions, _ := evidence["transactions"].([]any)
		jobs, _ := evidence["jobs"].([]any)
		if evidence["suite"] != suite || len(transactions) == 0 || suite != "charts" && len(jobs) == 0 {
			t.Fatal("missing product transactions or verification operations")
		}
		return evidence
	})
}

func (h *harness) repairProductABI(ctx context.Context, mode, number string) {
	h.t.Helper()
	generation := func() string {
		var id string
		err := h.db.QueryRow(ctx, `SELECT COALESCE((
			SELECT durable_job_id::text || '.' || job_generation::text
			FROM published_block_stage_results
			WHERE chain_id=1 AND block_number=$1::numeric AND stage='abi' AND state='complete'
		), '')`, number).Scan(&id)
		if err != nil {
			h.t.Fatal(err)
		}
		return id
	}
	first := generation()
	if first == "" {
		h.t.Fatal("missing initial ABI publication")
	}
	service := "etherview"
	if mode == "distributed" {
		service = "maintenance"
	}
	h.compose(ctx, "exec", "-T", service, "/etherview", "reindex", "--config=/etc/etherview/config.yaml", "--stage", "abi", "--from", number, "--to", number, "--allow-finalized", "--reason", "reconcile verified deployment")
	waitFor(h.t, ctx, "new ABI publication", func() (bool, string, error) {
		next := generation()
		return next != "" && next != first, next, nil
	})
}
