//go:build runtimee2e

package x402locale2e

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/billing/x402wire"
	"github.com/islishude/etherview/internal/testcompose"
	x402 "github.com/x402-foundation/x402/go/v2"
	"github.com/x402-foundation/x402/go/v2/mechanisms/evm"
	exactclient "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/client"
	exactfacilitator "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/facilitator"
	evmsigners "github.com/x402-foundation/x402/go/v2/signers/evm"
)

const (
	localPublicHost   = "localhost:18080"
	localPublicOrigin = "http://" + localPublicHost
	ownerKeyHex       = "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
	tokenAddress      = "0x5FbDB2315678afecb367f032d93F642f64180aa3"
	recipientAddress  = "0x3C44CdDdB6a900fa2b585dd299e03d12FA4293BC"
	permit2Address    = "0x000000000022D473030F116dDEE9F6B43aC78BA3"
	localTokenABI     = `[
      {"type":"function","name":"approve","stateMutability":"nonpayable","inputs":[{"name":"spender","type":"address"},{"name":"amount","type":"uint256"}],"outputs":[{"name":"","type":"bool"}]},
      {"type":"function","name":"allowance","stateMutability":"view","inputs":[{"name":"owner","type":"address"},{"name":"spender","type":"address"}],"outputs":[{"name":"","type":"uint256"}]},
      {"type":"function","name":"totalSupply","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"uint256"}]},
      {"type":"function","name":"balanceOf","stateMutability":"view","inputs":[{"name":"owner","type":"address"}],"outputs":[{"name":"","type":"uint256"}]}
    ]`
)

type modeResult struct {
	Credit    string
	Debit     string
	Available string
	Recipient string
}

func TestX402LocalPrepaidRuntime(t *testing.T) {
	root := repositoryRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	results := make(map[string]modeResult, 2)
	modes := []string{"monolith", "distributed"}
	if selected := os.Getenv("X402_LOCAL_E2E_MODE"); selected == "monolith" || selected == "distributed" {
		modes = []string{selected}
	}
	for _, mode := range modes {
		if !t.Run(mode, func(t *testing.T) {
			results[mode] = runMode(t, ctx, root, mode)
		}) {
			return
		}
	}
	if len(modes) == 2 && results["monolith"] != results["distributed"] {
		t.Fatalf("billing topology parity mismatch monolith=%+v distributed=%+v", results["monolith"], results["distributed"])
	}
}

func runMode(t *testing.T, ctx context.Context, root, mode string) modeResult {
	t.Helper()
	publicOrigin := localPublicOrigin
	apiService := "api"
	if mode == "monolith" {
		apiService = "etherview"
	}
	project := testcompose.NewQuiet(
		root,
		testcompose.UniqueProjectName("x402-local-"+mode),
		"e2e/x402local/compose.yaml",
	)
	// This standalone fixture resolves its mounts and builds beside its YAML.
	project.ProjectDirectory = filepath.Join(root, "e2e/x402local")
	project.Profiles = []string{mode}
	project.Env = localRuntimeEnvironment()
	t.Cleanup(func() {
		cleanup, cancelCleanup := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancelCleanup()
		if err := project.Down(cleanup); err != nil {
			t.Errorf("tear down x402 local %s: %v", mode, err)
		}
	})
	if _, err := project.Run(ctx, "build", "x402-fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := project.Run(ctx, "up", "-d", "--no-build", "--wait", "--wait-timeout", "180", "--remove-orphans"); err != nil {
		diagnostics, _ := project.Run(context.Background(), "logs", "--no-color", "migration", "etherview", "metadata", "maintenance", "api", "x402-facilitator")
		t.Fatalf("%v\n%s", err, diagnostics)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		diagnostics, _ := project.Run(context.Background(), "logs", "--no-color", "x402-facilitator")
		t.Logf("x402 local diagnostics:\n%s", diagnostics)
		journal, _ := project.Run(context.Background(), "exec", "-T", "postgres", "psql", "-U", "etherview", "-c", "SELECT state,response,settlement_evidence,scan_cursor FROM facilitator_settlements ORDER BY created_at; SELECT state,failure_code,authorization_id FROM billing_payments ORDER BY created_at")
		t.Logf("x402 recovery states:\n%s", journal)
	})

	apiBinding, err := project.Port(ctx, apiService, 8080)
	if err != nil {
		t.Fatal(err)
	}
	anvilBinding, err := project.Port(ctx, "anvil", 8545)
	if err != nil {
		t.Fatal(err)
	}
	facilitatorBinding, err := project.Port(ctx, "x402-facilitator", 8081)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := localRuntimeClient(t, apiBinding)
	ownerKey, err := crypto.HexToECDSA(ownerKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	owner := crypto.PubkeyToAddress(ownerKey.PublicKey)
	csrf := signIn(t, httpClient, publicOrigin, ownerKey, owner)
	firstKey := createUserAPIKey(t, httpClient, publicOrigin, csrf, "runtime-one")
	secondKey := createUserAPIKey(t, httpClient, publicOrigin, csrf, "runtime-two")

	rpcClient, err := ethclient.DialContext(ctx, "http://"+anvilBinding)
	if err != nil {
		t.Fatal(err)
	}
	defer rpcClient.Close()
	codec, err := x402wire.NewCodec(x402wire.DefaultMaxHeaderBytes)
	if err != nil {
		t.Fatal(err)
	}
	firstHeader := topupWithDelayedMining(t, httpClient, rpcClient, codec, publicOrigin, csrf, owner, "eip3009")
	replay := postTopupPayment(t, httpClient, publicOrigin, csrf, firstHeader.intentID, firstHeader.header)
	if replay.StatusCode != http.StatusConflict {
		t.Fatalf("EIP-3009 replay status=%d", replay.StatusCode)
	}
	_ = replay.Body.Close()

	approveExact(t, rpcClient, ownerKey, owner, big.NewInt(100))
	topupWithDelayedMining(t, httpClient, rpcClient, codec, publicOrigin, csrf, owner, "permit2")
	if allowance := tokenUint(t, rpcClient, "allowance", owner, common.HexToAddress(permit2Address)); allowance.Sign() != 0 {
		t.Fatalf("Permit2 exact allowance remained %s after settlement", allowance)
	}

	account := billingAccount(t, httpClient, publicOrigin)
	if account.TotalCreditAtomic != "200" || account.TotalDebitAtomic != "0" || account.AvailableAtomic != "200" {
		t.Fatalf("credited account=%+v", account)
	}
	consumeBalance(t, httpClient, publicOrigin, firstKey, owner)
	consumeBalance(t, httpClient, publicOrigin, secondKey, owner)
	account = billingAccount(t, httpClient, publicOrigin)
	if account.TotalDebitAtomic != "4" || account.AvailableAtomic != "196" {
		t.Fatalf("shared-key account=%+v", account)
	}

	logicalFailure(t, httpClient, publicOrigin, firstKey)
	if after := billingAccount(t, httpClient, publicOrigin); after.TotalDebitAtomic != "4" {
		t.Fatalf("logical failure was charged: %+v", after)
	}

	var wait sync.WaitGroup
	errorsByCall := make(chan error, 16)
	for index := range 16 {
		key := firstKey
		if index%2 == 1 {
			key = secondKey
		}
		wait.Go(func() { errorsByCall <- consumeBalanceOnChain(httpClient, publicOrigin, key, owner, "31337", false) })
	}
	wait.Wait()
	close(errorsByCall)
	for callErr := range errorsByCall {
		if callErr != nil {
			t.Fatal(callErr)
		}
	}
	account = billingAccount(t, httpClient, publicOrigin)
	if account.TotalDebitAtomic != "36" || account.AvailableAtomic != "164" || account.ReservedAtomic != "0" {
		t.Fatalf("concurrent debit account=%+v", account)
	}

	// A second tier exercises the same writer accounting in both topologies.
	if err := consumeBalanceOnChain(httpClient, publicOrigin, firstKey, owner, "31337", true); err != nil {
		t.Fatal(err)
	}
	account = billingAccount(t, httpClient, publicOrigin)
	if account.TotalDebitAtomic != "76" || account.AvailableAtomic != "124" {
		t.Fatalf("weighted batch debit=%+v", account)
	}

	service := "etherview"
	if mode == "distributed" {
		service = "api"
	}
	operatorKey := createOperatorKey(t, ctx, project, service, "operator", "api:read", "100", "200")
	limited := createOperatorKey(t, ctx, project, service, "limited", "api:read", "1", "1")
	verify := createOperatorKey(t, ctx, project, service, "verify", "contract:verify", "1", "1")
	assertOperatorLimits(t, httpClient, publicOrigin, owner, limited, verify, operatorKey)
	consumeBalance(t, httpClient, publicOrigin, operatorKey, owner)
	assertERC20Holdings(t, ctx, httpClient, rpcClient, publicOrigin, operatorKey, owner)
	account = billingAccount(t, httpClient, publicOrigin)
	if account.TotalDebitAtomic != "76" {
		t.Fatalf("operator bypass changed user balance: %+v", account)
	}

	assertDeveloperReads(t, ctx, httpClient, rpcClient, publicOrigin, firstKey, owner)
	account = billingAccount(t, httpClient, publicOrigin)
	if account.TotalDebitAtomic != "197" || account.AvailableAtomic != "3" || account.ReservedAtomic != "0" {
		t.Fatalf("native developer query debits and release=%+v", account)
	}

	for _, race := range []bool{false, true} {
		for _, method := range []string{"eip3009", "permit2"} {
			if method == "permit2" {
				approveExact(t, rpcClient, ownerKey, owner, big.NewInt(100))
			}
			externalTopup(t, httpClient, rpcClient, codec, publicOrigin, csrf, ownerKey, owner, method, race, "http://"+facilitatorBinding)
		}
	}
	account = billingAccount(t, httpClient, publicOrigin)
	if account.TotalCreditAtomic != "600" {
		t.Fatalf("external payments were not credited exactly once: %+v", account)
	}
	recipient := tokenUint(t, rpcClient, "balanceOf", common.HexToAddress(recipientAddress))
	if recipient.String() != account.TotalCreditAtomic {
		t.Fatalf("chain/ledger mismatch recipient=%s credit=%s", recipient, account.TotalCreditAtomic)
	}
	assertFacilitatorReads(t, httpClient, "http://"+facilitatorBinding, codec, firstHeader)
	if _, err := project.Run(ctx, "exec", "-T", service, "/etherview", "admin", "user", "set-role", "--config=/etc/etherview/config.yaml", "--address="+owner.Hex(), "--role=admin"); err != nil {
		t.Fatal(err)
	}
	assertStatement(t, httpClient, publicOrigin, csrf, firstKey, owner, account)
	assertFacilitatorLockLossExit(t, ctx, project)
	return modeResult{
		Credit: account.TotalCreditAtomic, Debit: account.TotalDebitAtomic,
		Available: account.AvailableAtomic, Recipient: recipient.String(),
	}
}

// The preceding holdings read establishes genesis-through-tip coverage.
// Time, countdown, counts and beneficiary reads cost 2+2+1+5 units.
func assertDeveloperReads(t *testing.T, ctx context.Context, client *http.Client, rpcClient *ethclient.Client, origin, key string, owner common.Address) {
	t.Helper()
	read := func(path string, status int, result any) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/v1/developer/"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-API-Key", key)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close() //nolint:errcheck
		if response.StatusCode != status {
			t.Fatalf("developer %s returned %d, want %d", path, response.StatusCode, status)
		}
		if result != nil {
			if err := json.NewDecoder(io.LimitReader(response.Body, 128<<10)).Decode(result); err != nil {
				t.Fatal(err)
			}
		}
	}
	var genesis gen.BlockByTimeResponse
	read("blocks/by-time?timestamp=0&closest=after", http.StatusOK, &genesis)
	var future gen.BlockCountdownResponse
	read("stats/blocks/99999999/countdown", http.StatusOK, &future)
	read("stats/blocks/0/countdown", http.StatusUnprocessableEntity, nil)
	if genesis.Data.Number != "0" || future.Data.SampleCount < 2 || future.Data.EstimatedSeconds == "" {
		t.Fatalf("genesis=%s sample=%d seconds=%s", genesis.Data.Number, future.Data.SampleCount, future.Data.EstimatedSeconds)
	}
	block, err := rpcClient.BlockByHash(ctx, common.HexToHash(future.Data.Tip.Hash))
	if err != nil {
		t.Fatal(err)
	}
	var counts gen.BlockCountsResponse
	read("stats/blocks/"+future.Data.Tip.Number+"/counts", http.StatusOK, &counts)
	if counts.Data.Hash != block.Hash().Hex() || counts.Data.Transactions != strconv.Itoa(len(block.Transactions())) {
		t.Fatalf("counts=%+v want tip %s with %d transactions", counts, block.Hash(), len(block.Transactions()))
	}
	var blocks gen.BeneficiaryBlocksResponse
	read("addresses/"+block.Coinbase().Hex()+"/blocks?limit=1", http.StatusOK, &blocks)
	if len(blocks.Data) != 1 || blocks.Data[0].Hash != block.Hash().Hex() || blocks.Meta.Browsing == nil || blocks.Meta.Browsing.State != "complete" {
		t.Fatalf("beneficiary=%s blocks=%+v", block.Coinbase(), blocks)
	}
	checkBalances := func(path string, addresses ...common.Address) {
		t.Helper()
		var response gen.CurrentBalancesResponse
		read(path, http.StatusOK, &response)
		data := response.Data
		if data.BlockHash != block.Hash().Hex() || data.BlockNumber != block.Number().String() || data.Source != "native_balance" || len(data.Items) != len(addresses) {
			t.Fatalf("current balances=%+v", data)
		}
		for i, address := range addresses {
			want, err := rpcClient.BalanceAtHash(ctx, address, block.Hash())
			if err != nil {
				t.Fatal(err)
			}
			item := data.Items[i]
			if item.Address != address.Hex() || item.Status != "available" || item.Balance == nil || *item.Balance != want.String() {
				t.Fatalf("balance for %s=%+v want %s", address, item, want)
			}
		}
	}
	checkBalances("addresses/"+owner.Hex()+"/balance", owner)
	checkBalances("balances?addresses="+owner.Hex()+","+recipientAddress, owner, common.HexToAddress(recipientAddress))

	token := common.HexToAddress(tokenAddress)
	checkAmount := func(path, method string, args ...any) {
		t.Helper()
		var response gen.TokenAmountResponse
		read("tokens/"+token.Hex()+path, http.StatusOK, &response)
		input, err := tokenABI(t).Pack(method, args...)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := rpcClient.CallContractAtHash(ctx, ethereum.CallMsg{To: &token, Data: input}, block.Hash())
		if err != nil || len(raw) != 32 {
			t.Fatalf("Anvil %s result length=%d err=%v", method, len(raw), err)
		}
		data := response.Data
		want := new(big.Int).SetBytes(raw)
		if data.BlockHash != block.Hash().Hex() || data.BlockNumber != block.Number().String() || data.Source != "eth_call" ||
			data.TokenAddress != token.Hex() || data.Value != want.String() {
			t.Fatalf("%s=%+v want %s", method, data, want)
		}
	}
	checkAmount("/balances/"+owner.Hex(), "balanceOf", owner)
	checkAmount("/supply", "totalSupply")

	// Match the same deployment, inclusion and mint from three published views.
	var created gen.DeveloperCreationsResponse
	read("contracts/creations?addresses="+token.Hex(), http.StatusOK, &created)
	if len(created.Data.Items) != 1 || created.Data.Items[0].Status != "found" {
		t.Fatalf("token creation=%+v", created.Data)
	}
	deployment := created.Data.Items[0]
	receipt, err := rpcClient.TransactionReceipt(ctx, common.HexToHash(*deployment.TransactionHash))
	if err != nil || receipt.ContractAddress != token || receipt.BlockHash.Hex() != *deployment.BlockHash || *deployment.Creator != owner.Hex() || len(receipt.Logs) == 0 {
		t.Fatalf("token creation mismatch at %s err=%v", *deployment.BlockHash, err)
	}
	interval := "from_block=" + receipt.BlockNumber.String() + "&to_block=" + receipt.BlockNumber.String()
	var transactions gen.TransactionListResponse
	read("transactions?"+interval+"&from="+owner.Hex()+"&operator=and", http.StatusOK, &transactions)
	if len(transactions.Data) != 1 || transactions.Data[0].Hash != receipt.TxHash.Hex() || transactions.Data[0].Input != *deployment.CreationBytecode {
		t.Fatal("deployment transaction and creation evidence differ")
	}
	var logs gen.DeveloperLogsResponse
	mint := receipt.Logs[0]
	read("logs?"+interval+"&topic0="+mint.Topics[0].Hex()+"&topic2="+mint.Topics[2].Hex(), http.StatusOK, &logs)
	if len(logs.Data) != 1 || logs.Data[0].Address != token.Hex() || logs.Data[0].TransactionHash != receipt.TxHash.Hex() || logs.Data[0].Data != fmt.Sprintf("0x%x", mint.Data) {
		t.Fatal("global log evidence differs from mint receipt")
	}
	t.Logf("developer creation, filtered transaction and global mint log matched Anvil block %s", receipt.BlockNumber)

	t.Logf("developer ETH and ERC-20 balances and supply matched Anvil at %s", block.Hash())
	t.Logf("developer reads located genesis, estimated from %d blocks, matched Anvil beneficiary and %d transactions at %s and rejected past height", future.Data.SampleCount, len(block.Transactions()), block.Number())
}

func assertERC20Holdings(t *testing.T, ctx context.Context, client *http.Client, rpcClient *ethclient.Client, origin, key string, owner common.Address) {
	t.Helper()
	target := origin + "/api/v1/developer/addresses/" + owner.Hex() + "/erc20-holdings"
	token := common.HexToAddress(tokenAddress)
	data, err := tokenABI(t).Pack("balanceOf", owner)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-API-Key", key)
		response, err := client.Do(request)
		if err != nil {
			last = err.Error()
			time.Sleep(100 * time.Millisecond)
			continue
		}
		var page gen.DeveloperHoldingResponse
		decodeErr := json.NewDecoder(io.LimitReader(response.Body, 128<<10)).Decode(&page)
		_ = response.Body.Close()
		if decodeErr == nil && response.StatusCode == http.StatusOK && page.Meta.Browsing != nil && page.Meta.Browsing.State == "complete" {
			for _, item := range page.Data {
				if item.TokenAddress != token.Hex() {
					continue
				}
				hash := common.HexToHash(page.Meta.Browsing.Snapshot.BlockHash)
				raw, err := rpcClient.CallContractAtHash(ctx, ethereum.CallMsg{To: &token, Data: data}, hash)
				if err != nil || len(raw) != 32 || item.Balance == "0" || item.Balance != new(big.Int).SetBytes(raw).String() {
					t.Fatalf("balanceOf at %s=%x err=%v holding=%+v", hash, raw, err, item)
				}
				return
			}
		}
		last = fmt.Sprintf("status=%d err=%v data=%+v", response.StatusCode, decodeErr, page.Data)
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("ERC-20 holding did not become available: %s", last)
}

type topupPayment struct {
	requirement x402wire.Requirement
	intentID    string
	header      string
}

// topup exercises ordinary settlement on either Geth or Anvil.
func topup(
	t *testing.T,
	client *http.Client,
	rpcClient *ethclient.Client,
	codec *x402wire.Codec,
	origin, csrf string,
	owner common.Address,
	method string,
) topupPayment {
	t.Helper()
	payment := authorizeTopup(t, client, rpcClient, codec, origin, csrf, owner, method, "100")
	response := postTopupPayment(t, client, origin, csrf, payment.intentID, payment.header)
	checkTopupResponse(t, response, method)
	return payment
}

// topupWithDelayedMining requires the Anvil runtime fixture's mining controls.
func topupWithDelayedMining(
	t *testing.T,
	client *http.Client,
	rpcClient *ethclient.Client,
	codec *x402wire.Codec,
	origin, csrf string,
	owner common.Address,
	method string,
) topupPayment {
	t.Helper()
	payment := authorizeTopup(t, client, rpcClient, codec, origin, csrf, owner, method, "100")
	// Hold real blocks so the production API must expose broadcast evidence
	// before settlement returns. Both all and split topologies execute this path.
	if err := rpcClient.Client().CallContext(t.Context(), nil, "evm_setAutomine", false); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rpcClient.Client().CallContext(cleanup, nil, "evm_setAutomine", true)
	}()
	result := make(chan *http.Response, 1)
	go func() { result <- postTopupPayment(t, client, origin, csrf, payment.intentID, payment.header) }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var observation gen.BillingTopupIntentResponse
		doJSON(t, client, http.MethodGet, origin+"/api/v1/billing/topup-intents/"+payment.intentID, origin, "", nil, http.StatusOK, &observation)
		if observation.Data.SubmissionProgress != nil && *observation.Data.SubmissionProgress == gen.BillingTopupIntentSubmissionProgressConfirming {
			if observation.Data.State != gen.BillingTopupIntentStateSettling || observation.Data.TransactionHash == nil {
				t.Fatalf("invalid progress: %+v", observation.Data)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("broadcast progress not published: %+v", observation.Data)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := rpcClient.Client().CallContext(t.Context(), nil, "evm_mine"); err != nil {
		t.Fatal(err)
	}
	if err := rpcClient.Client().CallContext(t.Context(), nil, "evm_setAutomine", true); err != nil {
		t.Fatal(err)
	}
	var response *http.Response
	select {
	case response = <-result:
	case <-time.After(15 * time.Second):
		t.Fatal("settlement did not finish after mining")
	}
	checkTopupResponse(t, response, method)
	return payment
}

func checkTopupResponse(t *testing.T, response *http.Response, method string) {
	t.Helper()
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.Header.Get(x402wire.PaymentResponseHeader) == "" {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("%s top-up status=%d body=%s", method, response.StatusCode, body)
	}
}

func authorizeTopup(
	t *testing.T,
	client *http.Client,
	rpcClient *ethclient.Client,
	codec *x402wire.Codec,
	origin, csrf string,
	owner common.Address,
	method, amount string,
) topupPayment {
	t.Helper()
	return authorizeTopupOption(t, client, rpcClient, codec, origin, csrf, owner, method, amount, "default")
}

func authorizeTopupOption(t *testing.T, client *http.Client, rpcClient *ethclient.Client, codec *x402wire.Codec, origin, csrf string, owner common.Address, method, amount, optionID string) topupPayment {
	t.Helper()
	var intent gen.BillingTopupIntentResponse
	doJSON(t, client, http.MethodPost, origin+"/api/v1/billing/topup-intents", origin, csrf,
		map[string]string{"amount_atomic": amount, "payment_option_id": optionID}, http.StatusCreated, &intent)
	challenge := postTopupPayment(t, client, origin, csrf, intent.Data.Id.String(), "")
	if challenge.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("%s challenge status=%d", method, challenge.StatusCode)
	}
	requiredHeader := make(http.Header)
	requiredHeader.Set(x402wire.PaymentRequiredHeader, challenge.Header.Get(x402wire.PaymentRequiredHeader))
	_ = challenge.Body.Close()
	requirements, err := codec.DecodePaymentRequiredAll(requiredHeader)
	if err != nil {
		t.Fatal(err)
	}
	var selected x402wire.Requirement
	for _, requirement := range requirements {
		if requirement.TransferMethod() == method {
			selected = requirement
		}
	}
	if selected.TransferMethod() == "" {
		t.Fatalf("missing %s requirement", method)
	}
	if method == "permit2" {
		if allowance := tokenUintAt(t, rpcClient, common.HexToAddress(selected.SDK().Asset), "allowance", owner, common.HexToAddress(permit2Address)); allowance.String() != amount {
			t.Fatalf("Permit2 prepayment allowance=%s amount=%s", allowance, amount)
		}
	}
	signer, err := evmsigners.NewClientSignerFromPrivateKey(ownerKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := exactclient.NewExactEvmScheme(signer, nil).CreatePaymentPayload(
		t.Context(), selected.SDK(), x402.PaymentPayloadContext{},
	)
	if err != nil {
		t.Fatal(err)
	}
	payload.Accepted = selected.SDK()
	resource := selected.Resource()
	payload.Resource = &resource
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	header := base64.StdEncoding.EncodeToString(encoded)
	return topupPayment{intentID: intent.Data.Id.String(), header: header, requirement: selected}
}

func postTopupPayment(t *testing.T, client *http.Client, origin, csrf, intentID, payment string) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost,
		origin+"/api/v1/billing/topup-intents/"+url.PathEscape(intentID)+"/pay", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", origin)
	request.Header.Set("X-CSRF-Token", csrf)
	if payment != "" {
		request.Header.Set(x402wire.PaymentSignatureHeader, payment)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func signIn(t *testing.T, client *http.Client, origin string, key *ecdsa.PrivateKey, address common.Address) string {
	t.Helper()
	var challenge gen.AuthChallengeResponse
	doJSON(t, client, http.MethodPost, origin+"/api/v1/auth/challenge", origin, "",
		map[string]string{"address": address.Hex()}, http.StatusCreated, &challenge)
	signature, err := crypto.Sign(accounts.TextHash([]byte(challenge.Data.Message)), key)
	if err != nil {
		t.Fatal(err)
	}
	signature[64] += 27
	var session gen.AuthSessionResponse
	doJSON(t, client, http.MethodPost, origin+"/api/v1/auth/verify", origin, "",
		map[string]string{
			"challenge_id": challenge.Data.ChallengeId.String(),
			"signature":    "0x" + fmt.Sprintf("%x", signature),
		}, http.StatusCreated, &session)
	if !session.Data.Authenticated || session.Data.CsrfToken == nil {
		t.Fatalf("SIWE session=%+v", session.Data)
	}
	return *session.Data.CsrfToken
}

func createUserAPIKey(t *testing.T, client *http.Client, origin, csrf, name string) string {
	t.Helper()
	var issued gen.UserAPIKeyIssuedResponse
	doJSON(t, client, http.MethodPost, origin+"/api/v1/users/me/api-keys", origin, csrf,
		map[string]any{"name": name, "scopes": []string{"api:read"}}, http.StatusCreated, &issued)
	return issued.Data.Token
}

func billingAccount(t *testing.T, client *http.Client, origin string) gen.BillingAccount {
	t.Helper()
	var account gen.BillingAccountResponse
	doJSON(t, client, http.MethodGet, origin+"/api/v1/billing/account", origin, "", nil, http.StatusOK, &account)
	return account.Data
}

func consumeBalance(t *testing.T, client *http.Client, origin, key string, owner common.Address) {
	t.Helper()
	if err := consumeBalanceOnChain(client, origin, key, owner, "31337", false); err != nil {
		t.Fatal(err)
	}
}

func consumeBalanceOnChain(client *http.Client, origin, key string, owner common.Address, chainID string, batch bool) error {
	path := "addresses/" + owner.Hex() + "/balance"
	if batch {
		path = "balances?addresses=" + owner.Hex()
	}
	req, err := http.NewRequest(http.MethodGet, origin+"/api/v1/developer/"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", key)
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close() //nolint:errcheck
	var result gen.CurrentBalancesResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 128<<10)).Decode(&result); err != nil {
		return err
	}
	items := result.Data.Items
	if response.StatusCode != http.StatusOK || result.Meta.ChainId != chainID || result.Data.BlockHash == "" ||
		len(items) != 1 || items[0].Address != owner.Hex() || items[0].Balance == nil || items[0].Status != "available" {
		return fmt.Errorf("priced balance status=%d chain=%s items=%+v", response.StatusCode, result.Meta.ChainId, items)
	}
	return nil
}

func logicalFailure(t *testing.T, client *http.Client, origin, key string) {
	t.Helper()
	target := origin + "/v2/api?chainid=31337&module=contract&action=getabi&address=" + tokenAddress + "&apikey=" + url.QueryEscape(key)
	response, err := client.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }() //nolint:errcheck
	var envelope struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || envelope.Status != "0" {
		t.Fatalf("logical failure status=%d envelope=%s", response.StatusCode, envelope.Status)
	}
}

func createOperatorKey(t *testing.T, ctx context.Context, project *testcompose.Project, service, name, scope, rate, burst string) string {
	t.Helper()
	output, err := project.Run(
		ctx, "exec", "-T", service, "/etherview", "admin", "api-key", "create",
		"--name", "x402-local-"+name, "--rate", rate, "--burst", burst,
		"--scope", scope, "--config", "/etc/etherview/config.yaml",
	)
	if err != nil {
		t.Fatal(err)
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(output, &issued); err != nil || issued.Token == "" {
		t.Fatalf("invalid operator key response: %v", err)
	}
	return issued.Token
}

func approveExact(t *testing.T, client *ethclient.Client, key *ecdsa.PrivateKey, owner common.Address, amount *big.Int) {
	t.Helper()
	parsed := tokenABI(t)
	data, err := parsed.Pack("approve", common.HexToAddress(permit2Address), amount)
	if err != nil {
		t.Fatal(err)
	}
	sendTransaction(t, client, key, owner, common.HexToAddress(tokenAddress), data)
}

func tokenUint(t *testing.T, client *ethclient.Client, method string, arguments ...any) *big.Int {
	t.Helper()
	return tokenUintAt(t, client, common.HexToAddress(tokenAddress), method, arguments...)
}

func tokenUintAt(t *testing.T, client *ethclient.Client, address common.Address, method string, arguments ...any) *big.Int {
	t.Helper()
	parsed := tokenABI(t)
	data, err := parsed.Pack(method, arguments...)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.CallContract(t.Context(), ethereum.CallMsg{To: &address, Data: data}, nil)
	if err != nil {
		t.Fatal(err)
	}
	values, err := parsed.Unpack(method, result)
	if err != nil || len(values) != 1 {
		t.Fatalf("unpack %s values=%v error=%v", method, values, err)
	}
	value, ok := values[0].(*big.Int)
	if !ok {
		t.Fatalf("%s result type=%T", method, values[0])
	}
	return value
}

func sendTransaction(t *testing.T, client *ethclient.Client, key *ecdsa.PrivateKey, from, to common.Address, data []byte) common.Hash {
	t.Helper()
	chainID, err := client.ChainID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := client.PendingNonceAt(t.Context(), from)
	if err != nil {
		t.Fatal(err)
	}
	tip, err := client.SuggestGasTipCap(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	header, err := client.HeaderByNumber(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if tip.Cmp(big.NewInt(1_000_000_000)) < 0 {
		tip = big.NewInt(1_000_000_000)
	}
	fee := new(big.Int).Add(tip, new(big.Int).Mul(header.BaseFee, big.NewInt(2)))
	gas, err := client.EstimateGas(t.Context(), ethereum.CallMsg{From: from, To: &to, Data: data})
	if err != nil {
		t.Fatal(err)
	}
	transaction := types.NewTx(&types.DynamicFeeTx{
		ChainID: chainID, Nonce: nonce, GasTipCap: tip, GasFeeCap: fee,
		Gas: gas + gas/5, To: &to, Data: data,
	})
	signed, err := types.SignTx(transaction, types.LatestSignerForChainID(chainID), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SendTransaction(t.Context(), signed); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		receipt, receiptErr := client.TransactionReceipt(t.Context(), signed.Hash())
		if receiptErr == nil {
			if receipt.Status != types.ReceiptStatusSuccessful {
				t.Fatal("approval reverted")
			}
			return signed.Hash()
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("approval receipt timeout")
	return common.Hash{}
}

func tokenABI(t *testing.T) abi.ABI {
	t.Helper()
	parsed, err := abi.JSON(strings.NewReader(localTokenABI))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func doJSON(
	t *testing.T,
	client *http.Client,
	method, target, origin, csrf string,
	body any,
	want int,
	destination any,
) {
	t.Helper()
	var encoded bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&encoded).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(t.Context(), method, target, &encoded)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if csrf != "" {
		request.Header.Set("X-CSRF-Token", csrf)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }() //nolint:errcheck
	if response.StatusCode != want {
		t.Fatalf("%s %s status=%d want=%d", method, target, response.StatusCode, want)
	}
	if destination != nil {
		if err := json.NewDecoder(response.Body).Decode(destination); err != nil {
			t.Fatal(err)
		}
	}
}

func localRuntimeEnvironment() map[string]string {
	image := os.Getenv("IMAGE")
	if image == "" {
		image = "etherview:local"
	}
	return map[string]string{
		"ETHERVIEW_IMAGE":             image,
		"X402_LOCAL_PORT":             "0",
		"X402_LOCAL_ANVIL_PORT":       "0",
		"X402_LOCAL_POSTGRES_PORT":    "0",
		"X402_LOCAL_PUBLIC_URL":       localPublicOrigin,
		"X402_LOCAL_FACILITATOR_PORT": "0",
	}
}

func localRuntimeClient(t *testing.T, apiBinding string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Preserve the API's configured Host and Origin for SIWE and CSRF while
	// dialing the loopback port allocated by Docker.
	dialer := net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == localPublicHost {
			address = apiBinding
		}
		return dialer.DialContext(ctx, network, address)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Jar: jar, Timeout: 110 * time.Second}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(directory, "/e2e/x402local")
}

var _ = x402.PaymentPayload{}

func externalTopup(t *testing.T, client *http.Client, rpc *ethclient.Client, codec *x402wire.Codec, origin, csrf string, key *ecdsa.PrivateKey, payer common.Address, method string, race bool, facilitatorOrigin string) {
	t.Helper()
	payment := authorizeTopup(t, client, rpc, codec, origin, csrf, payer, method, "100")
	raw, err := base64.StdEncoding.DecodeString(payment.header)
	if err != nil {
		t.Fatal(err)
	}
	var payload x402.PaymentPayload
	if err = json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	var target common.Address
	var contract []byte
	var args []any
	function := ""
	if method == "eip3009" {
		body, e := evm.PayloadFromMap(payload.Payload)
		if e != nil {
			t.Fatal(e)
		}
		a, e := exactfacilitator.ParseEIP3009Authorization(body.Authorization)
		if e != nil {
			t.Fatal(e)
		}
		sig, e := evm.HexToBytes(body.Signature)
		if e != nil || len(sig) != 65 {
			t.Fatal(e)
		}
		var r, s [32]byte
		copy(r[:], sig[:32])
		copy(s[:], sig[32:64])
		v := sig[64]
		if v < 27 {
			v += 27
		}
		target = common.HexToAddress(payload.Accepted.Asset)
		contract = evm.TransferWithAuthorizationVRSABI
		function = "transferWithAuthorization"
		args = []any{a.From, a.To, a.Value, a.ValidAfter, a.ValidBefore, a.Nonce, v, r, s}
	} else {
		body, e := evm.Permit2PayloadFromMap(payload.Payload)
		if e != nil {
			t.Fatal(e)
		}
		a, e := exactfacilitator.BuildPermit2SettleArgs(body)
		if e != nil {
			t.Fatal(e)
		}
		target = common.HexToAddress(evm.X402ExactPermit2ProxyAddress)
		contract = evm.X402ExactPermit2ProxySettleABI
		function = "settle"
		args = []any{a.Permit, a.Owner, a.Witness, a.Signature}
	}
	parsed, err := abi.JSON(bytes.NewReader(contract))
	if err != nil {
		t.Fatal(err)
	}
	data, err := parsed.Pack(function, args...)
	if err != nil {
		t.Fatal(err)
	}
	var original *types.Transaction
	var pending <-chan *http.Response
	if race {
		original, pending = holdOriginalTopup(t, client, rpc, origin, csrf, payment)
	}
	external := sendTransaction(t, rpc, key, payer, target, data)
	if !race {
		body, _ := json.Marshal(map[string]any{"x402Version": 2, "paymentPayload": payload, "paymentRequirements": payload.Accepted})
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, facilitatorOrigin+"/verify", bytes.NewReader(body))
		request.Header.Set("Authorization", localFacilitatorAuth)
		verified, e := client.Do(request)
		if e != nil {
			t.Fatal(e)
		}
		verification, _ := io.ReadAll(verified.Body)
		_ = verified.Body.Close()
		var result x402.VerifyResponse
		if verified.StatusCode != http.StatusOK || json.Unmarshal(verification, &result) != nil || result.InvalidReason != "authorization_reconciliation_required" {
			t.Fatalf("spent %s verification status=%d body=%s", method, verified.StatusCode, verification)
		}
	}
	var response *http.Response
	if race {
		if err := rpc.SendTransaction(t.Context(), original); err != nil {
			t.Fatal(err)
		}
		// Broadcast acceptance does not imply that automining has published a receipt.
		receiptCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		receipt, err := bind.WaitMined(receiptCtx, rpc, original.Hash())
		cancel()
		if err != nil || receipt.Status != types.ReceiptStatusFailed {
			t.Fatal("original transaction must revert after external payment", receipt, err)
		}
		select {
		case response = <-pending:
		case <-time.After(20 * time.Second):
			t.Fatal("original settlement response unavailable")
		}
	} else {
		response = postTopupPayment(t, client, origin, csrf, payment.intentID, payment.header)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusServiceUnavailable {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("external %s payment status=%d %s", method, response.StatusCode, body)
	}
	_ = response.Body.Close()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		var result gen.BillingTopupIntentResponse
		doJSON(t, client, http.MethodGet, origin+"/api/v1/billing/topup-intents/"+payment.intentID, origin, csrf, nil, http.StatusOK, &result)
		if result.Data.State == "credited" {
			if original != nil && (result.Data.TransactionHash == nil || string(*result.Data.TransactionHash) != original.Hash().Hex()) {
				t.Fatal("original identity overwritten", result.Data)
			}
			if result.Data.SettlementTransactionHash == nil || string(*result.Data.SettlementTransactionHash) != external.Hex() {
				t.Fatalf("external evidence identity %+v", result.Data)
			}
			replay := postTopupPayment(t, client, origin, csrf, payment.intentID, payment.header)
			_ = replay.Body.Close()
			if replay.StatusCode != http.StatusConflict {
				t.Fatal("external payment replay", replay.StatusCode)
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("external payment not credited", method)
}

// The external sender executes while the original signed transaction is absent
// from the pool. Replaying those original bytes then produces a real revert.
func holdOriginalTopup(t *testing.T, client *http.Client, rpc *ethclient.Client, origin, csrf string, payment topupPayment) (*types.Transaction, <-chan *http.Response) {
	t.Helper()
	if err := rpc.Client().CallContext(t.Context(), nil, "evm_setAutomine", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rpc.Client().CallContext(ctx, nil, "evm_setAutomine", true)
	})
	pending := make(chan *http.Response, 1)
	go func() { pending <- postTopupPayment(t, client, origin, csrf, payment.intentID, payment.header) }()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var result gen.BillingTopupIntentResponse
		doJSON(t, client, http.MethodGet, origin+"/api/v1/billing/topup-intents/"+payment.intentID, origin, "", nil, http.StatusOK, &result)
		if result.Data.TransactionHash != nil {
			hash := common.HexToHash(string(*result.Data.TransactionHash))
			tx, _, err := rpc.TransactionByHash(t.Context(), hash)
			if err != nil {
				t.Fatal(err)
			}
			if err := rpc.Client().CallContext(t.Context(), nil, "anvil_dropTransaction", hash); err != nil {
				t.Fatal(err)
			}
			if err := rpc.Client().CallContext(t.Context(), nil, "evm_setAutomine", true); err != nil {
				t.Fatal(err)
			}
			return tx, pending
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("original broadcast evidence unavailable")
	return nil, nil
}

func assertFacilitatorLockLossExit(t *testing.T, ctx context.Context, project *testcompose.Project) {
	t.Helper()
	// Lock liveness must remain independent of an unhealthy chain RPC.
	if _, err := project.Run(ctx, "stop", "anvil"); err != nil {
		t.Fatal(err)
	}
	if _, err := project.Run(ctx, "exec", "-T", "postgres", "psql", "-U", "etherview", "-v", "ON_ERROR_STOP=1", "-c", "SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype='advisory' AND classid=0 AND objid=402059 AND granted"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(32 * time.Second)
	for time.Now().Before(deadline) {
		body, err := project.Run(ctx, "ps", "--all", "--format", "json", "x402-facilitator")
		if err != nil {
			t.Fatal(err)
		}
		var status struct {
			State    string
			ExitCode int
		}
		if len(bytes.TrimSpace(body)) > 0 && bytes.TrimSpace(body)[0] == '[' {
			var rows []struct {
				State    string
				ExitCode int
			}
			if json.Unmarshal(body, &rows) == nil && len(rows) == 1 {
				status = rows[0]
			}
		} else {
			_ = json.Unmarshal(body, &status)
		}
		if status.State == "exited" {
			if status.ExitCode == 0 {
				t.Fatal("singleton loss exited successfully")
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("singleton loss did not stop process within shutdown budget")
}

// No further payment POST or operator command: a closed browser must not prevent
// the API role from consuming durable facilitator evidence and crediting once.
func waitTopupCredit(t *testing.T, client *http.Client, origin, csrf, intentID string) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		var intent gen.BillingTopupIntentResponse
		doJSON(t, client, http.MethodGet, origin+"/api/v1/billing/topup-intents/"+intentID, origin, csrf, nil, http.StatusOK, &intent)
		if intent.Data.State == "credited" {
			return
		}
		if intent.Data.State == "failed" || intent.Data.State == "expired" {
			t.Fatal("payment terminated before background credit", intent.Data)
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("background top-up credit timed out")
}
