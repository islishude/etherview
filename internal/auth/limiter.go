package auth

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultAnonymousBucketLimit     = 16_384
	defaultAuthenticatedBucketLimit = 65_536
	defaultAnonymousBucketTTL       = 10 * time.Minute
	defaultAuthenticatedBucketTTL   = 10 * time.Minute
	maxForwardedForBytes            = 4 << 10
	maxForwardedForHops             = 32
)

type Limit struct {
	Rate  int
	Burst int
}

type Limiter interface {
	Allow(context.Context, string, Limit) (bool, time.Duration)
}

type RateObserver interface {
	RecordRateLimit(string)
}

type MemoryLimiter struct {
	mu                       sync.Mutex
	anonymous, authenticated bucketGroup
	now                      func() time.Time
}

type bucketGroup struct {
	buckets map[string]*list.Element
	order   list.List
	maximum int
	ttl     time.Duration
}

type bucket struct {
	key           string
	tokens        float64
	last, expires time.Time
}

func NewMemoryLimiter(now func() time.Time) *MemoryLimiter {
	if now == nil {
		now = time.Now
	}
	return &MemoryLimiter{
		anonymous:     bucketGroup{buckets: make(map[string]*list.Element), maximum: defaultAnonymousBucketLimit, ttl: defaultAnonymousBucketTTL},
		authenticated: bucketGroup{buckets: make(map[string]*list.Element), maximum: defaultAuthenticatedBucketLimit, ttl: defaultAuthenticatedBucketTTL},
		now:           now,
	}
}

func (l *MemoryLimiter) Allow(_ context.Context, key string, limit Limit) (bool, time.Duration) {
	if limit.Rate <= 0 || limit.Burst <= 0 {
		return false, time.Second
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.anonymous.expire(now)
	l.authenticated.expire(now)
	group := &l.authenticated
	if strings.HasPrefix(key, "anonymous:") {
		group = &l.anonymous
	}
	var state *bucket
	if element := group.buckets[key]; element != nil {
		group.order.MoveToBack(element)
		state = element.Value.(*bucket)
	} else {
		if len(group.buckets) >= group.maximum {
			oldest := group.order.Front().Value.(*bucket)
			return false, oldest.expires.Sub(now)
		}
		state = &bucket{key: key, tokens: float64(limit.Burst), last: now}
		group.buckets[key] = group.order.PushBack(state)
	}
	// Evicting a bucket before it fully refills would reset its quota.
	state.expires = now.Add(max(group.ttl, limit.refillTime()))
	state.tokens = math.Min(float64(limit.Burst), state.tokens)
	elapsed := now.Sub(state.last).Seconds()
	if elapsed > 0 {
		state.tokens = math.Min(float64(limit.Burst), state.tokens+elapsed*float64(limit.Rate))
		state.last = now
	}
	if state.tokens >= 1 {
		state.tokens--
		return true, 0
	}
	retry := time.Duration(math.Ceil((1-state.tokens)/float64(limit.Rate)*1000)) * time.Millisecond
	return false, retry
}

func (group *bucketGroup) expire(now time.Time) {
	for front := group.order.Front(); front != nil; front = group.order.Front() {
		state := front.Value.(*bucket)
		if now.Before(state.expires) {
			return
		}
		delete(group.buckets, state.key)
		group.order.Remove(front)
	}
}

func (limit Limit) refillTime() time.Duration {
	fullRefillNanos := math.Ceil(
		float64(limit.Burst) * float64(time.Second) / float64(limit.Rate),
	)
	fullRefill := time.Duration(math.MaxInt64)
	if fullRefillNanos < float64(math.MaxInt64) {
		fullRefill = time.Duration(fullRefillNanos)
	}
	return fullRefill
}

// TrustedProxySet contains only canonical IP addresses and masked CIDR
// prefixes. Its zero value trusts no peer.
type TrustedProxySet struct {
	prefixes []netip.Prefix
}

// NewTrustedProxySet parses a trusted reverse-proxy allowlist. Hostnames,
// zones, IPv4-mapped IPv6 addresses, and non-canonical spellings are rejected
// so configuration and request identity have one stable representation.
func NewTrustedProxySet(values []string) (TrustedProxySet, error) {
	set := TrustedProxySet{prefixes: make([]netip.Prefix, 0, len(values))}
	for index, value := range values {
		prefix, err := canonicalTrustedProxy(value)
		if err != nil {
			return TrustedProxySet{}, fmt.Errorf("trusted proxy entry %d is invalid", index)
		}
		set.prefixes = append(set.prefixes, prefix)
	}
	return set, nil
}

func canonicalTrustedProxy(value string) (netip.Prefix, error) {
	if value == "" || strings.TrimSpace(value) != value {
		return netip.Prefix{}, errors.New("trusted proxy is not canonical")
	}
	if address, err := netip.ParseAddr(value); err == nil {
		if address.Zone() != "" || address.Is4In6() || address.String() != value {
			return netip.Prefix{}, errors.New("trusted proxy address is not canonical")
		}
		return netip.PrefixFrom(address, address.BitLen()), nil
	}
	prefix, err := netip.ParsePrefix(value)
	if err != nil || prefix.Addr().Zone() != "" || prefix.Addr().Is4In6() ||
		prefix != prefix.Masked() || prefix.String() != value {
		return netip.Prefix{}, errors.New("trusted proxy prefix is not canonical")
	}
	return prefix, nil
}

func (set TrustedProxySet) contains(address netip.Addr) bool {
	if !address.IsValid() || address.Zone() != "" {
		return false
	}
	address = address.Unmap()
	for _, prefix := range set.prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

type RateMiddleware struct {
	Ingress        Limit
	Limiter        Limiter
	Anonymous      Limit
	Observer       RateObserver
	TrustedProxies TrustedProxySet
}

func (m RateMiddleware) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity := IdentityFrom(r.Context())
		key := "anonymous:" + m.TrustedProxies.ClientIdentity(r)
		limit := m.Anonymous
		if identity.Authenticated {
			key = "key:" + identity.Prefix
			limit = Limit{Rate: identity.Rate, Burst: identity.Burst}
		}
		if !m.allow(w, r, key, limit) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WrapWithAuthentication bounds credential parsing and writer lookups before
// authentication, then applies the independent anonymous or authenticated quota.
func (m RateMiddleware) WrapWithAuthentication(manager Manager, next http.Handler) http.Handler {
	authenticated := manager.Middleware(false, m.Wrap(next))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.allow(w, r, "anonymous:ingress:"+m.TrustedProxies.ClientIdentity(r), m.Ingress) {
			return
		}
		authenticated.ServeHTTP(w, r)
	})
}

func (m RateMiddleware) allow(w http.ResponseWriter, r *http.Request, key string, limit Limit) bool {
	allowed, retry := m.Limiter.Allow(r.Context(), key, limit)
	if m.Observer != nil {
		decision := "allowed"
		if !allowed {
			decision = "rejected"
		}
		m.Observer.RecordRateLimit(decision)
	}
	if !allowed {
		seconds := max(int(math.Ceil(retry.Seconds())), 1)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeAuthError(w, r, http.StatusTooManyRequests, "rate_limit_exceeded")
		return false
	}
	return true
}

// ClientIdentity resolves one bounded, trusted-proxy-aware client IP.
func (set TrustedProxySet) ClientIdentity(request *http.Request) string {
	directAddress, validDirect := parseDirectPeer(request.RemoteAddr)
	if !validDirect {
		if host, _, err := net.SplitHostPort(request.RemoteAddr); err == nil {
			return host
		}
		return request.RemoteAddr
	}
	if !set.contains(directAddress) {
		return directAddress.String()
	}
	forwarded, ok := parseForwardedFor(request.Header.Values("X-Forwarded-For"))
	if !ok || len(forwarded) == 0 {
		return directAddress.String()
	}
	for _, f := range slices.Backward(forwarded) {
		if !set.contains(f) {
			return f.String()
		}
	}
	return forwarded[0].String()
}

func parseForwardedFor(values []string) ([]netip.Addr, bool) {
	if len(values) == 0 {
		return nil, true
	}
	totalBytes := 0
	addresses := make([]netip.Addr, 0, min(len(values), maxForwardedForHops))
	for _, value := range values {
		totalBytes += len(value)
		if totalBytes > maxForwardedForBytes {
			return nil, false
		}
		for raw := range strings.SplitSeq(value, ",") {
			if len(addresses) >= maxForwardedForHops {
				return nil, false
			}
			raw = strings.TrimSpace(raw)
			address, err := netip.ParseAddr(raw)
			if err != nil || address.Zone() != "" {
				return nil, false
			}
			addresses = append(addresses, address.Unmap())
		}
	}
	return addresses, len(addresses) > 0
}

func parseDirectPeer(remote string) (netip.Addr, bool) {
	if addressPort, err := netip.ParseAddrPort(remote); err == nil && addressPort.Addr().Zone() == "" {
		return addressPort.Addr().Unmap(), true
	}
	if address, err := netip.ParseAddr(remote); err == nil && address.Zone() == "" {
		return address.Unmap(), true
	}
	return netip.Addr{}, false
}
