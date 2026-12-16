package httpapi

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/api/gen"
	"github.com/islishude/etherview/internal/decimal"
	"github.com/islishude/etherview/internal/publicquery"
)

func (h *Handler) historicalBalance(w http.ResponseWriter, r *http.Request) {
	request, err := parseBalanceRequest(r)
	var balance gen.HistoricalBalance
	if err == nil {
		if h.balanceHistory == nil {
			err = ErrUnavailable
		} else {
			balance, err = h.balanceHistory.HistoricalBalance(r.Context(), request)
		}
	}
	if h.observeBalanceHistory != nil {
		var unavailable *CapabilityUnavailableError
		switch {
		case err == nil:
			h.observeBalanceHistory("known")
		case errors.Is(err, ErrInvalidInput):
			h.observeBalanceHistory("invalid_query")
		case errors.Is(err, ErrNotFound):
			h.observeBalanceHistory("not_found")
		case errors.Is(err, ErrNotReady):
			h.observeBalanceHistory("not_ready")
		case errors.As(err, &unavailable):
			h.observeBalanceHistory(unavailable.Code)
		default:
			h.observeBalanceHistory("error")
		}
	}
	if err != nil {
		h.handleReaderError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, gen.HistoricalBalanceResponse{Data: balance, Meta: h.meta(r)})
}

func parseBalanceRequest(r *http.Request) (publicquery.HistoricalBalanceRequest, error) {
	var request publicquery.HistoricalBalanceRequest
	address := r.PathValue("address")
	if len(r.URL.RawQuery) > maximumNativeQueryBytes || !addressPattern.MatchString(address) {
		return request, ErrInvalidInput
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) != 1 {
		return request, ErrInvalidInput
	}
	request.Address = common.HexToAddress(address)
	switch {
	case len(values["block_number"]) == 1:
		request.BlockNumber, err = decimal.ParseUint64(values.Get("block_number"))
		if err != nil {
			return request, ErrInvalidInput
		}
	case len(values["block_hash"]) == 1 && hashPattern.MatchString(values.Get("block_hash")):
		request.BlockHash = new(common.HexToHash(values.Get("block_hash")))
	default:
		return request, ErrInvalidInput
	}
	return request, nil
}
