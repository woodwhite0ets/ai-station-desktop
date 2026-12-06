package stack

import (
	"context"
	"sync"
	"time"
)

// DefaultStatusTTL 是 status 的缓存时长。status 要探测（PATH / systemctl / docker /
// 端口 / 一次 http 或命令判据），属于探测类接口，与 §10 的 /api/doctor 同为 10 秒。
// plan 是纯数据计算，不缓存。
const DefaultStatusTTL = 10 * time.Second

// Service 把「探测 + 10 秒缓存」打包给 HTTP 层用。
//
// 缓存键由调用方给（档位 id + 配方目录），所以换了 --stack / --recipes 不会读到
// 别人的结论。持锁探测：并发请求排队等第一轮结果，不会各自探一遍。
type Service struct {
	Detector *Detector
	TTL      time.Duration

	mu       sync.Mutex
	cached   *StatusReport
	cacheKey string
	cacheAt  time.Time
	probes   int
}

// NewService 装配探测器；d 为 nil 时用生产实现。
func NewService(d *Detector) *Service {
	if d == nil {
		d = NewDetector()
	}
	return &Service{Detector: d, TTL: DefaultStatusTTL}
}

// Status 返回一个档位的现状。同一 key 在 TTL 内直接回缓存，不再探测。
//
// 返回的 *StatusReport 是共享只读数据：调用方只读，不要改。
func (s *Service) Status(ctx context.Context, set *Set, stackID, key string) (*StatusReport, error) {
	ttl := s.TTL
	if ttl <= 0 {
		ttl = DefaultStatusTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != nil && s.cacheKey == key && time.Since(s.cacheAt) < ttl {
		return s.cached, nil
	}
	rep, err := set.StatusReport(ctx, stackID, s.Detector)
	if err != nil {
		return nil, err
	}
	s.cached, s.cacheKey, s.cacheAt = rep, key, time.Now()
	s.probes++
	return rep, nil
}

// ProbeCount 是真正跑过的探测轮数（缓存命中不算），给测试与排查用。
func (s *Service) ProbeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.probes
}
