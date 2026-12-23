package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/islishude/etherview/internal/accelerator"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/apiops"
	"github.com/islishude/etherview/internal/auth"
	"github.com/islishude/etherview/internal/billing"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/publicquery"
)

// Validate and canonicalize before reserving credit. Only the returned
// handler may read the underlying resource. Authentication and per-key
// quota are shared with tool preflights in the public API middleware.
type prepareDeveloperRead func(*http.Request, url.Values) (url.Values, http.HandlerFunc)

func (h *Handler) handleDeveloperRead(id string, prepare prepareDeveloperRead) {
	route, ok := apiops.Lookup(id)
	op := route.Usage
	if !ok || op.ID == "" {
		panic("unknown prepaid developer operation: " + id)
	}
	h.mux.HandleFunc(route.MuxPattern, func(w http.ResponseWriter, r *http.Request) {
		// Go dispatches HEAD to GET routes. A bodyless request must never debit.
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "GET is required", nil)
			return
		}
		if !h.requireAPIKey(w, r, auth.ScopeRead) {
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			h.handleReaderError(w, r, ErrInvalidInput)
			return
		}
		raw := query.Get("cursor")
		if raw != "" {
			cursor, ok := h.pageToken(w, r, query, "cursor")
			if !ok {
				return
			}
			query.Set("cursor", cursor)
		}
		values, execute := prepare(r, query)
		if execute == nil {
			h.handleReaderError(w, r, ErrInvalidInput)
			return
		}
		identity := auth.IdentityFrom(r.Context())
		if !h.cfg.Features.APIBilling {
			execute(w, r)
			return
		}
		if _, priced := h.usage.Price(op.ID); !priced {
			writeError(w, r, http.StatusServiceUnavailable, "billing_unavailable", "API billing is unavailable", nil)
			return
		}
		if identity.OwnerUserID == nil {
			execute(w, r)
			return
		}
		// Bill the exact continuation returned to this client.
		if values.Has("cursor") {
			values.Set("cursor", raw)
		}
		values.Set("chainid", h.chainID())
		values.Set("module", op.Module)
		values.Set("action", op.Action)
		digest, err := billing.UsageResourceDigest(h.cfg.Server.PublicURL, r.Method, values)
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "billing_unavailable", "API billing is unavailable", nil)
			return
		}
		h.usage.Serve(w, r, billing.UsageRequest{
			UserID: *identity.OwnerUserID, APIKeyPrefix: identity.Prefix, Operation: op.ID,
			Resource: digest, MaxBodyBytes: apiops.DefaultBillableResponseBytes, Chargeable: developerChargeable,
			WriteError: func(w http.ResponseWriter, status int, code, message string) {
				writeError(w, r, status, code, message, nil)
			},
		}, execute)
	})
}

func developerChargeable(status int, header http.Header, body []byte) bool {
	if status != http.StatusOK {
		return false
	}
	if header.Get("Content-Type") == "application/octet-stream" {
		return len(body) == accelerator.ArchiveBlobBytes
	}
	// An empty list is free, including an intermediate scan
	// page with no matching log. Return its cursor without a debit.
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	return json.Unmarshal(body, &envelope) == nil && len(envelope.Data) > 0 && !bytes.Equal(envelope.Data, []byte("[]"))
}

func (h *Handler) developerBlob(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	hash, raw := r.PathValue("hash"), r.PathValue("index")
	index, err := decimal.ParseUint64(raw)
	if len(query) != 0 || !hashPattern.MatchString(hash) || err != nil {
		return nil, nil
	}
	hash = strings.ToLower(hash)
	return url.Values{"blockhash": {hash}, "index": {raw}}, func(w http.ResponseWriter, r *http.Request) {
		if !h.cfg.Consensus.Blobs.Enabled || h.consensusReader == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		h.writeBlob(w, r, h.consensusReader, hash, index)
	}
}

func (h *Handler) developerBlockByTime(_ *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	closest := query.Get("closest")
	timestamp, ok := decimal.ParseUint256(query.Get("timestamp"))
	if !ok || len(query) != 2 || len(query["timestamp"]) != 1 || len(query["closest"]) != 1 || closest != "before" && closest != "after" {
		return nil, nil
	}
	return query, func(w http.ResponseWriter, r *http.Request) {
		if h.blockReader == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		block, err := h.blockReader.ByTime(r.Context(), timestamp, closest)
		if err != nil {
			h.developerBlockError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, gen.BlockByTimeResponse{Data: timedBlock(block), Meta: h.meta(r)})
	}
}

func (h *Handler) developerBlockCountdown(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	target, ok := decimal.ParseUint256(r.PathValue("target"))
	if !ok || len(query) != 0 {
		return nil, nil
	}
	return url.Values{"blockno": {target.String()}}, func(w http.ResponseWriter, r *http.Request) {
		if h.blockReader == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		estimate, err := h.blockReader.Countdown(r.Context(), target)
		if err != nil {
			h.developerBlockError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, gen.BlockCountdownResponse{Data: gen.BlockCountdown{
			Target: estimate.Target, RemainingBlocks: estimate.RemainingBlocks, EstimatedSeconds: estimate.EstimatedSeconds,
			SampleCount: estimate.SampleCount, Anchor: timedBlock(estimate.Anchor), Tip: timedBlock(estimate.Tip),
		}, Meta: h.meta(r)})
	}
}

func (h *Handler) developerBlockError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, catalog.ErrBlockAlreadyPassed):
		writeError(w, r, http.StatusUnprocessableEntity, "block_already_passed", "target must be a future height", nil)
	case errors.Is(err, catalog.ErrEstimateUnavailable):
		writeError(w, r, http.StatusServiceUnavailable, "estimate_unavailable", "insufficient block time samples", nil)
	case errors.Is(err, catalog.ErrInvalidCursor):
		h.handleReaderError(w, r, ErrInvalidCursor)
	case errors.Is(err, catalog.ErrNotFound):
		h.handleReaderError(w, r, ErrNotFound)
	case errors.Is(err, catalog.ErrUnavailable):
		writeError(w, r, http.StatusServiceUnavailable, "core_unavailable", "required canonical coverage is unavailable", nil)
	default:
		h.handleReaderError(w, r, err)
	}
}

func timedBlock(b catalog.TimedBlock) gen.TimedBlock {
	return gen.TimedBlock{Hash: b.Hash, Number: b.Number, Timestamp: b.Timestamp}
}

func (h *Handler) developerBlockCounts(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	number := r.PathValue("number")
	if len(query) != 0 || !decimal.ValidUint256(number) {
		return nil, nil
	}
	return url.Values{"blockno": {number}}, func(w http.ResponseWriter, r *http.Request) {
		if h.blockReader == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		counts, err := h.blockReader.Counts(r.Context(), number)
		if err != nil {
			h.developerBlockError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, gen.BlockCountsResponse{Data: gen.BlockCounts{
			Number: number, Hash: counts.Hash, Transactions: counts.Transactions,
			TraceState: gen.StageState(counts.TraceState), InternalTransactions: counts.Internal,
			TokenState: gen.StageState(counts.TokenState), Erc20Transfers: counts.ERC20,
			Erc721Transfers: counts.ERC721, Erc1155Transfers: counts.ERC1155,
		}, Meta: h.meta(r)})
	}
}

func (h *Handler) developerBeneficiaryBlocks(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	address := r.PathValue("address")
	if !addressPattern.MatchString(address) {
		return nil, nil
	}
	address = strings.ToLower(address)
	order, limit, cursor := "desc", 25, ""
	for key, items := range query {
		if len(items) != 1 || items[0] == "" {
			return nil, nil
		}
		switch key {
		case "sort":
			order = items[0]
			if order != "asc" && order != "desc" {
				return nil, nil
			}
		case "limit":
			size, err := decimal.ParseUint64(items[0])
			if err != nil || size == 0 || size > maximumPageSize {
				return nil, nil
			}
			limit = int(size)
		case "cursor":
			cursor = items[0]
			if len(cursor) > publicquery.MaximumOpaqueCursorLength {
				return nil, nil
			}
		default:
			return nil, nil
		}
	}
	values := url.Values{"address": {address}, "blocktype": {"blocks"}, "sort": {order}, "offset": {strconv.Itoa(limit)}}
	if cursor == "" {
		values.Set("page", "1")
	} else {
		// Identify the frozen continuation by its cursor.
		values.Set("cursor", cursor)
	}
	return values, func(w http.ResponseWriter, r *http.Request) {
		if h.blockReader == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		page, err := h.blockReader.BeneficiaryBlocks(r.Context(), address, order, cursor, limit)
		if err != nil {
			h.developerBlockError(w, r, err)
			return
		}
		data := make([]gen.TimedBlock, len(page.Blocks))
		for i, block := range page.Blocks {
			data[i] = timedBlock(block)
		}
		meta := h.catalogPageMeta(r, page.Next, page.Snapshot)
		writeJSON(w, http.StatusOK, gen.BeneficiaryBlocksResponse{Data: data, Meta: meta})
	}
}

func (h *Handler) developerBalance(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	address := r.PathValue("address")
	if !addressPattern.MatchString(address) || len(query) > 0 && (len(query) != 1 || len(query["tag"]) != 1) {
		return nil, nil
	}
	request := publicquery.HistoricalBalanceRequest{Address: common.HexToAddress(address)}
	values := url.Values{"address": {strings.ToLower(address)}, "tag": {"latest"}}
	tag := query.Get("tag")
	switch {
	case len(query) == 0 || tag == "latest":
		return values, h.currentBalances([]common.Address{request.Address})
	case tag == "safe" || tag == "finalized":
		request.Marker = tag
	case tag == "earliest":
		tag = "0"
	case hashPattern.MatchString(tag):
		request.BlockHash = new(common.HexToHash(tag))
		tag = request.BlockHash.Hex()
	default:
		var err error
		if strings.HasPrefix(tag, "0x") {
			request.BlockNumber, err = hexutil.DecodeUint64(tag)
		} else {
			request.BlockNumber, err = decimal.ParseUint64(tag)
		}
		if err != nil {
			return nil, nil
		}
		tag = strconv.FormatUint(request.BlockNumber, 10)
	}
	values.Set("tag", tag)
	return values, func(w http.ResponseWriter, r *http.Request) {
		if h.balanceHistory == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		result, err := h.balanceHistory.HistoricalBalance(r.Context(), request)
		if err != nil {
			h.handleReaderError(w, r, err)
			return
		}
		data := gen.CurrentBalances{BlockNumber: result.BlockNumber, BlockHash: result.BlockHash, Source: gen.NativeBalance,
			Items: []gen.CurrentBalanceItem{{Address: result.Address, Status: gen.CurrentBalanceItemStatusAvailable, Balance: &result.Balance}}}
		writeJSON(w, http.StatusOK, gen.CurrentBalancesResponse{Data: data, Meta: h.meta(r)})
	}
}

func (h *Handler) developerBalances(_ *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	raw := query.Get("addresses")
	if len(query) != 1 || len(query["addresses"]) != 1 {
		return nil, nil
	}
	parts := strings.SplitN(raw, ",", publicquery.MaxBalanceAddresses+1)
	if len(parts) > publicquery.MaxBalanceAddresses {
		return nil, nil
	}
	addresses := make([]common.Address, len(parts))
	for i, address := range parts {
		if !addressPattern.MatchString(address) {
			return nil, nil
		}
		addresses[i] = common.HexToAddress(address)
	}
	return url.Values{"address": {strings.ToLower(raw)}, "tag": {"latest"}}, h.currentBalances(addresses)
}

func (h *Handler) currentBalances(addresses []common.Address) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.currentState == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		batch, err := h.currentState.CurrentBalances(r.Context(), addresses)
		if err != nil {
			var failure *CapabilityUnavailableError
			if errors.As(err, &failure) && failure.Valid() && len(batch.Items) > 0 {
				writeError(w, r, http.StatusServiceUnavailable, "capability_unavailable", "current balances are unavailable", map[string]any{
					"capability": failure.Capability, "state": failure.State, "code": failure.Code, "batch": batch,
				})
				return
			}
			h.handleReaderError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, gen.CurrentBalancesResponse{Data: batch, Meta: h.meta(r)})
	}
}

func (h *Handler) developerTokenAmount(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	contract := r.PathValue("address")
	if len(query) != 0 || !addressPattern.MatchString(contract) {
		return nil, nil
	}
	values := url.Values{"contractaddress": {strings.ToLower(contract)}, "tag": {"latest"}}
	var owner *common.Address
	if raw := r.PathValue("owner"); raw != "" {
		if !addressPattern.MatchString(raw) {
			return nil, nil
		}
		values.Set("address", strings.ToLower(raw))
		owner = new(common.HexToAddress(raw))
	}
	return values, func(w http.ResponseWriter, r *http.Request) {
		if h.currentState == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		amount, err := h.currentState.TokenAmount(r.Context(), common.HexToAddress(contract), owner)
		if err != nil {
			h.handleReaderError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, gen.TokenAmountResponse{Data: amount, Meta: h.meta(r)})
	}
}
