package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/islishude/etherview/internal/config"
	"github.com/islishude/etherview/internal/ethrpc"
)

type RPCBuild struct {
	Pool        *ethrpc.Pool
	Identity    ethrpc.ChainIdentity
	Reports     map[string]ethrpc.CapabilityReport
	WakeURLs    []string
	HeadNames   []string
	EndpointNum int
	Recovery    *rpcRecovery
}

func buildRPC(ctx context.Context, cfg config.Config, logger *slog.Logger, observers ...ethrpc.Observer) (RPCBuild, error) {
	if logger == nil {
		logger = slog.Default()
	}
	chainID := strconv.FormatUint(cfg.Chain.ID, 10)
	expected := ethrpc.ChainIdentity{ChainID: chainID}
	if cfg.Chain.GenesisHash != "" {
		hash, err := ethrpc.ParseHash(cfg.Chain.GenesisHash)
		if err != nil {
			return RPCBuild{}, err
		}
		expected.GenesisHash = hash
	}
	result := RPCBuild{Reports: make(map[string]ethrpc.CapabilityReport)}
	endpoints := make([]ethrpc.Endpoint, 0, len(cfg.RPC.Endpoints))
	var pending []ethrpc.Endpoint
	var firstHistoryUnavailable *ethrpc.HistoryUnavailableError
	options := ethrpc.ProbeOptions{
		Expected: &expected, StartBlock: cfg.Chain.StartBlock,
		Trace: cfg.Features.Trace, StateDiff: cfg.Features.StateDiff,
	}
	for _, item := range cfg.RPC.Endpoints {
		parsed, err := url.Parse(item.URL)
		if err != nil {
			// URL parser errors may echo credentials from user-info or query
			// parameters. Keep the endpoint name but never return the raw URL.
			return RPCBuild{}, fmt.Errorf("parse RPC endpoint %q: invalid URL", item.Name)
		}
		if parsed.Scheme == "ws" || parsed.Scheme == "wss" {
			result.WakeURLs = append(result.WakeURLs, item.URL)
			logger.InfoContext(ctx, "registered WebSocket wake endpoint", "rpc", item.Name)
			continue
		}
		transport := &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   20,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: cfg.RPC.RequestTimeout,
		}
		client, err := ethrpc.NewClient(ctx, item.URL, ethrpc.ClientOptions{
			HTTPClient:        &http.Client{Transport: transport, Timeout: cfg.RPC.RequestTimeout},
			RequestsPerSecond: item.MaxRequests,
		})
		if err != nil {
			return RPCBuild{}, fmt.Errorf("configure RPC endpoint %q: %w", item.Name, err)
		}
		endpoint := ethrpc.Endpoint{Name: item.Name, Client: client, Purposes: rpcPurposes(item.Purposes)}
		// A temporarily unavailable head must not silently reduce the set of
		// authorities required to withdraw a published branch.
		if endpoint.Supports(ethrpc.PurposeHead) {
			result.HeadNames = append(result.HeadNames, item.Name)
		}
		report, err := ethrpc.ProbeEndpoint(ctx, &endpoint, options)
		if err != nil {
			if ctx.Err() == nil && transientRPCProbe(err) {
				pending = append(pending, endpoint)
				logger.WarnContext(ctx, "RPC endpoint temporarily unavailable", "rpc", item.Name, "error_code", "rpc_transport_unavailable")
				continue
			}
			return RPCBuild{}, fmt.Errorf("probe RPC endpoint %q: %w", item.Name, err)
		}
		if expected.GenesisHash == (common.Hash{}) {
			expected.GenesisHash = report.GenesisHash
		}
		endpoint.Capabilities = report
		result.Reports[item.Name] = report
		if endpoint.Supports(ethrpc.PurposeHistory) &&
			report.Status(ethrpc.CapabilityHistoricalData) == ethrpc.AvailabilityUnavailable {
			delete(endpoint.Purposes, ethrpc.PurposeHistory)
			issue := report.HistoryUnavailable
			if issue == nil {
				issue = &ethrpc.HistoryUnavailableError{
					Kind:       ethrpc.HistoryUnavailableResult,
					StartBlock: cfg.Chain.StartBlock,
				}
			}
			if firstHistoryUnavailable == nil || issue.Kind == ethrpc.HistoryPrunedResult {
				copy := *issue
				firstHistoryUnavailable = &copy
			}
			logger.WarnContext(ctx, "disabled unavailable RPC history purpose",
				"rpc", item.Name,
				"error_code", string(issue.Kind),
				"start_block", cfg.Chain.StartBlock,
			)
		}
		if endpoint.Supports(ethrpc.PurposeMempool) &&
			report.Status(ethrpc.CapabilityTxPool) == ethrpc.AvailabilityUnavailable {
			delete(endpoint.Purposes, ethrpc.PurposeMempool)
			logger.WarnContext(ctx, "disabled unavailable RPC mempool purpose",
				"rpc", item.Name,
				"error_code", string(ethrpc.CapabilityTxPool),
			)
		}
		if hasEnabledRPCPurpose(endpoint.Purposes) {
			endpoints = append(endpoints, endpoint)
		}
		logger.InfoContext(ctx, "RPC endpoint verified",
			"rpc", item.Name,
			"chain_id", report.ChainID,
			"capabilities", ethrpc.SortedCapabilities(report),
			"warnings", len(report.Warnings),
		)
	}
	if len(endpoints) == 0 {
		if firstHistoryUnavailable != nil {
			return RPCBuild{}, fmt.Errorf(
				"no usable HTTP(S) RPC endpoint remains after history capability validation: %w",
				firstHistoryUnavailable,
			)
		}
		return RPCBuild{}, errors.New("no HTTP(S) RPC endpoint is configured for authoritative polling")
	}
	poolOptions := ethrpc.PoolOptions{}
	if len(observers) > 0 {
		poolOptions.Observer = observers[0]
	}
	pool, err := ethrpc.NewPool(endpoints, poolOptions)
	if err != nil {
		return RPCBuild{}, err
	}
	result.Pool = pool
	result.Identity = expected
	result.EndpointNum = len(endpoints)
	result.Recovery = &rpcRecovery{pool: pool, pending: pending, options: options, timeout: cfg.RPC.RequestTimeout, logger: logger}
	return result, nil
}

func hasEnabledRPCPurpose(purposes map[ethrpc.Purpose]bool) bool {
	for _, enabled := range purposes {
		if enabled {
			return true
		}
	}
	return false
}

func rpcPurposes(input []string) map[ethrpc.Purpose]bool {
	result := make(map[ethrpc.Purpose]bool)
	for _, purpose := range input {
		if purpose == "all" {
			result[ethrpc.PurposeHead] = true
			result[ethrpc.PurposeHistory] = true
			result[ethrpc.PurposeState] = true
			result[ethrpc.PurposeTrace] = true
			result[ethrpc.PurposeMempool] = true
			continue
		}
		result[ethrpc.Purpose(purpose)] = true
	}
	return result
}
