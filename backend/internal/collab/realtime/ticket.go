package realtime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"lingdong-api/internal/db"
)

// TicketTTL 是一次性实时连接票据的有效期。
const TicketTTL = 60 * time.Second

// TicketPayload 是票据绑定的身份与来源。
type TicketPayload struct {
	UserID    uint64 `json:"userId"`
	Origin    string `json:"origin,omitempty"`
	Kind      string `json:"kind,omitempty"` // web | desktop
	ExpiresAt int64  `json:"expiresAt"`
}

// TicketStore 是票据存取的抽象（Redis 用于多实例，内存用于单实例/测试）。
type TicketStore interface {
	Save(ticket string, payload TicketPayload, ttl time.Duration) error
	Consume(ticket string) (*TicketPayload, error)
}

func ticketKey(ticket string) string {
	sum := sha256.Sum256([]byte(ticket))
	return "canvas:ws:ticket:" + hex.EncodeToString(sum[:])
}

// MemoryTicketStore 是进程内票据存储（一次性消费）。
type MemoryTicketStore struct {
	mu   sync.Mutex
	data map[string]TicketPayload
}

func NewMemoryTicketStore() *MemoryTicketStore {
	return &MemoryTicketStore{data: make(map[string]TicketPayload)}
}

func (s *MemoryTicketStore) Save(ticket string, payload TicketPayload, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if payload.ExpiresAt == 0 {
		payload.ExpiresAt = time.Now().Add(ttl).Unix()
	}
	s.data[ticketKey(ticket)] = payload
	// 轻量清理过期票据，避免长期运行内存增长。
	now := time.Now().Unix()
	for k, v := range s.data {
		if v.ExpiresAt > 0 && v.ExpiresAt < now {
			delete(s.data, k)
		}
	}
	return nil
}

func (s *MemoryTicketStore) Consume(ticket string) (*TicketPayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := ticketKey(ticket)
	payload, ok := s.data[key]
	delete(s.data, key)
	if !ok {
		return nil, nil
	}
	if payload.ExpiresAt > 0 && time.Now().Unix() > payload.ExpiresAt {
		return nil, nil
	}
	return &payload, nil
}

// RedisTicketStore 把票据哈希存 Redis，并用 GETDEL 原子一次性消费。
type RedisTicketStore struct {
	rdb *redis.Client
}

func NewRedisTicketStore(rdb *redis.Client) *RedisTicketStore {
	return &RedisTicketStore{rdb: rdb}
}

func (s *RedisTicketStore) Save(ticket string, payload TicketPayload, ttl time.Duration) error {
	if s.rdb == nil {
		return ErrStoreUnavail
	}
	if payload.ExpiresAt == 0 {
		payload.ExpiresAt = time.Now().Add(ttl).Unix()
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.rdb.Set(ctx, ticketKey(ticket), raw, ttl).Err()
}

// consumeTicketScript 原子读取并删除票据（兼容不支持 GETDEL 的旧 Redis）。
const consumeTicketScript = `local v = redis.call('GET', KEYS[1])
if v then redis.call('DEL', KEYS[1]) end
return v`

func (s *RedisTicketStore) Consume(ticket string) (*TicketPayload, error) {
	if s.rdb == nil {
		return nil, ErrStoreUnavail
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	res, err := s.rdb.Eval(ctx, consumeTicketScript, []string{ticketKey(ticket)}).Result()
	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}
		return nil, err
	}
	text, _ := res.(string)
	if text == "" {
		return nil, nil
	}
	raw := []byte(text)
	var payload TicketPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil
	}
	if payload.ExpiresAt > 0 && time.Now().Unix() > payload.ExpiresAt {
		return nil, nil
	}
	return &payload, nil
}

// adaptiveTicketStore 在 Redis 可用时使用 Redis（多实例共享票据），
// 不可用或单次操作失败时回退进程内存（单实例降级，绝不把基础设施故障抛成 500）。
type adaptiveTicketStore struct {
	redis      *RedisTicketStore
	memory     *MemoryTicketStore
	redisReady func() bool
}

func newAdaptiveTicketStore(rdb *redis.Client, redisReady func() bool) TicketStore {
	if rdb == nil {
		return NewMemoryTicketStore()
	}
	return &adaptiveTicketStore{
		redis:      NewRedisTicketStore(rdb),
		memory:     NewMemoryTicketStore(),
		redisReady: redisReady,
	}
}

func (s *adaptiveTicketStore) Save(ticket string, payload TicketPayload, ttl time.Duration) error {
	if s.redisReady() {
		if err := s.redis.Save(ticket, payload, ttl); err == nil {
			return nil
		}
	}
	return s.memory.Save(ticket, payload, ttl)
}

func (s *adaptiveTicketStore) Consume(ticket string) (*TicketPayload, error) {
	if s.redisReady() {
		if payload, err := s.redis.Consume(ticket); err == nil && payload != nil {
			return payload, nil
		}
	}
	return s.memory.Consume(ticket)
}

// NewTicketStore 根据 Redis 是否可用选择实现；Redis 初始化失败时 db.RDB 仍非 nil
// （供健康探测恢复），不能只按指针判空，否则降级态会误走 Redis 导致票据 500。
func NewTicketStore(rdb *redis.Client) TicketStore {
	return newAdaptiveTicketStore(rdb, db.RedisReady)
}

func generateTicket() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
