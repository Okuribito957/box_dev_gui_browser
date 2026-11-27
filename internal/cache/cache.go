// Package cache 提供带 TTL 和权重上限的 LRU 缓存（设计文档 §8.2）。
//
// 文件夹列表按“条目数”计权重，总量上限 50,000 条；详情按“个数”计权重。
package cache

import (
	"container/list"
	"sync"
	"time"
)

// Cache 是并发安全的 LRU 缓存。
type Cache[V any] struct {
	mu        sync.Mutex
	maxWeight int
	ttl       time.Duration // 0 表示不过期
	now       func() time.Time
	order     *list.List // 队首是最近使用的
	entries   map[string]*list.Element
	weight    int
}

type entry[V any] struct {
	key      string
	value    V
	weight   int
	storedAt time.Time
}

// New 创建缓存。maxWeight 是全部条目的权重上限，ttl 为 0 表示不过期。
func New[V any](maxWeight int, ttl time.Duration) *Cache[V] {
	return &Cache[V]{
		maxWeight: maxWeight,
		ttl:       ttl,
		now:       time.Now,
		order:     list.New(),
		entries:   make(map[string]*list.Element),
	}
}

// Get 取出缓存值并标记为最近使用。已过期的条目视为不存在并被删除。
func (c *Cache[V]) Get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		var zero V
		return zero, false
	}
	e := el.Value.(*entry[V])
	if c.ttl > 0 && c.now().Sub(e.storedAt) >= c.ttl {
		c.remove(el)
		var zero V
		return zero, false
	}
	c.order.MoveToFront(el)
	return e.value, true
}

// Put 写入或更新条目，并重新开始计算它的有效期。
// 超出权重上限时从最久未使用的开始淘汰；刚写入的条目即使单独超限也会保留。
func (c *Cache[V]) Put(key string, value V, weight int) {
	if weight < 1 {
		weight = 1
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		e := el.Value.(*entry[V])
		c.weight += weight - e.weight
		e.value, e.weight, e.storedAt = value, weight, c.now()
		c.order.MoveToFront(el)
	} else {
		el := c.order.PushFront(&entry[V]{key: key, value: value, weight: weight, storedAt: c.now()})
		c.entries[key] = el
		c.weight += weight
	}
	for c.weight > c.maxWeight && c.order.Len() > 1 {
		c.remove(c.order.Back())
	}
}

// Delete 使某个条目失效（上传/删除后对相关文件夹调用）。
func (c *Cache[V]) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		c.remove(el)
	}
}

// Clear 清空缓存（切换连接时调用）。
func (c *Cache[V]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order.Init()
	c.entries = make(map[string]*list.Element)
	c.weight = 0
}

// Len 返回条目个数。
func (c *Cache[V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Weight 返回当前总权重。
func (c *Cache[V]) Weight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.weight
}

func (c *Cache[V]) remove(el *list.Element) {
	e := el.Value.(*entry[V])
	c.order.Remove(el)
	delete(c.entries, e.key)
	c.weight -= e.weight
}
