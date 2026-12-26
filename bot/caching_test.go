package bot

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestCacheBot(t *testing.T, cacheDir, cacheFile string) *Bot {
	t.Helper()
	b, err := New(Config{
		CacheDir:  cacheDir,
		CacheFile: cacheFile,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	return b
}

func TestFriendCache_RoundTripAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	cacheFile := filepath.Join(dir, "nested", "friends.txt")
	b := newTestCacheBot(t, "", cacheFile)

	// Missing file should not return an error.
	if err := b.loadFriendCache(); err != nil {
		t.Fatalf("loadFriendCache on missing file: %v", err)
	}

	if err := b.addToFriendCache("alice", "1001"); err != nil {
		t.Fatalf("addToFriendCache(alice): %v", err)
	}
	if err := b.addToFriendCache("bob", "1002"); err != nil {
		t.Fatalf("addToFriendCache(bob): %v", err)
	}

	// Append a malformed line to ensure loader ignores it safely.
	f, err := os.OpenFile(cacheFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("opening CacheFile: %v", err)
	}
	_, _ = f.WriteString("malformed-line\n:emptyuser\nemptyid:\n")
	_ = f.Close()

	// Reload into a fresh Bot instance to verify disk persistence and instance isolation.
	reloaded := newTestCacheBot(t, "", cacheFile)
	if err := reloaded.loadFriendCache(); err != nil {
		t.Fatalf("loadFriendCache: %v", err)
	}

	if id, ok := reloaded.getUserIDFromFriendCache("alice"); !ok || id != "1001" {
		t.Errorf("alice = (%q, %v), want (1001, true)", id, ok)
	}
	if id, ok := reloaded.getUserIDFromFriendCache("bob"); !ok || id != "1002" {
		t.Errorf("bob = (%q, %v), want (1002, true)", id, ok)
	}
	if _, ok := reloaded.getUserIDFromFriendCache("malformed-line"); ok {
		t.Errorf("malformed line should not be loaded")
	}

	// Ensure no temporary files were left behind.
	entries, err := os.ReadDir(filepath.Dir(cacheFile))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "friends.txt" {
		t.Errorf("unexpected files in cache dir: %v", entries)
	}
}

func TestSkillTestCache_RoundTripIncludingLargeSingleLine(t *testing.T) {
	cacheDir := t.TempDir()
	b := newTestCacheBot(t, cacheDir, "")

	// Larger than bufio.Scanner's default 64KB token limit to verify os.ReadFile handles long minified HTML lines.
	largePayload := strings.Repeat(`"user", 1 2 3 4 5 10, 7 12, `, 4000)
	if err := b.addToSkillTestCache(1, largePayload); err != nil {
		t.Fatalf("addToSkillTestCache(1): %v", err)
	}
	if err := b.addToSkillTestCache(22, "level-22-content"); err != nil {
		t.Fatalf("addToSkillTestCache(22): %v", err)
	}

	reloaded := newTestCacheBot(t, cacheDir, "")
	if err := reloaded.loadSkillTestCaches(); err != nil {
		t.Fatalf("loadSkillTestCaches: %v", err)
	}

	got1, ok := reloaded.getLocalLeaderboard(1)
	if !ok || got1 != largePayload {
		t.Errorf("level 1 round-trip mismatch: ok=%v len=%d want=%d", ok, len(got1), len(largePayload))
	}
	got22, ok := reloaded.getLocalLeaderboard(22)
	if !ok || got22 != "level-22-content" {
		t.Errorf("level 22 = (%q, %v), want (level-22-content, true)", got22, ok)
	}
	if _, ok := reloaded.getLocalLeaderboard(2); ok {
		t.Errorf("expected level 2 to be absent")
	}
}

func TestCaches_ConcurrentAccessAndInstanceIsolation(t *testing.T) {
	dir := t.TempDir()
	b1 := newTestCacheBot(t, filepath.Join(dir, "leaderboards"), filepath.Join(dir, "friends.txt"))
	b2 := newTestCacheBot(t, "", "")

	var wg sync.WaitGroup
	for i := 1; i <= 10; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			user := fmt.Sprintf("user_%d", n)
			id := fmt.Sprintf("%d", 1000+n)
			if err := b1.addToFriendCache(user, id); err != nil {
				t.Errorf("addToFriendCache(%s): %v", user, err)
			}
			_, _ = b1.getUserIDFromFriendCache(user)
		}(i)

		go func(n int) {
			defer wg.Done()
			if err := b1.addToSkillTestCache(n, fmt.Sprintf("board_%d", n)); err != nil {
				t.Errorf("addToSkillTestCache(%d): %v", n, err)
			}
			_, _ = b1.getLocalLeaderboard(n)
		}(i)
	}
	wg.Wait()

	if _, found := b2.getUserIDFromFriendCache("user_1"); found {
		t.Errorf("separate Bot instance should not share friend cache state")
	}
	if _, found := b2.getLocalLeaderboard(1); found {
		t.Errorf("separate Bot instance should not share skill test cache state")
	}
}

func TestSkillTestCache_ConcurrentWritersAndReaders(t *testing.T) {
	cacheDir := t.TempDir()
	b := newTestCacheBot(t, cacheDir, "")

	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		if got := b.skillTestWriteMutex(lvl); got != &b.skillTestWriteMu[lvl] {
			t.Fatalf("skillTestWriteMutex(%d) did not return per-level mutex", lvl)
		}
	}
	for _, outOfRange := range []int{-1, 0, numSkillTestLevels + 1, 99} {
		if got := b.skillTestWriteMutex(outOfRange); got != &b.skillTestOverflowWriteMu {
			t.Fatalf("skillTestWriteMutex(%d) did not return overflow mutex", outOfRange)
		}
	}

	levels := make([]int, 0, numSkillTestLevels+2)
	levels = append(levels, 0)
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		levels = append(levels, lvl)
	}
	levels = append(levels, 99)

	const (
		writersPerLevel = 2
		iterations      = 4
		readerCount     = 8
	)

	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	for readerIdx := 0; readerIdx < readerCount; readerIdx++ {
		readerWG.Add(1)
		go func(id int) {
			defer readerWG.Done()
			for i := 0; ; i++ {
				select {
				case <-stopReaders:
					return
				default:
					lvl := levels[(id+i)%len(levels)]
					_, _ = b.getLocalLeaderboard(lvl)
					runtime.Gosched()
				}
			}
		}(readerIdx)
	}

	var writerWG sync.WaitGroup
	for _, lvl := range levels {
		for writerIdx := 0; writerIdx < writersPerLevel; writerIdx++ {
			writerWG.Add(1)
			go func(level, writer int) {
				defer writerWG.Done()
				for iter := 0; iter < iterations; iter++ {
					payload := fmt.Sprintf("level-%d-writer-%d-iter-%d", level, writer, iter)
					if err := b.addToSkillTestCache(level, payload); err != nil {
						t.Errorf("addToSkillTestCache(%d): %v", level, err)
					}
				}
			}(lvl, writerIdx)
		}
	}

	writerWG.Wait()
	close(stopReaders)
	readerWG.Wait()

	// Verify final memory and disk values match for all valid and out-of-range levels.
	for _, lvl := range levels {
		gotMem, found := b.getLocalLeaderboard(lvl)
		if !found {
			t.Fatalf("level %d missing from memory cache", lvl)
		}
		diskPath := filepath.Join(cacheDir, fmt.Sprintf("pop_%d.txt", lvl))
		diskBytes, err := os.ReadFile(diskPath)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", diskPath, err)
		}
		if string(diskBytes) != gotMem {
			t.Errorf("level %d disk mismatch: disk=%q mem=%q", lvl, string(diskBytes), gotMem)
		}
	}

	reloaded := newTestCacheBot(t, cacheDir, "")
	if err := reloaded.loadSkillTestCaches(); err != nil {
		t.Fatalf("loadSkillTestCaches: %v", err)
	}
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		want, _ := b.getLocalLeaderboard(lvl)
		got, found := reloaded.getLocalLeaderboard(lvl)
		if !found || got != want {
			t.Errorf("reloaded level %d = (%q, %v), want (%q, true)", lvl, got, found, want)
		}
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != len(levels) {
		t.Errorf("cacheDir entry count = %d, want %d", len(entries), len(levels))
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp.") {
			t.Errorf("temporary file remained in cacheDir: %s", entry.Name())
		}
	}
}

func TestFriendCache_ConcurrentWritersAndReaders(t *testing.T) {
	dir := t.TempDir()
	cacheFile := filepath.Join(dir, "friends.txt")
	b := newTestCacheBot(t, "", cacheFile)

	const (
		writerCount = 8
		iterations  = 5
		readerCount = 8
	)

	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	for readerIdx := 0; readerIdx < readerCount; readerIdx++ {
		readerWG.Add(1)
		go func(id int) {
			defer readerWG.Done()
			for i := 0; ; i++ {
				select {
				case <-stopReaders:
					return
				default:
					_, _ = b.getUserIDFromFriendCache("shared_user")
					_, _ = b.getUserIDFromFriendCache(fmt.Sprintf("user_%d_%d", (id+i)%writerCount, i%iterations))
					runtime.Gosched()
				}
			}
		}(readerIdx)
	}

	var writerWG sync.WaitGroup
	for writerIdx := 0; writerIdx < writerCount; writerIdx++ {
		writerWG.Add(1)
		go func(writer int) {
			defer writerWG.Done()
			for iter := 0; iter < iterations; iter++ {
				uniqueUser := fmt.Sprintf("user_%d_%d", writer, iter)
				uniqueID := fmt.Sprintf("%d", writer*1000+iter)
				if err := b.addToFriendCache(uniqueUser, uniqueID); err != nil {
					t.Errorf("addToFriendCache(%s): %v", uniqueUser, err)
				}
				sharedID := fmt.Sprintf("shared_%d_%d", writer, iter)
				if err := b.addToFriendCache("shared_user", sharedID); err != nil {
					t.Errorf("addToFriendCache(shared_user): %v", err)
				}
			}
		}(writerIdx)
	}

	writerWG.Wait()
	close(stopReaders)
	readerWG.Wait()

	reloaded := newTestCacheBot(t, "", cacheFile)
	if err := reloaded.loadFriendCache(); err != nil {
		t.Fatalf("loadFriendCache: %v", err)
	}

	for writerIdx := 0; writerIdx < writerCount; writerIdx++ {
		for iter := 0; iter < iterations; iter++ {
			user := fmt.Sprintf("user_%d_%d", writerIdx, iter)
			wantID := fmt.Sprintf("%d", writerIdx*1000+iter)
			if gotID, ok := b.getUserIDFromFriendCache(user); !ok || gotID != wantID {
				t.Errorf("memory %s = (%q, %v), want (%q, true)", user, gotID, ok, wantID)
			}
			if gotID, ok := reloaded.getUserIDFromFriendCache(user); !ok || gotID != wantID {
				t.Errorf("disk %s = (%q, %v), want (%q, true)", user, gotID, ok, wantID)
			}
		}
	}

	wantShared, ok := b.getUserIDFromFriendCache("shared_user")
	if !ok {
		t.Fatalf("shared_user missing from memory cache")
	}
	gotShared, ok := reloaded.getUserIDFromFriendCache("shared_user")
	if !ok || gotShared != wantShared {
		t.Errorf("disk shared_user = (%q, %v), want (%q, true)", gotShared, ok, wantShared)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "friends.txt" {
		t.Errorf("unexpected files in friend cache dir: %v", entries)
	}
}

func TestCaches_ZeroValueBot(t *testing.T) {
	t.Run("InMemory", func(t *testing.T) {
		b := &Bot{}

		if _, found := b.getUserIDFromFriendCache("alice"); found {
			t.Fatalf("zero-value Bot returned unexpected friend entry")
		}
		for _, lvl := range []int{0, 1, numSkillTestLevels, 99} {
			if _, found := b.getLocalLeaderboard(lvl); found {
				t.Fatalf("zero-value Bot returned unexpected leaderboard entry for level %d", lvl)
			}
		}
		if err := b.loadFriendCache(); err != nil {
			t.Fatalf("loadFriendCache on zero-value Bot: %v", err)
		}
		if err := b.loadSkillTestCaches(); err != nil {
			t.Fatalf("loadSkillTestCaches on zero-value Bot: %v", err)
		}

		levels := []int{0, 1, 2, numSkillTestLevels, 99}
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(2)
			go func(n int) {
				defer wg.Done()
				user := fmt.Sprintf("zero_user_%d", n)
				id := fmt.Sprintf("%d", 5000+n)
				if err := b.addToFriendCache(user, id); err != nil {
					t.Errorf("addToFriendCache(%s): %v", user, err)
				}
				_, _ = b.getUserIDFromFriendCache(user)
			}(i)

			go func(n int) {
				defer wg.Done()
				for _, lvl := range levels {
					if err := b.addToSkillTestCache(lvl, fmt.Sprintf("zero_board_%d_%d", lvl, n)); err != nil {
						t.Errorf("addToSkillTestCache(%d): %v", lvl, err)
					}
					_, _ = b.getLocalLeaderboard(lvl)
				}
			}(i)
		}
		wg.Wait()

		for i := 0; i < 8; i++ {
			user := fmt.Sprintf("zero_user_%d", i)
			wantID := fmt.Sprintf("%d", 5000+i)
			if gotID, ok := b.getUserIDFromFriendCache(user); !ok || gotID != wantID {
				t.Errorf("%s = (%q, %v), want (%q, true)", user, gotID, ok, wantID)
			}
		}
		for _, lvl := range levels {
			if _, ok := b.getLocalLeaderboard(lvl); !ok {
				t.Errorf("level %d missing from zero-value Bot cache", lvl)
			}
		}
	})

	t.Run("WithDiskPersistence", func(t *testing.T) {
		dir := t.TempDir()
		cacheDir := filepath.Join(dir, "leaderboards")
		cacheFile := filepath.Join(dir, "friends.txt")

		b := &Bot{
			cfg: Config{
				CacheDir:  cacheDir,
				CacheFile: cacheFile,
			},
		}

		if err := b.addToFriendCache("alice", "1001"); err != nil {
			t.Fatalf("addToFriendCache: %v", err)
		}
		for _, lvl := range []int{0, 1, numSkillTestLevels, 99} {
			if err := b.addToSkillTestCache(lvl, fmt.Sprintf("board-%d", lvl)); err != nil {
				t.Fatalf("addToSkillTestCache(%d): %v", lvl, err)
			}
		}

		reloaded := &Bot{
			cfg: Config{
				CacheDir:  cacheDir,
				CacheFile: cacheFile,
			},
		}
		if err := reloaded.loadFriendCache(); err != nil {
			t.Fatalf("loadFriendCache: %v", err)
		}
		if err := reloaded.loadSkillTestCaches(); err != nil {
			t.Fatalf("loadSkillTestCaches: %v", err)
		}
		if gotID, ok := reloaded.getUserIDFromFriendCache("alice"); !ok || gotID != "1001" {
			t.Errorf("reloaded alice = (%q, %v), want (1001, true)", gotID, ok)
		}
		for _, lvl := range []int{1, numSkillTestLevels} {
			want := fmt.Sprintf("board-%d", lvl)
			if got, ok := reloaded.getLocalLeaderboard(lvl); !ok || got != want {
				t.Errorf("reloaded level %d = (%q, %v), want (%q, true)", lvl, got, ok, want)
			}
		}
		for _, lvl := range []int{0, 99} {
			data, err := os.ReadFile(filepath.Join(cacheDir, fmt.Sprintf("pop_%d.txt", lvl)))
			if err != nil {
				t.Fatalf("ReadFile(pop_%d.txt): %v", lvl, err)
			}
			want := fmt.Sprintf("board-%d", lvl)
			if string(data) != want {
				t.Errorf("pop_%d.txt = %q, want %q", lvl, string(data), want)
			}
		}
	})
}

func assertDoesNotBlockWhileLocked(t *testing.T, mu *sync.Mutex, name string, fn func() error) {
	t.Helper()
	mu.Lock()
	done := make(chan error, 1)
	go func() {
		done <- fn()
	}()
	select {
	case err := <-done:
		mu.Unlock()
		if err != nil {
			t.Fatalf("%s returned error: %v", name, err)
		}
	case <-time.After(2 * time.Second):
		mu.Unlock()
		<-done
		t.Fatalf("%s blocked while write mutex was held", name)
	}
}

func TestCaches_ReadsAndLoadsIgnoreWriteMutexes(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "leaderboards")
	cacheFile := filepath.Join(dir, "friends.txt")
	b := newTestCacheBot(t, cacheDir, cacheFile)

	if err := b.addToFriendCache("alice", "1001"); err != nil {
		t.Fatalf("addToFriendCache: %v", err)
	}
	if err := b.addToSkillTestCache(1, "level-1"); err != nil {
		t.Fatalf("addToSkillTestCache(1): %v", err)
	}
	if err := b.addToSkillTestCache(0, "level-0"); err != nil {
		t.Fatalf("addToSkillTestCache(0): %v", err)
	}
	if err := b.addToSkillTestCache(99, "level-99"); err != nil {
		t.Fatalf("addToSkillTestCache(99): %v", err)
	}

	assertDoesNotBlockWhileLocked(t, &b.friendWriteMu, "getUserIDFromFriendCache", func() error {
		if id, ok := b.getUserIDFromFriendCache("alice"); !ok || id != "1001" {
			return fmt.Errorf("got (%q, %v), want (1001, true)", id, ok)
		}
		return nil
	})
	assertDoesNotBlockWhileLocked(t, &b.friendWriteMu, "loadFriendCache", func() error {
		return b.loadFriendCache()
	})

	assertDoesNotBlockWhileLocked(t, &b.skillTestWriteMu[1], "getLocalLeaderboard(1)", func() error {
		if got, ok := b.getLocalLeaderboard(1); !ok || got != "level-1" {
			return fmt.Errorf("got (%q, %v), want (level-1, true)", got, ok)
		}
		return nil
	})
	assertDoesNotBlockWhileLocked(t, &b.skillTestWriteMu[1], "loadSkillTestCaches", func() error {
		return b.loadSkillTestCaches()
	})
	assertDoesNotBlockWhileLocked(t, &b.skillTestWriteMu[1], "addToSkillTestCache(2)", func() error {
		return b.addToSkillTestCache(2, "level-2")
	})
	assertDoesNotBlockWhileLocked(t, &b.skillTestWriteMu[1], "addToSkillTestCache(0)", func() error {
		return b.addToSkillTestCache(0, "level-0-updated")
	})

	assertDoesNotBlockWhileLocked(t, &b.skillTestOverflowWriteMu, "getLocalLeaderboard(0)", func() error {
		if got, ok := b.getLocalLeaderboard(0); !ok || got != "level-0-updated" {
			return fmt.Errorf("got (%q, %v), want (level-0-updated, true)", got, ok)
		}
		return nil
	})
	assertDoesNotBlockWhileLocked(t, &b.skillTestOverflowWriteMu, "getLocalLeaderboard(99)", func() error {
		if got, ok := b.getLocalLeaderboard(99); !ok || got != "level-99" {
			return fmt.Errorf("got (%q, %v), want (level-99, true)", got, ok)
		}
		return nil
	})
	assertDoesNotBlockWhileLocked(t, &b.skillTestOverflowWriteMu, "loadSkillTestCaches", func() error {
		return b.loadSkillTestCaches()
	})
	assertDoesNotBlockWhileLocked(t, &b.skillTestOverflowWriteMu, "addToSkillTestCache(1)", func() error {
		return b.addToSkillTestCache(1, "level-1-updated")
	})
}

func TestWriteFileAtomic(t *testing.T) {
	t.Run("creates parent dir and uses base tmp name", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "nested")
		target := filepath.Join(dir, "pop_5.txt")
		var sawTemp bool
		err := writeFileAtomic(target, func(w io.Writer) error {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "pop_5.txt.tmp.") {
					sawTemp = true
				}
			}
			_, err = io.WriteString(w, "data")
			return err
		})
		if err != nil {
			t.Fatalf("writeFileAtomic() error = %v", err)
		}
		if !sawTemp {
			t.Error("expected temporary file with prefix pop_5.txt.tmp.")
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatalf("Stat(%s): %v", dir, err)
			}
			if info.Mode().Perm() != 0o700 {
				t.Errorf("dir perm = %o, want 700", info.Mode().Perm())
			}
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "data" {
			t.Errorf("ReadFile = (%q, %v), want (data, nil)", string(got), err)
		}
	})

	t.Run("removes temporary file when write fails", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "out.txt")
		boom := errors.New("write failed")
		err := writeFileAtomic(target, func(w io.Writer) error {
			_, _ = io.WriteString(w, "partial")
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("writeFileAtomic() error = %v, want %v", err, boom)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 0 {
			t.Errorf("expected empty dir after failure, got %v", entries)
		}
	})

	t.Run("cleanupStaleTempFiles removes pop txt tmp files", func(t *testing.T) {
		dir := t.TempDir()
		stale := filepath.Join(dir, "pop_5.txt.tmp.12345")
		if err := os.WriteFile(stale, []byte("orphan"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		b := newTestCacheBot(t, dir, "")
		b.cleanupStaleTempFiles()
		if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("Stat(%s) err = %v, want ErrNotExist", stale, err)
		}
	})
}
