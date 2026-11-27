package cache

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestGetPutDelete(t *testing.T) {
	c := New[string](10, 0)
	if _, ok := c.Get("a"); ok {
		t.Fatal("空缓存不应命中")
	}
	c.Put("a", "1", 1)
	if v, ok := c.Get("a"); !ok || v != "1" {
		t.Fatalf("got %q %v", v, ok)
	}
	c.Put("a", "2", 3) // 更新值和权重
	if v, _ := c.Get("a"); v != "2" || c.Weight() != 3 || c.Len() != 1 {
		t.Fatalf("更新后不对: %q weight=%d len=%d", v, c.Weight(), c.Len())
	}
	c.Delete("a")
	c.Delete("missing")
	if _, ok := c.Get("a"); ok || c.Weight() != 0 {
		t.Fatal("删除后不应命中，权重应归零")
	}
}

func TestTTL(t *testing.T) {
	c := New[int](10, 60*time.Second)
	clock := time.Unix(1000, 0)
	c.now = func() time.Time { return clock }

	c.Put("k", 1, 1)
	clock = clock.Add(59 * time.Second)
	if _, ok := c.Get("k"); !ok {
		t.Fatal("59 秒时应仍有效")
	}
	clock = clock.Add(time.Second)
	if _, ok := c.Get("k"); ok {
		t.Fatal("60 秒时应已过期")
	}
	if c.Len() != 0 || c.Weight() != 0 {
		t.Fatal("过期条目应被删除")
	}

	// Get 不延长有效期；Put 重新计时
	c.Put("k", 1, 1)
	clock = clock.Add(40 * time.Second)
	c.Get("k")
	c.Put("k", 2, 1)
	clock = clock.Add(40 * time.Second)
	if v, ok := c.Get("k"); !ok || v != 2 {
		t.Fatal("Put 后应重新计时")
	}
}

func TestLRUEvictionByWeight(t *testing.T) {
	c := New[string](10, 0)
	c.Put("a", "a", 4)
	c.Put("b", "b", 4)
	c.Get("a")         // a 变为最近使用
	c.Put("c", "c", 4) // 总权重 12 > 10：淘汰最久未使用的 b
	if _, ok := c.Get("b"); ok {
		t.Fatal("b 应被淘汰")
	}
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a 最近使用过，不应被淘汰")
	}
	if _, ok := c.Get("c"); !ok {
		t.Fatal("c 刚写入，不应被淘汰")
	}
	if c.Weight() != 8 {
		t.Fatalf("权重应为 8，实际 %d", c.Weight())
	}
}

func TestOversizedEntryIsKept(t *testing.T) {
	c := New[string](10, 0)
	c.Put("small", "s", 2)
	c.Put("huge", "h", 50) // 单独就超限：淘汰其他的，但保留自己
	if _, ok := c.Get("huge"); !ok {
		t.Fatal("刚写入的超大条目应保留")
	}
	if _, ok := c.Get("small"); ok {
		t.Fatal("其他条目应被淘汰")
	}
}

func TestGrowingEntryTriggersEviction(t *testing.T) {
	// 模拟一个文件夹分页加载：每加载一页就用更大的权重重新 Put
	c := New[int](10, 0)
	c.Put("other", 0, 5)
	c.Put("loading", 1, 3)
	c.Put("loading", 2, 6) // 5 + 6 = 11 > 10：淘汰 other
	if _, ok := c.Get("other"); ok {
		t.Fatal("other 应被淘汰")
	}
	if c.Weight() != 6 {
		t.Fatalf("权重应为 6，实际 %d", c.Weight())
	}
}

func TestClear(t *testing.T) {
	c := New[int](10, 0)
	c.Put("a", 1, 1)
	c.Put("b", 2, 1)
	c.Clear()
	if c.Len() != 0 || c.Weight() != 0 {
		t.Fatal("Clear 后应为空")
	}
	c.Put("a", 3, 1)
	if v, ok := c.Get("a"); !ok || v != 3 {
		t.Fatal("Clear 后应可继续使用")
	}
}

func TestConcurrentAccess(t *testing.T) {
	c := New[int](100, time.Minute)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				k := fmt.Sprint((g*31 + i) % 40)
				c.Put(k, i, 1+i%7)
				c.Get(k)
				if i%50 == 0 {
					c.Delete(k)
				}
			}
		}()
	}
	wg.Wait()
	if c.Weight() > 100 && c.Len() > 1 {
		t.Fatalf("权重超限: %d", c.Weight())
	}
}
