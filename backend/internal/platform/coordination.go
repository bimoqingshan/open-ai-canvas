package platform

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"yingce/backend/internal/kernel"

	"github.com/redis/go-redis/v9"
)

type localRateEntry struct {
	started   time.Time
	expiresAt time.Time
	count     int
	limit     int
}

const (
	maxLocalRateEntries          = 4096
	maxLocalRateNamespaceEntries = 1024
	maxLocalAuxMapEntries        = 4096
)

const (
	MinChannelConcurrencyLimit     = 1
	MaxChannelConcurrencyLimit     = maxRuntimeConcurrency
	defaultChannelConcurrencyValue = 8
)

type channelSlotError struct {
	scope string
	limit int
	err   error
}

func (e channelSlotError) Error() string {
	if errors.Is(e.err, context.DeadlineExceeded) {
		return fmt.Sprintf("等待渠道并发槽位超时（渠道 %s，并发上限 %d）", e.scope, e.limit)
	}
	if errors.Is(e.err, context.Canceled) {
		return fmt.Sprintf("等待渠道并发槽位已取消（渠道 %s，并发上限 %d）", e.scope, e.limit)
	}
	return fmt.Sprintf("获取渠道并发配额失败（渠道 %s，并发上限 %d）：%v", e.scope, e.limit, e.err)
}

func (e channelSlotError) Unwrap() error { return e.err }

func ChannelSlotFailureDetails(err error) (string, string) {
	var slotErr channelSlotError
	if !errors.As(err, &slotErr) {
		return "", ""
	}
	if errors.Is(slotErr, context.DeadlineExceeded) {
		return "channel_concurrency_wait_timeout", slotErr.Error()
	}
	if errors.Is(slotErr, context.Canceled) {
		return "channel_concurrency_wait_cancelled", slotErr.Error()
	}
	return "channel_concurrency_unavailable", slotErr.Error()
}

type localCircuitEntry struct {
	failures  int
	windowEnd time.Time
	openUntil time.Time
}

type Coordinator struct {
	redis         *redis.Client
	rateRedis     *redis.Client
	instanceID    string
	localMu       sync.Mutex
	localRate     map[string]localRateEntry
	localSlots    map[string]map[string]time.Time
	localCircuits map[string]localCircuitEntry
	localBlocked  map[string]time.Time
}

var fixedWindowScript = redis.NewScript(`
local existing = tonumber(redis.call('GET', KEYS[1]) or '0')
if existing >= tonumber(ARGV[2]) then return existing + 1 end
local count = redis.call('INCR', KEYS[1])
if count == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return count
`)

var acquireSlotScript = redis.NewScript(`
local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local ttl_ms = tonumber(ARGV[1])
local expires_ms = now_ms + ttl_ms
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now_ms)
if redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[2]) then return 0 end
redis.call('ZADD', KEYS[1], expires_ms, ARGV[3])
local latest = redis.call('ZREVRANGE', KEYS[1], 0, 0, 'WITHSCORES')
redis.call('PEXPIRE', KEYS[1], math.max(tonumber(ARGV[4]), tonumber(latest[2]) - now_ms + 60000))
return 1
`)

func parseRedisOptions(redisURL, fallbackPassword string) (*redis.Options, error) {
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("REDIS_URL 无效：%w", err)
	}
	if options.Password == "" && fallbackPassword != "" {
		options.Password = fallbackPassword
	}
	return options, nil
}

func NewCoordinator(dialect string) (*Coordinator, error) {
	coordinator := &Coordinator{instanceID: kernel.NewID(), localRate: map[string]localRateEntry{}, localSlots: map[string]map[string]time.Time{}}
	redisURL := strings.TrimSpace(os.Getenv("REDIS_URL"))
	if redisURL == "" {
		if dialect == "postgres" {
			return coordinator, errors.New("PostgreSQL 多实例模式必须配置 REDIS_URL，用于限流、并发和熔断协调")
		}
		return coordinator, nil
	}
	options, err := parseRedisOptions(redisURL, os.Getenv("CANVAS_REDIS_PASSWORD"))
	if err != nil {
		return coordinator, err
	}
	// 协调写操作不透明重试；限流/并发失败必须及时向调用方返回，不能放大故障流量。
	options.MaxRetries = -1
	options.ContextTimeoutEnabled = true
	coordinator.redis = redis.NewClient(options)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := coordinator.redis.Ping(ctx).Err(); err != nil {
		return coordinator, fmt.Errorf("Redis 不可用：%w", err)
	}
	if rateRedisURL := strings.TrimSpace(os.Getenv("REDIS_RATE_URL")); rateRedisURL != "" && rateRedisURL != redisURL {
		rateOptions, rateErr := parseRedisOptions(rateRedisURL, os.Getenv("CANVAS_REDIS_PASSWORD"))
		if rateErr != nil {
			_ = coordinator.redis.Close()
			coordinator.redis = nil
			return coordinator, rateErr
		}
		rateOptions.MaxRetries = -1
		rateOptions.ContextTimeoutEnabled = true
		coordinator.rateRedis = redis.NewClient(rateOptions)
		if err := coordinator.rateRedis.Ping(ctx).Err(); err != nil {
			_ = coordinator.rateRedis.Close()
			_ = coordinator.redis.Close()
			coordinator.rateRedis = nil
			coordinator.redis = nil
			return coordinator, fmt.Errorf("限流 Redis 不可用：%w", err)
		}
	}
	return coordinator, nil
}

// NewCoordinatorWithRedis builds a coordinator around an already connected
// Redis client. The composition root normally uses NewCoordinator; this
// constructor keeps integration tests and embedded deployments from reaching
// into Coordinator's private state.
func NewCoordinatorWithRedis(client *redis.Client, instanceID string) *Coordinator {
	if strings.TrimSpace(instanceID) == "" {
		instanceID = kernel.NewID()
	}
	return &Coordinator{
		redis:      client,
		instanceID: instanceID,
		localRate:  map[string]localRateEntry{},
		localSlots: map[string]map[string]time.Time{},
	}
}

func (c *Coordinator) RateRedis() *redis.Client {
	if c == nil {
		return nil
	}
	if c.rateRedis != nil {
		return c.rateRedis
	}
	return c.redis
}

func (c *Coordinator) Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	rateClient := c.rateRedis
	if rateClient == nil {
		rateClient = c.redis
	}
	if rateClient != nil {
		count, err := fixedWindowScript.Run(ctx, rateClient, []string{"canvas:rate:" + key}, window.Milliseconds(), limit).Int64()
		if err != nil && strings.Contains(err.Error(), "OOM") {
			log.Printf("[coordinator] Redis OOM on rate limit key=%s, degrading to bounded local rate limiter: %v", key, err)
			return c.allowLocal(key, limit, window)
		}
		return count <= int64(limit), err
	}
	return c.allowLocal(key, limit, window)
}

func localRateNamespace(key string) string {
	if idx := strings.IndexByte(key, ':'); idx > 0 {
		return key[:idx]
	}
	return "default"
}

func (c *Coordinator) allowLocal(key string, limit int, window time.Duration) (bool, error) {
	c.localMu.Lock()
	defer c.localMu.Unlock()
	now := time.Now()
	ns := localRateNamespace(key)
	nsLimit := maxLocalRateNamespaceEntries
	if len(c.localRate) >= maxLocalRateEntries {
		for k, v := range c.localRate {
			if !v.expiresAt.IsZero() && !now.Before(v.expiresAt) {
				delete(c.localRate, k)
			}
		}
	}
	if _, exists := c.localRate[key]; !exists {
		nsCount := 0
		var victimKey string
		var earliest time.Time
		var nsVictimKey string
		var nsEarliest time.Time
		for k, v := range c.localRate {
			if !v.expiresAt.IsZero() && !now.Before(v.expiresAt) {
				delete(c.localRate, k)
				continue
			}
			sameNS := localRateNamespace(k) == ns
			if sameNS {
				nsCount++
			}
			if v.limit > 0 && v.count >= v.limit {
				continue
			}
			if sameNS && (nsVictimKey == "" || v.expiresAt.Before(nsEarliest)) {
				nsVictimKey = k
				nsEarliest = v.expiresAt
			}
			if victimKey == "" || v.expiresAt.Before(earliest) {
				victimKey = k
				earliest = v.expiresAt
			}
		}
		if nsCount >= nsLimit {
			if nsVictimKey != "" {
				delete(c.localRate, nsVictimKey)
			} else {
				return false, nil
			}
		} else if len(c.localRate) >= maxLocalRateEntries {
			// 优先从条目最多且非当前命名空间的桶淘汰未满阈值记录，避免单个高基数命名空间挤爆全局表。
			if nsVictimKey != "" && nsCount >= nsLimit/2 {
				delete(c.localRate, nsVictimKey)
			} else if largestVictim := largestNamespaceVictim(c.localRate, ns); largestVictim != "" {
				delete(c.localRate, largestVictim)
			} else if victimKey != "" {
				delete(c.localRate, victimKey)
			} else {
				return false, nil
			}
		}
	}
	entry := c.localRate[key]
	if entry.started.IsZero() || now.Sub(entry.started) >= window {
		c.localRate[key] = localRateEntry{started: now, expiresAt: now.Add(window), count: 1, limit: limit}
		return true, nil
	}
	entry.limit = limit
	if entry.count >= limit {
		c.localRate[key] = entry
		return false, nil
	}
	entry.count++
	c.localRate[key] = entry
	return true, nil
}

func largestNamespaceVictim(entries map[string]localRateEntry, excludeNS string) string {
	counts := map[string]int{}
	victims := map[string]string{}
	earliest := map[string]time.Time{}
	for k, v := range entries {
		ns := localRateNamespace(k)
		if ns == excludeNS {
			continue
		}
		counts[ns]++
		if v.limit > 0 && v.count >= v.limit {
			continue
		}
		if victims[ns] == "" || v.expiresAt.Before(earliest[ns]) {
			victims[ns] = k
			earliest[ns] = v.expiresAt
		}
	}
	bestNS := ""
	bestCount := 0
	for ns, count := range counts {
		if victims[ns] != "" && count > bestCount {
			bestNS = ns
			bestCount = count
		}
	}
	if bestNS == "" {
		return ""
	}
	return victims[bestNS]
}

var hasActiveSlotScript = redis.NewScript(`
local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now_ms)
return redis.call('ZCARD', KEYS[1])
`)

func (c *Coordinator) HasActiveSlot(ctx context.Context, scope string) (bool, error) {
	if c == nil || scope == "" {
		return false, nil
	}
	if c.redis == nil {
		c.localMu.Lock()
		defer c.localMu.Unlock()
		now := time.Now()
		slots := c.localSlots[scope]
		for token, expiresAt := range slots {
			if !expiresAt.After(now) {
				delete(slots, token)
			}
		}
		if len(slots) == 0 {
			delete(c.localSlots, scope)
		}
		return len(slots) > 0, nil
	}
	key := "canvas:slots:" + scope
	ctx, cancel := context.WithTimeout(ctx, CoordinationTimeout)
	defer cancel()
	count, err := hasActiveSlotScript.Run(ctx, c.redis, []string{key}).Int64()
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (c *Coordinator) Acquire(ctx context.Context, scope string, limit int, ttl time.Duration) (func(), bool, error) {
	lease, acquired, err := c.AcquireLease(ctx, scope, limit, ttl)
	if err != nil || !acquired {
		return nil, acquired, err
	}
	return lease.Release, true, nil
}

func (c *Coordinator) AcquireLease(ctx context.Context, scope string, limit int, ttl time.Duration) (*SlotLease, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if limit <= 0 || ttl <= 0 {
		return nil, false, errors.New("并发租约参数无效")
	}
	lease := &SlotLease{coordinator: c, scope: scope, token: c.instanceID + ":" + kernel.NewID(), ttl: ttl}
	if c.redis == nil {
		c.localMu.Lock()
		now := time.Now()
		slots := c.localSlots[scope]
		if slots == nil {
			slots = map[string]time.Time{}
			c.localSlots[scope] = slots
		}
		for token, expiresAt := range slots {
			if !expiresAt.After(now) {
				delete(slots, token)
			}
		}
		if len(slots) >= limit {
			c.localMu.Unlock()
			return nil, false, nil
		}
		slots[lease.token] = now.Add(ttl)
		c.localMu.Unlock()
		return lease, true, nil
	}
	// 使用 Redis 服务端 TIME 作为统一时钟源，消除多实例节点间时钟偏移导致的槽位过早过期或误拒。
	key := "canvas:slots:" + scope
	ctx, cancel := context.WithTimeout(ctx, CoordinationTimeout)
	defer cancel()
	ok, err := acquireSlotScript.Run(ctx, c.redis, []string{key}, ttl.Milliseconds(), limit, lease.token, (ttl + time.Minute).Milliseconds()).Int()
	if err != nil {
		// 客户端在超时/取消边界退出时，Redis Lua 脚本可能已经完成 ZADD；补一次异步有界 ZREM 防止槽位残留至 TTL 过期。
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			go func(client *redis.Client, slotKey, token string) {
				cleanCtx, cleanCancel := context.WithTimeout(context.Background(), CoordinationTimeout)
				defer cleanCancel()
				_ = client.ZRem(cleanCtx, slotKey, token).Err()
			}(c.redis, key, lease.token)
		}
		return nil, false, err
	}
	if ok != 1 {
		return nil, false, nil
	}
	return lease, true, nil
}

const CoordinationTimeout = 2 * time.Second

type SlotLease struct {
	coordinator *Coordinator
	scope       string
	token       string
	ttl         time.Duration
	once        sync.Once
}

var renewSlotScript = redis.NewScript(`
local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local expires = redis.call('ZSCORE', KEYS[1], ARGV[1])
if not expires or tonumber(expires) <= now_ms then return 0 end
local new_expires = now_ms + tonumber(ARGV[2])
redis.call('ZADD', KEYS[1], 'XX', new_expires, ARGV[1])
local latest = redis.call('ZREVRANGE', KEYS[1], 0, 0, 'WITHSCORES')
redis.call('PEXPIRE', KEYS[1], math.max(tonumber(ARGV[3]), tonumber(latest[2]) - now_ms + 60000))
return 1
`)

var ErrLeaseLost = errors.New("并发租约已失效")

func (l *SlotLease) Token() string {
	if l == nil {
		return ""
	}
	return l.token
}

func (l *SlotLease) Renew(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := l.coordinator
	if c.redis == nil {
		now := time.Now()
		c.localMu.Lock()
		defer c.localMu.Unlock()
		if !c.localSlots[l.scope][l.token].After(now) {
			return ErrLeaseLost
		}
		c.localSlots[l.scope][l.token] = now.Add(l.ttl)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, CoordinationTimeout)
	defer cancel()
	ok, err := renewSlotScript.Run(ctx, c.redis, []string{"canvas:slots:" + l.scope}, l.token, l.ttl.Milliseconds(), (l.ttl + time.Minute).Milliseconds()).Int()
	if err != nil {
		return err
	}
	if ok != 1 {
		return ErrLeaseLost
	}
	return nil
}

func (l *SlotLease) Release() {
	l.once.Do(func() {
		c := l.coordinator
		if c.redis == nil {
			c.localMu.Lock()
			defer c.localMu.Unlock()
			delete(c.localSlots[l.scope], l.token)
			if len(c.localSlots[l.scope]) == 0 {
				delete(c.localSlots, l.scope)
			}
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), CoordinationTimeout)
		defer cancel()
		if err := c.redis.ZRem(ctx, "canvas:slots:"+l.scope, l.token).Err(); err != nil {
			log.Printf("concurrency lease release failed: scope=%s error=%v", l.scope, err)
		}
	})
}

func (c *Coordinator) AcquireWithWait(ctx context.Context, scope string, limit int, ttl time.Duration) (func(), error) {
	lease, err := c.AcquireLeaseWithWait(ctx, scope, limit, ttl)
	if err != nil {
		return nil, err
	}
	return lease.Release, nil
}

func (c *Coordinator) AcquireLeaseWithWait(ctx context.Context, scope string, limit int, ttl time.Duration) (*SlotLease, error) {
	delay := 200 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, acquired, err := c.AcquireLease(ctx, scope, limit, ttl)
		if err != nil {
			return nil, err
		}
		if acquired {
			return release, nil
		}
		// 满载期间退避并错峰，避免每个等待者固定每秒五次同步争抢 Redis。
		wait := time.NewTimer(channelSlotRetryDelay(delay))
		select {
		case <-ctx.Done():
			wait.Stop()
			return nil, ctx.Err()
		case <-wait.C:
		}
		delay = min(delay*2, 2*time.Second)
	}
}

func channelSlotRetryDelay(delay time.Duration) time.Duration {
	// 上限 2s，下半窗口随机等待，保留首轮至少 100ms 的退让。
	return delay/2 + time.Duration(rand.Int64N(int64(delay/2)+1))
}

var recordChannelFailureScript = redis.NewScript(`
local count = redis.call('INCR', KEYS[1])
if count == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
if count >= tonumber(ARGV[2]) then
  redis.call('SET', KEYS[2], '1', 'PX', ARGV[3])
end
return count
`)

func (c *Coordinator) CircuitOpen(ctx context.Context, channelID string) (bool, error) {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return false, nil
	}
	if c.redis == nil {
		c.localMu.Lock()
		defer c.localMu.Unlock()
		entry, ok := c.localCircuits[channelID]
		return ok && time.Now().Before(entry.openUntil), nil
	}
	count, err := c.redis.Exists(ctx, "canvas:circuit:open:"+channelID).Result()
	return count > 0, err
}

func (c *Coordinator) RecordChannelResult(ctx context.Context, channelID string, failed bool, failureLimit int, openDuration time.Duration) {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return
	}
	if c.redis == nil {
		c.localMu.Lock()
		defer c.localMu.Unlock()
		if c.localCircuits == nil {
			c.localCircuits = map[string]localCircuitEntry{}
		}
		if !failed {
			delete(c.localCircuits, channelID)
			return
		}
		now := time.Now()
		if len(c.localCircuits) >= maxLocalAuxMapEntries {
			for k, v := range c.localCircuits {
				if !now.Before(v.windowEnd) && !now.Before(v.openUntil) {
					delete(c.localCircuits, k)
				}
			}
			if _, exists := c.localCircuits[channelID]; !exists && len(c.localCircuits) >= maxLocalAuxMapEntries {
				for k := range c.localCircuits {
					delete(c.localCircuits, k)
					break
				}
			}
		}
		entry := c.localCircuits[channelID]
		if entry.windowEnd.IsZero() || !now.Before(entry.windowEnd) {
			entry.failures = 0
			entry.windowEnd = now.Add(time.Minute)
		}
		entry.failures++
		if entry.failures >= failureLimit {
			entry.openUntil = now.Add(openDuration)
		}
		c.localCircuits[channelID] = entry
		return
	}
	failureKey := "canvas:circuit:failures:" + channelID
	openKey := "canvas:circuit:open:" + channelID
	if !failed {
		_ = c.redis.Del(ctx, failureKey, openKey).Err()
		return
	}
	_ = recordChannelFailureScript.Run(ctx, c.redis, []string{failureKey, openKey}, time.Minute.Milliseconds(), failureLimit, openDuration.Milliseconds()).Err()
}

const RouteCatalogVersionKey = "canvas:logical-model-route-catalog:version"

func (c *Coordinator) RouteCatalogVersion(ctx context.Context) (int64, error) {
	if c == nil || c.redis == nil {
		return 0, nil
	}
	value, err := c.redis.Get(ctx, RouteCatalogVersionKey).Int64()
	if err == redis.Nil {
		return 0, nil
	}
	return value, err
}

func (c *Coordinator) BumpRouteCatalogVersion(ctx context.Context) error {
	if c == nil || c.redis == nil {
		return nil
	}
	return c.redis.Incr(ctx, RouteCatalogVersionKey).Err()
}

func routeHealthKey(key string) string { return "canvas:logical-route-health:" + key }

func (c *Coordinator) RouteBlockedUntil(ctx context.Context, key string) (time.Time, error) {
	if c == nil {
		return time.Time{}, nil
	}
	if c.redis == nil {
		c.localMu.Lock()
		defer c.localMu.Unlock()
		until := c.localBlocked[key]
		if !until.After(time.Now()) {
			delete(c.localBlocked, key)
			return time.Time{}, nil
		}
		return until, nil
	}
	value, err := c.redis.Get(ctx, routeHealthKey(key)).Int64()
	if err == redis.Nil {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMilli(value), nil
}

func (c *Coordinator) RouteBlockedUntilBatch(ctx context.Context, keys []string) (map[string]time.Time, error) {
	result := make(map[string]time.Time, len(keys))
	if c == nil || len(keys) == 0 {
		return result, nil
	}
	unique := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, key)
	}
	if c.redis == nil {
		now := time.Now()
		c.localMu.Lock()
		defer c.localMu.Unlock()
		for _, key := range unique {
			until := c.localBlocked[key]
			if !until.After(now) {
				delete(c.localBlocked, key)
				continue
			}
			result[key] = until
		}
		return result, nil
	}
	redisKeys := make([]string, len(unique))
	for i, key := range unique {
		redisKeys[i] = routeHealthKey(key)
	}
	values, err := c.redis.MGet(ctx, redisKeys...).Result()
	if err != nil {
		return nil, err
	}
	for i, raw := range values {
		if raw == nil {
			continue
		}
		var millis int64
		switch v := raw.(type) {
		case string:
			millis, _ = strconv.ParseInt(v, 10, 64)
		case []byte:
			millis, _ = strconv.ParseInt(string(v), 10, 64)
		case int64:
			millis = v
		}
		if millis > 0 {
			result[unique[i]] = time.UnixMilli(millis)
		}
	}
	return result, nil
}

func (c *Coordinator) BlockRoute(ctx context.Context, key string, until time.Time) error {
	if c == nil {
		return nil
	}
	if c.redis == nil {
		c.localMu.Lock()
		defer c.localMu.Unlock()
		if c.localBlocked == nil {
			c.localBlocked = map[string]time.Time{}
		}
		now := time.Now()
		if !until.After(now) {
			delete(c.localBlocked, key)
			return nil
		}
		if len(c.localBlocked) >= maxLocalAuxMapEntries {
			for k, exp := range c.localBlocked {
				if !exp.After(now) {
					delete(c.localBlocked, k)
				}
			}
			if _, exists := c.localBlocked[key]; !exists && len(c.localBlocked) >= maxLocalAuxMapEntries {
				var earliestKey string
				var earliestExp time.Time
				for k, exp := range c.localBlocked {
					if earliestKey == "" || exp.Before(earliestExp) {
						earliestKey = k
						earliestExp = exp
					}
				}
				if earliestKey != "" {
					delete(c.localBlocked, earliestKey)
				}
			}
		}
		c.localBlocked[key] = until
		return nil
	}
	ttl := time.Until(until)
	if ttl <= 0 {
		return c.redis.Del(ctx, routeHealthKey(key)).Err()
	}
	return c.redis.Set(ctx, routeHealthKey(key), until.UnixMilli(), ttl).Err()
}

func envInt(key string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func defaultWorkerConcurrencyLimit() int {
	return envInt("CANVAS_WORKER_CONCURRENCY", defaultWorkerConcurrency)
}

func defaultChannelConcurrencyLimit() int {
	return envInt("CANVAS_CHANNEL_CONCURRENCY", defaultChannelConcurrencyValue)
}

func effectiveChannelConcurrencyLimit(configured int) int {
	if configured < MinChannelConcurrencyLimit || configured > MaxChannelConcurrencyLimit {
		return defaultChannelConcurrencyLimit()
	}
	return configured
}

func (s *Service) AcquireChannelSlot(ctx context.Context, channelID string, fallbackScope string, ttl time.Duration) (func(), int, error) {
	setting, err := s.RuntimeConcurrencySetting()
	limit := defaultChannelConcurrencyLimit()
	if err != nil {
		return nil, limit, channelSlotError{scope: kernel.FirstNonEmpty(strings.TrimSpace(channelID), strings.TrimSpace(fallbackScope), "unknown"), limit: limit, err: fmt.Errorf("读取全局并发配置失败：%w", err)}
	}
	limit = setting.ChannelConcurrency
	scope := strings.TrimSpace(channelID)
	if scope != "" {
		channelLimit, err := s.host.ChannelConcurrencyLimit(scope)
		if err != nil {
			return nil, limit, channelSlotError{scope: scope, limit: limit, err: fmt.Errorf("读取渠道并发配置失败：%w", err)}
		}
		if channelLimit > 0 {
			if channelLimit < MinChannelConcurrencyLimit || channelLimit > MaxChannelConcurrencyLimit {
				return nil, limit, channelSlotError{scope: scope, limit: limit, err: errors.New("渠道并发配置超出 1-999 范围")}
			}
			limit = channelLimit
		}
	} else {
		scope = strings.TrimSpace(fallbackScope)
	}
	if scope == "" {
		return nil, limit, channelSlotError{scope: "unknown", limit: limit, err: errors.New("渠道并发范围为空")}
	}
	if s.Coordinator == nil {
		return nil, limit, channelSlotError{scope: scope, limit: limit, err: errors.New("运行时协调器未初始化")}
	}
	release, err := s.Coordinator.AcquireWithWait(ctx, "channel:"+scope, limit, ttl)
	if err != nil {
		return nil, limit, channelSlotError{scope: scope, limit: limit, err: err}
	}
	return release, limit, nil
}

func (s *Service) Close() error {
	if s == nil || s.Coordinator == nil {
		return nil
	}
	var errs []error
	if s.Coordinator.rateRedis != nil && s.Coordinator.rateRedis != s.Coordinator.redis {
		if err := s.Coordinator.rateRedis.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.Coordinator.redis != nil {
		if err := s.Coordinator.redis.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) AllowRequest(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	if s.Coordinator == nil {
		return false, errors.New("运行时协调器未初始化")
	}
	return s.Coordinator.Allow(ctx, key, limit, window)
}

func (s *Service) RequestRetryAfter(ctx context.Context, key string, window time.Duration) time.Duration {
	if s == nil || s.Coordinator == nil {
		return window
	}
	return s.Coordinator.RateRetryAfter(ctx, key, window)
}

func (s *Service) AcquireCustomRelaySlot(ctx context.Context, userID string, limit int, ttl time.Duration) (func(), bool, error) {
	if s.Coordinator == nil {
		return nil, false, errors.New("运行时协调器未初始化")
	}
	return s.Coordinator.Acquire(ctx, "custom-relay:"+userID, limit, ttl)
}

func (c *Coordinator) HasRedis() bool {
	return c != nil && c.redis != nil
}

func (c *Coordinator) Redis() *redis.Client {
	if c == nil {
		return nil
	}
	return c.redis
}

func (c *Coordinator) LocalRateCount() int {
	if c == nil {
		return 0
	}
	c.localMu.Lock()
	defer c.localMu.Unlock()
	return len(c.localRate)
}

func (c *Coordinator) ClearLocalRate() int {
	if c == nil {
		return 0
	}
	c.localMu.Lock()
	defer c.localMu.Unlock()
	count := len(c.localRate)
	c.localRate = map[string]localRateEntry{}
	return count
}

func (c *Coordinator) RateRetryAfter(ctx context.Context, key string, window time.Duration) time.Duration {
	if c == nil {
		return window
	}
	rateClient := c.rateRedis
	if rateClient == nil {
		rateClient = c.redis
	}
	if rateClient != nil {
		ttl, err := rateClient.PTTL(ctx, "canvas:rate:"+key).Result()
		if err == nil && ttl > 0 {
			return ttl
		}
		return window
	}
	c.localMu.Lock()
	defer c.localMu.Unlock()
	if entry, ok := c.localRate[key]; ok {
		return max(time.Second, time.Until(entry.started.Add(window)))
	}
	return time.Second
}

func (c *Coordinator) GetValue(ctx context.Context, key string) (string, bool, error) {
	if c == nil || c.redis == nil || strings.TrimSpace(key) == "" {
		return "", false, nil
	}
	val, err := c.redis.Get(ctx, "canvas:kv:"+key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (c *Coordinator) SetValue(ctx context.Context, key, value string, ttl time.Duration) error {
	if c == nil || c.redis == nil || strings.TrimSpace(key) == "" {
		return nil
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return c.redis.Set(ctx, "canvas:kv:"+key, value, ttl).Err()
}

func (c *Coordinator) DeleteValue(ctx context.Context, key string) error {
	if c == nil || c.redis == nil || strings.TrimSpace(key) == "" {
		return nil
	}
	return c.redis.Del(ctx, "canvas:kv:"+key).Err()
}

func (s *Service) RecordChannelResult(ctx context.Context, channelID string, failed bool) error {
	policy, err := s.RuntimePolicy()
	if err != nil {
		return err
	}
	if s.Coordinator == nil {
		return errors.New("运行时协调器未初始化")
	}
	s.Coordinator.RecordChannelResult(ctx, channelID, failed, policy.Request.ChannelCircuitFailureCount, time.Duration(policy.Request.ChannelCircuitOpenSeconds)*time.Second)
	return nil
}
