package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"

	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/apiops"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/publicquery"
)

// The key-owner exemption and billing-disabled paths bypass the prepaid
// buffer. Enforce the same response ceiling on all three paths.
func writeDeveloperResult(w http.ResponseWriter, r *http.Request, result any) {
	body, err := json.Marshal(result)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "query_failed", "query failed", nil)
		return
	}
	if int64(len(body)) > apiops.DefaultBillableResponseBytes {
		writeError(w, r, http.StatusUnprocessableEntity, "result_limit_exceeded", "developer result exceeds the response limit", nil)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (h *Handler) developerActivity(kind publicquery.ActivityKind) prepareDeveloperRead {
	return func(_ *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
		f, limit, values := parseActivity(kind, query)
		if values == nil {
			return nil, nil
		}
		cursor := query.Get("cursor")
		return values, func(w http.ResponseWriter, r *http.Request) {
			if h.developerReader == nil {
				h.handleReaderError(w, r, ErrUnavailable)
				return
			}
			page, err := h.developerReader.Activity(r.Context(), f, cursor, limit)
			if err != nil {
				h.handleReaderError(w, r, err)
				return
			}
			meta := browsingMeta(h.pageMeta(r, page.Next), page.Browsing)
			switch kind {
			case publicquery.Transactions:
				writeDeveloperResult(w, r, gen.TransactionListResponse{Data: page.Transactions, Meta: meta})
			case publicquery.Withdrawals:
				writeDeveloperResult(w, r, gen.AddressWithdrawalListResponse{Data: page.Withdrawals, Meta: meta})
			case publicquery.InternalTransactions:
				writeDeveloperResult(w, r, gen.AddressInternalTransactionListResponse{Data: internalTransactionModels(page.Calls), Meta: meta})
			case publicquery.Logs:
				writeDeveloperResult(w, r, gen.DeveloperLogsResponse{Data: page.Logs, Meta: meta})
			default:
				writeDeveloperResult(w, r, gen.DeveloperTransfersResponse{Data: page.Transfers, Meta: meta})
			}
		}
	}
}

// Names used for billing follow the historical action's resource encoding.
// A cursor replaces the page number after the first request.
func parseActivity(kind publicquery.ActivityKind, query url.Values) (publicquery.ActivityFilter, int, url.Values) {
	f := publicquery.ActivityFilter{Kind: kind, Descending: true}
	limit, cursor := 25, query.Get("cursor")
	values := url.Values{}
	for key, items := range query {
		if len(items) != 1 || items[0] == "" {
			return f, 0, nil
		}
		raw := items[0]
		switch key {
		case "sort":
			if raw != "asc" && raw != "desc" {
				return f, 0, nil
			}
			f.Descending = raw == "desc"
		case "limit":
			n, err := decimal.ParseUint64(raw)
			if err != nil || n < 1 || n > maximumPageSize {
				return f, 0, nil
			}
			limit = int(n)
		case "cursor":
			if len(cursor) > maximumOpaqueCursorLength {
				return f, 0, nil
			}
		case "from_block", "to_block":
			n, err := decimal.ParseUint64(raw)
			if err != nil {
				return f, 0, nil
			}
			if key == "from_block" {
				f.FromBlock = n
			} else {
				f.ToBlock = &n
			}
		case "address", "from", "to", "contract":
			if !addressPattern.MatchString(raw) {
				return f, 0, nil
			}
			raw = strings.ToLower(raw)
			switch key {
			case "address":
				f.Address = raw
			case "from":
				f.From = raw
			case "to":
				f.To = raw
			case "contract":
				if kind != publicquery.ERC20 && kind != publicquery.ERC721 && kind != publicquery.ERC1155 {
					return f, 0, nil
				}
				key = "contractaddress"
				f.Contract = raw
			}
			values.Set(key, raw)
		case "operator":
			if raw != "and" && raw != "or" {
				return f, 0, nil
			}
			f.Either = raw == "or"
			values.Set("fromto_opr", raw)
		case "transaction_hash":
			if kind != publicquery.InternalTransactions || !hashPattern.MatchString(raw) {
				return f, 0, nil
			}
			f.TransactionHash = strings.ToLower(raw)
			values.Set("txhash", f.TransactionHash)
		default:
			if kind != publicquery.Logs || !strings.HasPrefix(key, "topic") {
				return f, 0, nil
			}
		}
	}
	directional := f.From != "" || f.To != ""
	if directional != query.Has("operator") || directional && (f.Address != "" || kind == publicquery.Logs || kind == publicquery.Withdrawals) {
		return f, 0, nil
	}
	if f.TransactionHash != "" {
		if directional || f.Address != "" || query.Has("from_block") || query.Has("to_block") {
			return f, 0, nil
		}
	} else {
		first, last := "startblock", "endblock"
		if kind == publicquery.Logs {
			first, last = "fromBlock", "toBlock"
			if !developerTopics(query, values, &f) {
				return f, 0, nil
			}
		}
		values.Set(first, strconv.FormatUint(f.FromBlock, 10))
		if f.ToBlock != nil {
			if f.FromBlock > *f.ToBlock || *f.ToBlock-f.FromBlock >= f.MaxBlocks() {
				return f, 0, nil
			}
			values.Set(last, strconv.FormatUint(*f.ToBlock, 10))
		}
	}
	values.Set("sort", "desc")
	if !f.Descending {
		values.Set("sort", "asc")
	}
	values.Set("offset", strconv.Itoa(limit))
	if cursor == "" {
		values.Set("page", "1")
	} else {
		values.Set("cursor", cursor)
	}
	return f, limit, values
}

func developerTopics(query, values url.Values, f *publicquery.ActivityFilter) bool {
	prev := -1
	for i := range f.Topics {
		key := "topic" + strconv.Itoa(i)
		if !query.Has(key) {
			continue
		}
		raw := query.Get(key)
		if !hashPattern.MatchString(raw) {
			return false
		}
		f.Topics[i] = new(common.HexToHash(raw))
		values.Set(key, f.Topics[i].Hex())
		if prev >= 0 {
			op := fmt.Sprintf("topic%d_%d_opr", prev, i)
			switch query.Get(op) {
			case "", "and":
				values.Set(op, "and")
			case "or":
				f.Or[i] = true
				values.Set(op, "or")
			default:
				return false
			}
		}
		prev = i
	}
	for name := range query {
		if strings.HasPrefix(name, "topic") && !values.Has(name) {
			return false
		}
	}
	return true
}

func (h *Handler) developerArtifact(source bool) prepareDeveloperRead {
	return func(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
		raw := r.PathValue("address")
		if len(query) != 0 || !addressPattern.MatchString(raw) {
			return nil, nil
		}
		return url.Values{"address": {strings.ToLower(raw)}}, func(w http.ResponseWriter, r *http.Request) {
			if h.developerReader == nil {
				h.handleReaderError(w, r, ErrUnavailable)
				return
			}
			artifact, err := h.developerReader.ContractArtifact(r.Context(), common.HexToAddress(raw), source)
			if err != nil {
				h.handleReaderError(w, r, err)
				return
			}
			if source {
				writeDeveloperResult(w, r, gen.DeveloperSourceResponse{Data: artifact, Meta: h.meta(r)})
				return
			}
			writeDeveloperResult(w, r, gen.DeveloperABIResponse{Data: gen.DeveloperABI{Deployment: artifact.Deployment, Abi: *artifact.Abi}, Meta: h.meta(r)})
		}
	}
}

func (h *Handler) developerCreations(_ *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	const maxAddresses = 5
	if len(query) != 1 || len(query["addresses"]) != 1 {
		return nil, nil
	}
	raw := query.Get("addresses")
	parts := strings.SplitN(raw, ",", maxAddresses+1)
	if len(parts) > maxAddresses {
		return nil, nil
	}
	addresses := make([]common.Address, len(parts))
	for i, value := range parts {
		if !addressPattern.MatchString(value) {
			return nil, nil
		}
		addresses[i] = common.HexToAddress(value)
		if slices.Contains(addresses[:i], addresses[i]) {
			return nil, nil
		}
	}
	return url.Values{"contractaddresses": {strings.ToLower(raw)}}, func(w http.ResponseWriter, r *http.Request) {
		if h.developerReader == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		batch, err := h.developerReader.ContractCreations(r.Context(), addresses)
		if err != nil {
			h.handleReaderError(w, r, err)
			return
		}
		found, missing := false, false
		for _, item := range batch.Items {
			found = found || item.Status == "found"
			missing = missing || item.Status == "unavailable"
		}
		if missing {
			// A released batch never exposes the paid evidence for the other items.
			for i, item := range batch.Items {
				batch.Items[i] = gen.DeveloperCreation{Address: item.Address, Status: item.Status}
			}
			writeError(w, r, http.StatusServiceUnavailable, "creation_unavailable", "creation history is incomplete", map[string]any{"batch": batch})
			return
		}
		if !found {
			writeError(w, r, http.StatusNotFound, "not_found", "no creation records", map[string]any{"batch": batch})
			return
		}
		writeDeveloperResult(w, r, gen.DeveloperCreationsResponse{Data: batch, Meta: h.meta(r)})
	}
}
