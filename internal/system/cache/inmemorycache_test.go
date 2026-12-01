/*
 * Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
 *
 * Choreo Labs licenses this file to you under the Apache License,
 * Version 2.0 (the "License"); you may not use this file except
 * in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on an
 * "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
 * KIND, either express or implied.  See the License for the
 * specific language governing permissions and limitations
 * under the License.
 */

package cache

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wso2/identity-customer-data-service/internal/system/config"
	"github.com/wso2/identity-customer-data-service/internal/system/log"
)

func TestMain(m *testing.M) {
	_ = log.Init("error")
	m.Run()
}

func key(k string) CacheKey {
	return CacheKey{Key: k}
}

// set stores the value. The in-memory cache never fails.
func set(c *inMemoryCache[any], k string, value any) {
	_ = c.Set(context.Background(), key(k), value)
}

func found(c *inMemoryCache[any], k string) bool {
	_, ok := c.Get(context.Background(), key(k))
	return ok
}

func TestGetDropsAnExpiredEntry(t *testing.T) {
	c := newInMemoryCache[any]("test", 10*time.Millisecond, 10)
	set(c, "k", "v")

	if !found(c, "k") {
		t.Fatal("entry should be readable before it expires")
	}

	time.Sleep(20 * time.Millisecond)

	if found(c, "k") {
		t.Error("expired entry should not be readable")
	}
	if c.len() != 0 {
		t.Errorf("reading an expired entry should remove it; %d left", c.len())
	}
}

// TestTheSizeBoundsTheEntries guards against a cache keyed by something high-cardinality, an
// email address for example, that grows for the life of the process.
func TestTheSizeBoundsTheEntries(t *testing.T) {
	c := newInMemoryCache[any]("test", time.Hour, 100)

	for i := 0; i < 1000; i++ {
		set(c, fmt.Sprintf("value-%d@example.com", i), i)
	}

	if c.len() != 100 {
		t.Errorf("cache held %d entries, want the size 100", c.len())
	}
	if !found(c, "value-999@example.com") {
		t.Error("the newest entry should be present")
	}
	if found(c, "value-0@example.com") {
		t.Error("the oldest entry should be evicted")
	}
}

func TestAFullCacheEvictsTheLeastRecentlyUsedEntry(t *testing.T) {
	c := newInMemoryCache[any]("test", time.Hour, 2)
	set(c, "a", 1)
	set(c, "b", 2)

	found(c, "a") // a is now more recently used than b
	set(c, "c", 3)

	if !found(c, "a") || !found(c, "c") {
		t.Error("the recently used entries should be present")
	}
	if found(c, "b") {
		t.Error("the least recently used entry should be evicted")
	}
}

func TestUpdatingAKeyDoesNotEvict(t *testing.T) {
	c := newInMemoryCache[any]("test", time.Hour, 2)
	set(c, "a", 1)
	set(c, "b", 2)

	set(c, "a", 10)

	if c.len() != 2 || !found(c, "a") || !found(c, "b") {
		t.Errorf("an update must not evict an entry; %d left", c.len())
	}
}

func TestSetRefreshesExpiry(t *testing.T) {
	c := newInMemoryCache[any]("test", 40*time.Millisecond, 10)
	set(c, "k", "first")

	time.Sleep(25 * time.Millisecond)
	set(c, "k", "second")
	time.Sleep(25 * time.Millisecond)

	value, ok := c.Get(context.Background(), key("k"))
	if !ok {
		t.Fatal("re-setting a key should extend its life")
	}
	if value != "second" {
		t.Errorf("value = %v, want the refreshed one", value)
	}
}

func TestDeleteAndClear(t *testing.T) {
	c := newInMemoryCache[any]("test", time.Hour, 10)
	set(c, "a", 1)
	set(c, "b", 2)

	_ = c.Delete(context.Background(), key("a"))
	if found(c, "a") || c.len() != 1 {
		t.Errorf("delete should remove only its key; %d left", c.len())
	}

	_ = c.Clear(context.Background())
	if c.len() != 0 {
		t.Errorf("clear should remove every entry; %d left", c.len())
	}
	set(c, "c", 3)
	if !found(c, "c") {
		t.Error("the cache should work after a clear")
	}
}

func TestADisabledInMemoryCacheKeepsNothing(t *testing.T) {
	c := newDisabledInMemoryCache[any]("test")
	set(c, "k", "v")

	if c.IsEnabled() || found(c, "k") || c.len() != 0 {
		t.Error("a disabled cache must keep nothing")
	}
	_ = c.Delete(context.Background(), key("k"))
	_ = c.Clear(context.Background())
}

func TestConcurrentReadsAndWrites(t *testing.T) {
	c := newInMemoryCache[any]("test", 5*time.Millisecond, 100)
	done := make(chan struct{})

	for w := 0; w < 4; w++ {
		go func(w int) {
			for i := 0; i < 500; i++ {
				set(c, fmt.Sprintf("w%d-k%d", w, i), i)
				found(c, fmt.Sprintf("w%d-k%d", w, i/2))
				if i%100 == 0 {
					_ = c.Delete(context.Background(), key(fmt.Sprintf("w%d-k%d", w, i)))
				}
			}
			done <- struct{}{}
		}(w)
	}
	for w := 0; w < 4; w++ {
		<-done
	}
	if c.len() > 100 {
		t.Errorf("cache held %d entries, more than its size", c.len())
	}
}

func TestCacheDoesNotLogItsKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cdd.log")
	options := log.Options{Level: "DEBUG", Output: log.OutputOptions{File: log.FileOutput(path)}}
	if err := log.Configure(options); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Init("error") }()

	k := key("org-1|identity_attributes.email|person@example.com")
	cm := newManager(t, config.CacheConfig{})
	c := GetCache[int](cm, "test_log", 10*time.Millisecond)
	ctx := context.Background()
	c.Get(ctx, k)
	_ = c.Set(ctx, k, 1)
	c.Get(ctx, k)
	time.Sleep(20 * time.Millisecond)
	c.Get(ctx, k)
	_ = c.Delete(ctx, k)

	content, err := os.ReadFile(path) // #nosec G304 -- the test reads a file in its temporary directory.
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if strings.Contains(string(content), "person@example.com") {
		t.Errorf("the log has the cache key: %s", content)
	}
}
