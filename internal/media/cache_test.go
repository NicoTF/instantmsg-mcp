package media_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/NicoTF/instantmsg-mcp/internal/media"
)

func TestCachePutGet(t *testing.T) {
	dir := t.TempDir()
	cache, err := media.New(dir, 1<<20)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	data := []byte("hello media")
	meta := media.Metadata{MediaID: "wa:main:chat#1#media", MIMEType: "image/png", FileName: "a.png"}
	if err := cache.Put(meta.MediaID, meta, data); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, gotMeta, found, err := cache.Get(meta.MediaID)
	if err != nil || !found {
		t.Fatalf("Get: found=%v err=%v", found, err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("bytes = %q, want %q", got, data)
	}
	if gotMeta.MIMEType != "image/png" || gotMeta.FileName != "a.png" || gotMeta.SizeBytes != int64(len(data)) {
		t.Fatalf("metadata = %+v", gotMeta)
	}
	if _, _, found, _ := cache.Get("missing"); found {
		t.Fatal("missing key reported found")
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "escape")); err == nil {
		t.Fatal("cache created files outside its directory")
	}
}

func TestCacheEvictsLeastRecentlyUsed(t *testing.T) {
	dir := t.TempDir()
	cache, err := media.New(dir, 300)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for i := 0; i < 3; i++ {
		key := fmt.Sprintf("media-%d", i)
		if err := cache.Put(key, media.Metadata{MediaID: key}, bytes.Repeat([]byte{byte(i)}, 100)); err != nil {
			t.Fatalf("Put %s: %v", key, err)
		}
	}
	// Touch the oldest entry so the second one is evicted first.
	if _, _, found, err := cache.Get("media-0"); err != nil || !found {
		t.Fatalf("touch media-0: found=%v err=%v", found, err)
	}
	if err := cache.Put("media-3", media.Metadata{MediaID: "media-3"}, bytes.Repeat([]byte{3}, 100)); err != nil {
		t.Fatalf("Put media-3: %v", err)
	}
	_, _, found, _ := cache.Get("media-1")
	if found {
		t.Fatal("least recently used media-1 was not evicted")
	}
	if _, _, found, _ := cache.Get("media-0"); !found {
		t.Fatal("recently touched media-0 was evicted")
	}
}

func TestCacheSkipsOversizedAndReopens(t *testing.T) {
	dir := t.TempDir()
	cache, err := media.New(dir, 50)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := cache.Put("large", media.Metadata{MediaID: "large"}, bytes.Repeat([]byte{1}, 51)); err != nil {
		t.Fatalf("Put large: %v", err)
	}
	if _, _, found, _ := cache.Get("large"); found {
		t.Fatal("oversized object was cached")
	}
	if err := cache.Put("small", media.Metadata{MediaID: "small", MIMEType: "image/png"}, []byte("ok")); err != nil {
		t.Fatalf("Put small: %v", err)
	}
	reopened, err := media.New(dir, 50)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, meta, found, err := reopened.Get("small")
	if err != nil || !found || string(got) != "ok" || meta.MIMEType != "image/png" {
		t.Fatalf("reopened Get: %q %+v found=%v err=%v", got, meta, found, err)
	}
}

func TestCacheConcurrentAccess(t *testing.T) {
	dir := t.TempDir()
	cache, err := media.New(dir, 64<<10)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func(worker int) {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 50; j++ {
				key := fmt.Sprintf("w%d-%d", worker, j)
				_ = cache.Put(key, media.Metadata{MediaID: key}, []byte(key))
				_, _, _, _ = cache.Get(key)
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}

func TestCacheEmptyDirectoryRejected(t *testing.T) {
	if _, err := media.New("", 1); err == nil {
		t.Fatal("New with empty directory succeeded")
	}
}
