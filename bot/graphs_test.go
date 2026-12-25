package bot

import (
	"bytes"
	"errors"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

type recordedUpload struct {
	channelID string
	name      string
	data      []byte
}

type graphTestSender struct {
	mu         sync.Mutex
	uploads    []recordedUpload
	onFileSend func(channelID, name string, data []byte) error
}

func (s *graphTestSender) ChannelMessageSendComplex(channelID string, data *discordgo.MessageSend, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	return &discordgo.Message{ChannelID: channelID, Content: data.Content}, nil
}

func (s *graphTestSender) ChannelFileSend(channelID, name string, r io.Reader, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if s.onFileSend != nil {
		if err := s.onFileSend(channelID, name, data); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	s.uploads = append(s.uploads, recordedUpload{
		channelID: channelID,
		name:      name,
		data:      data,
	})
	s.mu.Unlock()
	return &discordgo.Message{ChannelID: channelID}, nil
}

func makeGraphTestStats(baseSeconds int) [23]Statistic {
	var stats [23]Statistic
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		stats[lvl] = Statistic{
			Correct: "10",
			Time:    strconv.Itoa(baseSeconds + lvl*5),
		}
	}
	return stats
}

func makeGraphTestMessage(channelID string) *discordgo.MessageCreate {
	return &discordgo.MessageCreate{
		Message: &discordgo.Message{
			ChannelID: channelID,
			Author:    &discordgo.User{ID: "user-1"},
		},
	}
}

func TestCreateAndSendGraph_Concurrent(t *testing.T) {
	histPath := filepath.Join(t.TempDir(), "nested", "histogram.png")
	b, err := New(Config{HistogramFile: histPath})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	type callerSpec struct {
		channelID string
		username  string
		fillType  FillType
		stats     [23]Statistic
	}
	fills := []FillType{FillStandard, FillWinner, FillLoser}
	const numCallers = 4
	callers := make([]callerSpec, numCallers)
	expectedByChannel := make(map[string][]byte, numCallers)
	for i := range numCallers {
		callers[i] = callerSpec{
			channelID: "chan-" + strconv.Itoa(i),
			username:  "player-" + strconv.Itoa(i),
			fillType:  fills[i%len(fills)],
			stats:     makeGraphTestStats((i + 1) * 20),
		}
		wantBytes, err := b.renderGraph(&callers[i].stats, callers[i].username, callers[i].fillType)
		if err != nil {
			t.Fatalf("renderGraph(%s): %v", callers[i].username, err)
		}
		expectedByChannel[callers[i].channelID] = wantBytes
	}

	// Hold every upload until all callers enter ChannelFileSend.
	// This verifies that ChannelFileSend runs outside graphMu.
	var entered atomic.Int32
	allEntered := make(chan struct{})
	sender := &graphTestSender{
		onFileSend: func(channelID, name string, data []byte) error {
			if entered.Add(1) == numCallers {
				close(allEntered)
			}
			select {
			case <-allEntered:
				return nil
			case <-time.After(15 * time.Second):
				return errors.New("timed out waiting for concurrent uploads; graphMu may still be held")
			}
		},
	}

	var wg sync.WaitGroup
	errs := make([]error, numCallers)
	for i, caller := range callers {
		wg.Add(1)
		go func(idx int, spec callerSpec) {
			defer wg.Done()
			statsCopy := spec.stats
			errs[idx] = b.createAndSendGraph(&statsCopy, spec.username, spec.fillType, makeGraphTestMessage(spec.channelID), sender)
		}(i, caller)
	}
	wg.Wait()

	for i, callErr := range errs {
		if callErr != nil {
			t.Fatalf("caller %d createAndSendGraph failed: %v", i, callErr)
		}
	}

	if len(sender.uploads) != numCallers {
		t.Fatalf("got %d uploads, want %d", len(sender.uploads), numCallers)
	}

	seenPayloads := make(map[string]bool, numCallers)
	for _, up := range sender.uploads {
		if up.name != "histogram.png" {
			t.Errorf("upload filename = %q, want %q", up.name, "histogram.png")
		}
		if _, err := png.Decode(bytes.NewReader(up.data)); err != nil {
			t.Errorf("upload for %s is not a valid PNG: %v", up.channelID, err)
		}
		want := expectedByChannel[up.channelID]
		if !bytes.Equal(up.data, want) {
			t.Errorf("upload payload for %s does not match expected user histogram (got %d bytes, want %d bytes)",
				up.channelID, len(up.data), len(want))
		}
		seenPayloads[string(up.data)] = true
	}
	if len(seenPayloads) != numCallers {
		t.Errorf("got %d distinct upload payloads, want %d", len(seenPayloads), numCallers)
	}

	diskBytes, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatalf("reading HistogramFile: %v", err)
	}
	if _, err := png.Decode(bytes.NewReader(diskBytes)); err != nil {
		t.Fatalf("HistogramFile on disk is not a valid PNG: %v", err)
	}
	matchedDisk := false
	for _, want := range expectedByChannel {
		if bytes.Equal(diskBytes, want) {
			matchedDisk = true
			break
		}
	}
	if !matchedDisk {
		t.Errorf("HistogramFile on disk does not match any caller's rendered histogram")
	}

	entries, err := os.ReadDir(filepath.Dir(histPath))
	if err != nil {
		t.Fatalf("reading HistogramFile directory: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "histogram.png" {
		t.Errorf("expected only histogram.png in directory, got %d entries", len(entries))
	}
}

func TestCreateAndSendGraph_EmptyHistogramFile(t *testing.T) {
	workDir := t.TempDir()
	t.Chdir(workDir)

	b, err := New(Config{HistogramFile: ""})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	stats := makeGraphTestStats(10)
	sender := &graphTestSender{}
	if err := b.createAndSendGraph(&stats, "alice", FillStandard, makeGraphTestMessage("chan-1"), sender); err == nil {
		t.Fatalf("expected error for empty HistogramFile, got nil")
	}

	if len(sender.uploads) != 0 {
		t.Errorf("expected 0 uploads, got %d", len(sender.uploads))
	}
	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected no files created, found %d entries", len(entries))
	}
}

func TestCreateAndSendGraph_CreatesParentDirAndRespectsExtension(t *testing.T) {
	t.Run("uppercase PNG in nested missing directory", func(t *testing.T) {
		parentDir := filepath.Join(t.TempDir(), "nested", "deep")
		histPath := filepath.Join(parentDir, "custom.PNG")
		b, err := New(Config{HistogramFile: histPath})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		stats := makeGraphTestStats(15)
		sender := &graphTestSender{}
		if err := b.createAndSendGraph(&stats, "alice", FillWinner, makeGraphTestMessage("chan-1"), sender); err != nil {
			t.Fatalf("createAndSendGraph: %v", err)
		}

		if len(sender.uploads) != 1 {
			t.Fatalf("got %d uploads, want 1", len(sender.uploads))
		}
		if sender.uploads[0].name != "custom.PNG" {
			t.Errorf("upload name = %q, want %q", sender.uploads[0].name, "custom.PNG")
		}

		diskBytes, err := os.ReadFile(histPath)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(diskBytes, sender.uploads[0].data) {
			t.Errorf("disk bytes do not match uploaded bytes")
		}
		if _, err := png.Decode(bytes.NewReader(diskBytes)); err != nil {
			t.Errorf("output is not a valid PNG: %v", err)
		}

		entries, err := os.ReadDir(parentDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "custom.PNG" {
			t.Errorf("expected only custom.PNG in %s, got %d entries", parentDir, len(entries))
		}
	})

	t.Run("SVG extension renders SVG instead of PNG", func(t *testing.T) {
		histPath := filepath.Join(t.TempDir(), "plots", "chart.svg")
		b, err := New(Config{HistogramFile: histPath})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		stats := makeGraphTestStats(25)
		sender := &graphTestSender{}
		if err := b.createAndSendGraph(&stats, "bob", FillLoser, makeGraphTestMessage("chan-2"), sender); err != nil {
			t.Fatalf("createAndSendGraph: %v", err)
		}

		if len(sender.uploads) != 1 || sender.uploads[0].name != "chart.svg" {
			t.Fatalf("unexpected uploads: %+v", sender.uploads)
		}
		if !strings.Contains(string(sender.uploads[0].data), "<svg") {
			t.Errorf("expected SVG payload, got prefix %q", string(sender.uploads[0].data[:min(32, len(sender.uploads[0].data))]))
		}
		diskBytes, err := os.ReadFile(histPath)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(diskBytes, sender.uploads[0].data) {
			t.Errorf("disk SVG bytes do not match uploaded bytes")
		}
	})

	t.Run("bare filename in current directory writes atomically", func(t *testing.T) {
		workDir := t.TempDir()
		t.Chdir(workDir)

		b, err := New(Config{HistogramFile: "histogram.svg"})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		stats := makeGraphTestStats(30)
		sender := &graphTestSender{}
		if err := b.createAndSendGraph(&stats, "carol", FillStandard, makeGraphTestMessage("chan-3"), sender); err != nil {
			t.Fatalf("createAndSendGraph: %v", err)
		}

		if len(sender.uploads) != 1 || sender.uploads[0].name != "histogram.svg" {
			t.Fatalf("unexpected uploads: %+v", sender.uploads)
		}
		entries, err := os.ReadDir(workDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "histogram.svg" {
			t.Errorf("expected only histogram.svg in %s, got %d entries", workDir, len(entries))
		}
	})
}

func TestCreateAndSendGraph_WriteErrorAbortsBeforeSend(t *testing.T) {
	t.Run("parent path is a regular file", func(t *testing.T) {
		tmpDir := t.TempDir()
		blocker := filepath.Join(tmpDir, "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		b, err := New(Config{HistogramFile: filepath.Join(blocker, "histogram.png")})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		stats := makeGraphTestStats(10)
		sender := &graphTestSender{}
		if err := b.createAndSendGraph(&stats, "alice", FillStandard, makeGraphTestMessage("chan-1"), sender); err == nil {
			t.Fatalf("expected write error, got nil")
		}
		if len(sender.uploads) != 0 {
			t.Errorf("expected ChannelFileSend not to be called on write error, got %d uploads", len(sender.uploads))
		}
	})

	t.Run("target path is a directory cleans up temp file", func(t *testing.T) {
		tmpDir := t.TempDir()
		targetDir := filepath.Join(tmpDir, "histogram.png")
		if err := os.Mkdir(targetDir, 0o755); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}

		b, err := New(Config{HistogramFile: targetDir})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		stats := makeGraphTestStats(10)
		sender := &graphTestSender{}
		if err := b.createAndSendGraph(&stats, "alice", FillStandard, makeGraphTestMessage("chan-1"), sender); err == nil {
			t.Fatalf("expected rename error, got nil")
		}
		if len(sender.uploads) != 0 {
			t.Errorf("expected ChannelFileSend not to be called on rename error, got %d uploads", len(sender.uploads))
		}

		entries, err := os.ReadDir(tmpDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "histogram.png" {
			t.Errorf("expected temporary file to be cleaned up, found %d entries", len(entries))
		}
	})
}

func TestCreateAndSendGraph_InvalidExtension(t *testing.T) {
	tests := []struct {
		name     string
		filename string
	}{
		{name: "unsupported extension", filename: "histogram.bmp"},
		{name: "missing extension", filename: "histogram"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parentDir := filepath.Join(t.TempDir(), "should-not-exist")
			histPath := filepath.Join(parentDir, tc.filename)
			b, err := New(Config{HistogramFile: histPath})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}

			stats := makeGraphTestStats(10)
			sender := &graphTestSender{}
			if err := b.createAndSendGraph(&stats, "alice", FillStandard, makeGraphTestMessage("chan-1"), sender); err == nil {
				t.Fatalf("expected error for %q, got nil", tc.filename)
			}
			if len(sender.uploads) != 0 {
				t.Errorf("expected 0 uploads, got %d", len(sender.uploads))
			}
			if _, err := os.Stat(histPath); !os.IsNotExist(err) {
				t.Errorf("expected %s not to exist, stat err = %v", histPath, err)
			}
			if _, err := os.Stat(parentDir); !os.IsNotExist(err) {
				t.Errorf("expected parent directory %s not to be created, stat err = %v", parentDir, err)
			}
		})
	}
}

func TestCreateAndSendGraph_SendError(t *testing.T) {
	histPath := filepath.Join(t.TempDir(), "histogram.png")
	b, err := New(Config{HistogramFile: histPath})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	wantErr := errors.New("discord upload failed")
	sender := &graphTestSender{
		onFileSend: func(channelID, name string, data []byte) error {
			return wantErr
		},
	}

	stats := makeGraphTestStats(10)
	err = b.createAndSendGraph(&stats, "alice", FillStandard, makeGraphTestMessage("chan-1"), sender)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	diskBytes, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatalf("expected HistogramFile to be written before send error: %v", err)
	}
	if _, err := png.Decode(bytes.NewReader(diskBytes)); err != nil {
		t.Errorf("written HistogramFile is not a valid PNG: %v", err)
	}
}
