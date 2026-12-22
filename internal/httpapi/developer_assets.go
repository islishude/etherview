package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/catalog"
	"github.com/islishude/etherview/internal/decimal"
)

func (h *Handler) developerFirstFunding(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	raw := r.PathValue("address")
	if len(query) != 0 || !addressPattern.MatchString(raw) {
		return nil, nil
	}
	address := common.HexToAddress(raw)
	return url.Values{"address": {strings.ToLower(raw)}}, func(w http.ResponseWriter, r *http.Request) {
		if h.blockReader == nil || h.currentState == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		f, err := h.blockReader.FirstFunding(r.Context(), h.currentState, address)
		var stage catalog.StageUnavailableError
		switch {
		case errors.Is(err, catalog.ErrNotApplicable):
			writeError(w, r, http.StatusUnprocessableEntity, "eoa_required", "first funding requires an EOA", nil)
		case errors.As(err, &stage):
			h.handleCatalogError(w, r, err)
		case errors.Is(err, catalog.ErrUnavailable):
			h.handleReaderError(w, r, ErrUnavailable)
		case err != nil:
			h.handleCatalogError(w, r, err)
		default:
			writeJSON(w, http.StatusOK, gen.FirstFundingResponse{Data: gen.FirstFunding{
				Address: address.Hex(), AccountType: gen.FirstFundingAccountType(f.AccountType), ObservedBlockNumber: f.ObservedBlockNumber, ObservedBlockHash: f.ObservedBlockHash,
				SourceAddress: f.Source, ValueWei: f.Amount, Timestamp: f.Timestamp, BlockNumber: f.BlockNumber, BlockHash: f.BlockHash,
				TransactionHash: f.TransactionHash, TransactionIndex: f.TransactionIndex, TracePath: f.TracePath,
			}, Meta: h.meta(r)})
		}
	}
}

func (h *Handler) developerTransactionStatus(receiptOnly bool) prepareDeveloperRead {
	return func(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
		raw := r.PathValue("hash")
		if len(query) != 0 || !hashPattern.MatchString(raw) {
			return nil, nil
		}
		hash := common.HexToHash(raw)
		return url.Values{"txhash": {hash.Hex()}}, func(w http.ResponseWriter, r *http.Request) {
			if h.blockReader == nil {
				h.handleReaderError(w, r, ErrUnavailable)
				return
			}
			out, err := h.blockReader.Receipt(r.Context(), hash, !receiptOnly)
			if errors.Is(err, catalog.ErrNotApplicable) {
				writeError(w, r, http.StatusUnprocessableEntity, "receipt_status_unavailable", "receipt has no status field", nil)
				return
			}
			if err != nil {
				h.developerBlockError(w, r, err)
				return
			}
			if receiptOnly {
				status := gen.DeveloperReceiptStatusStatusN0
				if out.Success {
					status = gen.DeveloperReceiptStatusStatusN1
				}
				writeJSON(w, http.StatusOK, gen.DeveloperReceiptStatusResponse{Data: gen.DeveloperReceiptStatus{
					BlockHash: out.BlockHash, BlockNumber: out.BlockNumber, TransactionHash: hash.Hex(), TransactionIndex: out.TransactionIndex, Status: status,
				}, Meta: h.meta(r)})
				return
			}
			status := gen.DeveloperTransactionStatusStatusFailure
			if out.Success {
				status = gen.DeveloperTransactionStatusStatusSuccess
			}
			writeJSON(w, http.StatusOK, gen.DeveloperTransactionStatusResponse{Data: gen.DeveloperTransactionStatus{
				BlockHash: out.BlockHash, BlockNumber: out.BlockNumber, TransactionHash: hash.Hex(), TransactionIndex: out.TransactionIndex, Status: status, FailureReason: out.FailureReason,
			}, Meta: h.meta(r)})
		}
	}
}

func (h *Handler) developerTokenInfo(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
	address := r.PathValue("address")
	if len(query) != 0 || !addressPattern.MatchString(address) {
		return nil, nil
	}
	return url.Values{"contractaddress": {strings.ToLower(address)}}, func(w http.ResponseWriter, r *http.Request) {
		if h.catalog == nil {
			h.handleReaderError(w, r, ErrUnavailable)
			return
		}
		item, snapshot, err := h.catalog.TokenInformation(r.Context(), h.chainID(), address, h.currentState)
		if err != nil {
			h.handleCatalogError(w, r, err)
			return
		}
		writeDeveloperResult(w, r, gen.TokenResponse{Data: tokenContractModel(item), Meta: h.catalogPageMeta(r, "", snapshot)})
	}
}

// These lists have fixed ordering. A cursor replaces the historical page
// number in the billing identity. Only Holder reads accept a release.
func developerAssetPage(query, values url.Values, limit, maximum int) (int, bool) {
	for name, items := range query {
		if len(items) != 1 || items[0] == "" {
			return 0, false
		}
		switch name {
		case "limit":
			n, err := decimal.ParseUint64(items[0])
			if err != nil || n < 1 || n > uint64(maximum) {
				return 0, false
			}
			limit = int(n)
		case "cursor":
			if len(items[0]) > maximumOpaqueCursorLength {
				return 0, false
			}
		default:
			return 0, false
		}
	}
	values.Set("offset", strconv.Itoa(limit))
	if cursor := query.Get("cursor"); cursor != "" {
		values.Set("cursor", cursor)
	} else {
		values.Set("page", "1")
	}
	return limit, true
}

func (h *Handler) developerHolders(count bool) prepareDeveloperRead {
	return func(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
		address := r.PathValue("address")
		if !addressPattern.MatchString(address) {
			return nil, nil
		}
		values := url.Values{"contractaddress": {strings.ToLower(address)}}
		release, valid := holderRelease(query)
		if !valid {
			return nil, nil
		}
		if release != 0 {
			values.Set("release_id", query.Get("release_id"))
			query.Del("release_id")
		}
		var limit int
		if count {
			if len(query) != 0 {
				return nil, nil
			}
		} else {
			limit, valid = developerAssetPage(query, values, defaultHolderLimit, maximumHolderLimit)
			if !valid {
				return nil, nil
			}
		}
		return values, func(w http.ResponseWriter, r *http.Request) {
			if h.catalog == nil {
				h.handleReaderError(w, r, ErrUnavailable)
				return
			}
			if count {
				h.writeTokenHolderCount(w, r, address, release)
			} else {
				h.writeTokenHolders(w, r, address, release, limit, query.Get("cursor"))
			}
		}
	}
}

func (h *Handler) developerHoldings(kind catalog.HoldingKind) prepareDeveloperRead {
	return func(r *http.Request, query url.Values) (url.Values, http.HandlerFunc) {
		address := r.PathValue("address")
		if !addressPattern.MatchString(address) {
			return nil, nil
		}
		values := url.Values{"address": {strings.ToLower(address)}}
		contract := r.PathValue("contract")
		if kind == catalog.ERC721Inventory {
			if !addressPattern.MatchString(contract) {
				return nil, nil
			}
			values.Set("contractaddress", strings.ToLower(contract))
		}
		limit, ok := developerAssetPage(query, values, 25, maximumPageSize)
		if !ok {
			return nil, nil
		}
		return values, func(w http.ResponseWriter, r *http.Request) {
			if h.catalog == nil {
				h.handleReaderError(w, r, ErrUnavailable)
				return
			}
			page, err := h.catalog.Holdings(r.Context(), catalog.HoldingRequest{
				ChainID: h.chainID(), Kind: kind, Owner: address, Contract: contract, Limit: limit, Cursor: query.Get("cursor"),
			})
			if errors.Is(err, catalog.ErrHoldingWindowUnavailable) {
				writeError(w, r, http.StatusServiceUnavailable, "holding_window_unavailable", "holding candidate limit exceeded", nil)
				return
			}
			if err != nil {
				h.handleCatalogError(w, r, err)
				return
			}
			meta := h.catalogPageMeta(r, page.NextCursor, page.Snapshot)
			if kind == catalog.ERC721Inventory {
				items := make([]gen.DeveloperInventoryItem, len(page.Items))
				for i, item := range page.Items {
					items[i] = gen.DeveloperInventoryItem{TokenAddress: item.TokenAddress, TokenId: item.TokenID}
				}
				writeDeveloperResult(w, r, gen.DeveloperInventoryItemResponse{Data: items, Meta: meta})
				return
			}
			items := make([]gen.DeveloperHolding, len(page.Items))
			for i, item := range page.Items {
				items[i] = gen.DeveloperHolding{TokenAddress: item.TokenAddress, Name: item.Name, Symbol: item.Symbol, Decimals: item.Decimals, Balance: item.Balance}
			}
			writeDeveloperResult(w, r, gen.DeveloperHoldingResponse{Data: items, Meta: meta})
		}
	}
}
