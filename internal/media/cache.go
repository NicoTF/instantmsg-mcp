// Package media implements the on-disk LRU cache for downloaded media.
package media

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Metadata describes one cached media object. It is stored next to the bytes
// as JSON so the gateway can label a cache hit without contacting the
// connector.
type Metadata struct {
	MediaID   string `json:"media_id"`
	MIMEType  string `json:"mime_type,omitempty"`
	FileName  string `json:"file_name,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// Cache is a size-bounded LRU cache on a writable volume. Keys are hashed, so
// a client-controlled media id can never escape the cache directory.
type Cache struct {
	dir      string
	maxBytes int64

	mu sync.Mutex
}

// New opens or creates a cache directory and enforces maxBytes by evicting the
// least recently used files.
func New(dir string, maxBytes int64) (*Cache, error) {
	if dir == "" {
		return nil, errors.New("media cache: directory is required")
	}
	if maxBytes <= 0 {
		return nil, errors.New("media cache: size limit must be positive")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("media cache: create directory: %w", err)
	}
	cache := &Cache{dir: dir, maxBytes: maxBytes}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.evictLocked()
	return cache, nil
}

// Dir returns the cache directory.
func (c *Cache) Dir() string {
	if c == nil {
		return ""
	}
	return c.dir
}

// MaxBytes returns the configured size limit.
func (c *Cache) MaxBytes() int64 {
	if c == nil {
		return 0
	}
	return c.maxBytes
}

// Get returns the cached bytes and metadata. A miss, including a concurrent
// eviction, reports found=false.
func (c *Cache) Get(key string) ([]byte, Metadata, bool, error) {
	if c == nil {
		return nil, Metadata{}, false, nil
	}
	binPath, metaPath, err := c.paths(key)
	if err != nil {
		return nil, Metadata{}, false, err
	}
	data, err := os.ReadFile(binPath) //nolint:gosec // path is a SHA-256 hash inside the cache dir
	if errors.Is(err, os.ErrNotExist) {
		return nil, Metadata{}, false, nil
	}
	if err != nil {
		return nil, Metadata{}, false, fmt.Errorf("media cache: read: %w", err)
	}
	meta := Metadata{MediaID: key, SizeBytes: int64(len(data))}
	if raw, err := os.ReadFile(metaPath); err == nil { //nolint:gosec // hashed path
		_ = json.Unmarshal(raw, &meta)
	}
	now := time.Now()
	_ = os.Chtimes(binPath, now, now)
	return data, meta, true, nil
}

// Put stores one media object and evicts old entries. It is a no-op for an
// object larger than the whole cache.
func (c *Cache) Put(key string, meta Metadata, data []byte) error {
	if c == nil {
		return nil
	}
	if int64(len(data)) > c.maxBytes {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	binPath, metaPath, err := c.paths(key)
	if err != nil {
		return err
	}
	if meta.MediaID == "" {
		meta.MediaID = key
	}
	meta.SizeBytes = int64(len(data))
	if err := writeAtomic(binPath, data); err != nil {
		return fmt.Errorf("media cache: write bytes: %w", err)
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("media cache: encode metadata: %w", err)
	}
	if err := writeAtomic(metaPath, encoded); err != nil {
		return fmt.Errorf("media cache: write metadata: %w", err)
	}

	c.evictLocked()
	return nil
}

// paths returns the hashed byte and metadata paths for key.
func (c *Cache) paths(key string) (string, string, error) {
	if key == "" {
		return "", "", errors.New("media cache: empty key")
	}
	sum := sha256.Sum256([]byte(key))
	name := hex.EncodeToString(sum[:])
	return filepath.Join(c.dir, name+".bin"), filepath.Join(c.dir, name+".json"), nil
}

type cacheEntry struct {
	binPath  string
	metaPath string
	size     int64
	modified time.Time
}

// evictLocked removes the oldest entries until the cache is under its limit.
// The caller must hold c.mu.
func (c *Cache) evictLocked() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	cacheEntries := make([]cacheEntry, 0, len(entries))
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".bin" {
			continue
		}
		binPath := filepath.Join(c.dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		total += info.Size()
		metaPath := binPath[:len(binPath)-len(".bin")] + ".json"
		cacheEntries = append(cacheEntries, cacheEntry{
			binPath:  binPath,
			metaPath: metaPath,
			size:     info.Size(),
			modified: info.ModTime(),
		})
	}
	if total <= c.maxBytes {
		return
	}
	sort.Slice(cacheEntries, func(i, j int) bool {
		return cacheEntries[i].modified.Before(cacheEntries[j].modified)
	})
	for _, entry := range cacheEntries {
		if total <= c.maxBytes {
			return
		}
		if err := os.Remove(entry.binPath); err == nil {
			total -= entry.size
		}
		_ = os.Remove(entry.metaPath)
	}
}

// writeAtomic writes data to path through a temporary file in the same
// directory, so readers never observe a partial file.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tempPath := file.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, path)
}
