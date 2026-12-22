package app

import (
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type clientRecord struct {
	count     int
	lastReset time.Time
}

// IPRateLimiter limits attempts per key, usually an IP address. With a store the
// counts live in the database, so they hold across server instances (serverless
// hosts run several at once); otherwise, and if the database fails, in memory.
type IPRateLimiter struct {
	store   *DBStore
	name    string
	mu      sync.Mutex
	records map[string]*clientRecord
	limit   int
	window  time.Duration
}

// NewIPRateLimiter creates a new rate limiter with the specified limit and time window.
func NewIPRateLimiter(limit int, window time.Duration) *IPRateLimiter {
	limiter := &IPRateLimiter{
		records: make(map[string]*clientRecord),
		limit:   limit,
		window:  window,
	}

	go func() {
		ticker := time.NewTicker(2 * time.Minute)
		for range ticker.C {
			limiter.cleanup()
		}
	}()

	return limiter
}

// NewSharedRateLimiter is a rate limiter whose counts are kept in the database.
// name separates its counts from those of other limiters.
func NewSharedRateLimiter(store *DBStore, name string, limit int, window time.Duration) *IPRateLimiter {
	rl := NewIPRateLimiter(limit, window)
	rl.store, rl.name = store, name
	return rl
}

// storeKey hashes the key so the table holds no readable addresses.
func (rl *IPRateLimiter) storeKey(key string) string {
	sum := sha256.Sum256([]byte(rl.name + "|" + key))
	return hex.EncodeToString(sum[:])
}

// Allow counts an attempt and reports whether the key is still within its limit.
func (rl *IPRateLimiter) Allow(ip string) bool {
	if rl.store != nil {
		count, err := rl.store.countAttempt(rl.storeKey(ip), rl.window)
		if err == nil {
			return count <= rl.limit
		}
		log.Printf("shared rate limit failed, using this server's own count: %v", err)
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	rec, exists := rl.records[ip]
	if !exists || now.Sub(rec.lastReset) > rl.window {
		rl.records[ip] = &clientRecord{count: 1, lastReset: now}
		return true
	}

	if rec.count >= rl.limit {
		return false
	}

	rec.count++
	return true
}

// Refund takes back one counted attempt, for attempts that turned out legitimate.
func (rl *IPRateLimiter) Refund(ip string) {
	if rl.store != nil {
		if _, err := rl.store.db.Exec("UPDATE rate_limits SET count = count - 1 WHERE key = ? AND count > 0", rl.storeKey(ip)); err != nil {
			log.Printf("rate limit refund failed: %v", err)
		}
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rec := rl.records[ip]; rec != nil && rec.count > 0 {
		rec.count--
	}
}

// countAttempt adds one attempt and returns the count in the current window. It
// is a single statement, so simultaneous requests can't slip past the limit.
func (s *DBStore) countAttempt(key string, window time.Duration) (int, error) {
	now := time.Now().UnixMilli()
	var count int
	err := s.db.QueryRow(`
		INSERT INTO rate_limits (key, count, reset_at) VALUES (?, 1, ?)
		ON CONFLICT(key) DO UPDATE SET
			count = CASE WHEN rate_limits.reset_at <= ? THEN 1 ELSE rate_limits.count + 1 END,
			reset_at = CASE WHEN rate_limits.reset_at <= ? THEN excluded.reset_at ELSE rate_limits.reset_at END
		RETURNING count`, key, now+window.Milliseconds(), now, now).Scan(&count)
	if err != nil {
		return 0, err
	}
	if count == 1 { // a new window is a cheap moment to drop finished ones
		if _, err := s.db.Exec("DELETE FROM rate_limits WHERE reset_at <= ?", now); err != nil {
			log.Printf("rate limit cleanup failed: %v", err)
		}
	}
	return count, nil
}

func (rl *IPRateLimiter) cleanup() {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	for ip, rec := range rl.records {
		if now.Sub(rec.lastReset) > rl.window*2 {
			delete(rl.records, ip)
		}
	}
}

// GetClientIP trusts forwarding headers only from explicitly configured proxies.
// Walk X-Forwarded-For from the nearest hop to avoid trusting a spoofed prefix.
func GetClientIP(r *http.Request) string {
	// On Vercel the peer is Vercel's own proxy, shared by all visitors. Vercel
	// overwrites X-Forwarded-For with the visitor's address, so it can't be faked:
	// https://vercel.com/docs/headers/request-headers
	if os.Getenv("VERCEL") == "1" {
		parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	trusted := func(ip net.IP) bool {
		for _, cidr := range strings.Split(os.Getenv("TRUSTED_PROXY_CIDRS"), ",") {
			_, network, err := net.ParseCIDR(strings.TrimSpace(cidr))
			if err == nil && network.Contains(ip) {
				return true
			}
		}
		return false
	}
	peer := net.ParseIP(host)
	if peer == nil || !trusted(peer) {
		return host
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			ip := net.ParseIP(strings.TrimSpace(parts[i]))
			if ip == nil {
				return host
			}
			if !trusted(ip) || i == 0 {
				return ip.String()
			}
		}
	}
	if ip := net.ParseIP(strings.TrimSpace(r.Header.Get("X-Real-IP"))); ip != nil {
		return ip.String()
	}
	return host
}
