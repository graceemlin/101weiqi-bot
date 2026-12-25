package bot

import (
	"bytes"
	"errors"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func makeGraphTestStats(baseSeconds int) [numSkillTestLevels + 1]Statistic {
	var stats [numSkillTestLevels + 1]Statistic
	for lvl := 1; lvl <= numSkillTestLevels; lvl++ {
		stats[lvl] = Statistic{
			Correct: "10",
			Time:    strconv.Itoa(baseSeconds + lvl*5),
		}
	}
	return stats
}

func TestRenderAndSaveGraph_Concurrent(t *testing.T) {
	histPath := filepath.Join(t.TempDir(), "nested", "histogram.png")
	b, err := New(Config{HistogramFile: histPath})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	type callerSpec struct {
		username string
		fillType FillType
		stats    [numSkillTestLevels + 1]Statistic
	}
	fills := []FillType{FillStandard, FillWinner, FillLoser}
	const numCallers = 4
	callers := make([]callerSpec, numCallers)
	expected := make([][]byte, numCallers)
	for i := range numCallers {
		callers[i] = callerSpec{
			username: "player-" + strconv.Itoa(i),
			fillType: fills[i%len(fills)],
			stats:    makeGraphTestStats((i + 1) * 20),
		}
		wantBytes, err := b.renderGraph(&callers[i].stats, callers[i].username, callers[i].fillType)
		if err != nil {
			t.Fatalf("renderGraph(%s): %v", callers[i].username, err)
		}
		expected[i] = wantBytes
	}

	var wg sync.WaitGroup
	gotBytes := make([][]byte, numCallers)
	errs := make([]error, numCallers)
	for i, caller := range callers {
		wg.Add(1)
		go func(idx int, spec callerSpec) {
			defer wg.Done()
			statsCopy := spec.stats
			gotBytes[idx], errs[idx] = b.renderAndSaveGraph(&statsCopy, spec.username, spec.fillType)
		}(i, caller)
	}
	wg.Wait()

	for i, callErr := range errs {
		if callErr != nil {
			t.Fatalf("caller %d renderAndSaveGraph failed: %v", i, callErr)
		}
		if !bytes.Equal(gotBytes[i], expected[i]) {
			t.Errorf("caller %d bytes mismatch (got %d, want %d)", i, len(gotBytes[i]), len(expected[i]))
		}
		if _, err := png.Decode(bytes.NewReader(gotBytes[i])); err != nil {
			t.Errorf("caller %d output is not a valid PNG: %v", i, err)
		}
	}

	diskBytes, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatalf("reading HistogramFile: %v", err)
	}
	matchedDisk := false
	for _, want := range expected {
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

func TestRenderAndSaveGraph_EmptyHistogramFile(t *testing.T) {
	workDir := t.TempDir()
	t.Chdir(workDir)

	b, err := New(Config{HistogramFile: ""})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	stats := makeGraphTestStats(10)
	imgBytes, err := b.renderAndSaveGraph(&stats, "alice", FillStandard)
	if err != nil {
		t.Fatalf("renderAndSaveGraph with empty HistogramFile failed: %v", err)
	}
	if _, err := png.Decode(bytes.NewReader(imgBytes)); err != nil {
		t.Errorf("rendered payload is not a valid PNG: %v", err)
	}
	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected no files written to disk, found %d entries", len(entries))
	}
}

func TestRenderAndSaveGraph_CreatesParentDirAndRespectsExtension(t *testing.T) {
	t.Run("uppercase PNG in nested missing directory", func(t *testing.T) {
		parentDir := filepath.Join(t.TempDir(), "nested", "deep")
		histPath := filepath.Join(parentDir, "custom.PNG")
		b, err := New(Config{HistogramFile: histPath})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		stats := makeGraphTestStats(15)
		imgBytes, err := b.renderAndSaveGraph(&stats, "alice", FillWinner)
		if err != nil {
			t.Fatalf("renderAndSaveGraph: %v", err)
		}
		diskBytes, err := os.ReadFile(histPath)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(diskBytes, imgBytes) {
			t.Errorf("disk bytes do not match rendered bytes")
		}
		if _, err := png.Decode(bytes.NewReader(diskBytes)); err != nil {
			t.Errorf("output is not a valid PNG: %v", err)
		}
	})

	t.Run("SVG extension renders SVG instead of PNG", func(t *testing.T) {
		histPath := filepath.Join(t.TempDir(), "plots", "chart.svg")
		b, err := New(Config{HistogramFile: histPath})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}

		stats := makeGraphTestStats(25)
		imgBytes, err := b.renderAndSaveGraph(&stats, "bob", FillLoser)
		if err != nil {
			t.Fatalf("renderAndSaveGraph: %v", err)
		}
		if !strings.Contains(string(imgBytes), "<svg") {
			t.Errorf("expected SVG payload, got prefix %q", string(imgBytes[:min(32, len(imgBytes))]))
		}
		diskBytes, err := os.ReadFile(histPath)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(diskBytes, imgBytes) {
			t.Errorf("disk SVG bytes do not match rendered bytes")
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
		if _, err := b.renderAndSaveGraph(&stats, "carol", FillStandard); err != nil {
			t.Fatalf("renderAndSaveGraph: %v", err)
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

func TestRenderAndSaveGraph_WriteErrorsAndInvalidExtension(t *testing.T) {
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
		if err := b.writeHistogramFile([]byte("png")); err == nil {
			t.Fatalf("expected direct writeHistogramFile error, got nil")
		}
		imgBytes, err := b.renderAndSaveGraph(&stats, "alice", FillStandard)
		if err != nil {
			t.Fatalf("renderAndSaveGraph() error = %v, want nil when disk write fails", err)
		}
		if _, err := png.Decode(bytes.NewReader(imgBytes)); err != nil {
			t.Errorf("returned bytes are not valid PNG: %v", err)
		}
	})

	t.Run("target path is a directory cleans up temp file and still returns PNG", func(t *testing.T) {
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
		if err := b.writeHistogramFile([]byte("png")); err == nil {
			t.Fatalf("expected direct writeHistogramFile rename error, got nil")
		}
		imgBytes, err := b.renderAndSaveGraph(&stats, "alice", FillStandard)
		if err != nil {
			t.Fatalf("renderAndSaveGraph() error = %v, want nil when rename fails", err)
		}
		if _, err := png.Decode(bytes.NewReader(imgBytes)); err != nil {
			t.Errorf("returned bytes are not valid PNG: %v", err)
		}
		entries, err := os.ReadDir(tmpDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 || entries[0].Name() != "histogram.png" {
			t.Errorf("expected temporary file to be cleaned up, found %d entries", len(entries))
		}
	})

	for _, tc := range []struct {
		name     string
		filename string
	}{
		{name: "unsupported extension", filename: "histogram.bmp"},
		{name: "missing extension", filename: "histogram"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parentDir := filepath.Join(t.TempDir(), "should-not-exist")
			histPath := filepath.Join(parentDir, tc.filename)
			b, err := New(Config{HistogramFile: histPath})
			if err != nil {
				t.Fatalf("New(): %v", err)
			}
			stats := makeGraphTestStats(10)
			if _, err := b.renderAndSaveGraph(&stats, "alice", FillStandard); err == nil {
				t.Fatalf("expected error for %q, got nil", tc.filename)
			}
			if _, err := os.Stat(parentDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected parent directory %s not to be created, stat err = %v", parentDir, err)
			}
		})
	}
}

func TestCompletionTimeTicks_BoundsAndEdgeCases(t *testing.T) {
	t.Run("normal range keeps 45s steps", func(t *testing.T) {
		ticks := completionTimeTicks(0, 180)
		if len(ticks) != 5 {
			t.Fatalf("got %d ticks (%+v), want 5", len(ticks), ticks)
		}
		if ticks[0].Label != "0s" || ticks[1].Label != "45s" || ticks[4].Label != "180s" {
			t.Errorf("unexpected tick labels: %+v", ticks)
		}
	})

	t.Run("huge and 2^59 ranges cap tick count without stalling", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			min, max float64
		}{
			{"unix timestamp", 0, 1_700_000_000},
			{"2^59 boundary", float64(uint64(1) << 59), float64(uint64(1)<<59) + 1e16},
			{"huge span", 0, 1e20},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ticks := completionTimeTicks(tc.min, tc.max)
				if len(ticks) == 0 || len(ticks) > maxYAxisTickCount+1 {
					t.Errorf("tick count = %d, want in [1, %d]", len(ticks), maxYAxisTickCount+1)
				}
			})
		}
	})

	t.Run("invalid and non-finite ranges return nil", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			min, max float64
		}{
			{"equal", 10, 10},
			{"inverted", 20, 10},
			{"NaN min", math.NaN(), 10},
			{"NaN max", 0, math.NaN()},
			{"Inf max", 0, math.Inf(1)},
			{"Inf min", math.Inf(-1), 10},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if ticks := completionTimeTicks(tc.min, tc.max); ticks != nil {
					t.Errorf("ticks = %+v, want nil", ticks)
				}
			})
		}
	})

	t.Run("renderGraph handles huge completion time without OOM", func(t *testing.T) {
		b, err := New(Config{})
		if err != nil {
			t.Fatalf("New(): %v", err)
		}
		var stats [numSkillTestLevels + 1]Statistic
		stats[1] = Statistic{Correct: "10", Time: "1700000000"}
		data, err := b.renderGraph(&stats, "alice", FillStandard)
		if err != nil {
			t.Fatalf("renderGraph(): %v", err)
		}
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			t.Errorf("rendered image is not a valid PNG: %v", err)
		}
	})
}

func TestHistogramAttachmentHelpers(t *testing.T) {
	if got := histogramAttachmentName("alice", 0, "histogram.png"); got != "alice_histogram.png" {
		t.Errorf("got %q, want alice_histogram.png", got)
	}
	if got := histogramAttachmentName("alice", 1, "histogram.png"); got != "alice_1_histogram.png" {
		t.Errorf("got %q, want alice_1_histogram.png", got)
	}
	if got := histogramAttachmentName("围棋", 0, "histogram.png"); got != "histogram.png" {
		t.Errorf("got %q, want histogram.png", got)
	}
	if got := histogramAttachmentName("围棋", 2, "chart.svg"); got != "user2_histogram.svg" {
		t.Errorf("got %q, want user2_histogram.svg", got)
	}
	if got := histogramContentType("png"); got != "image/png" {
		t.Errorf("got %q, want image/png", got)
	}
	if got := histogramContentType("svg"); got != "image/svg+xml" {
		t.Errorf("got %q, want image/svg+xml", got)
	}

	b, err := New(Config{})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	stats := makeGraphTestStats(15)
	file, err := b.buildHistogramFile(&stats, "alice", FillWinner, 1)
	if err != nil {
		t.Fatalf("buildHistogramFile(): %v", err)
	}
	if file.Name != "alice_1_histogram.png" || file.ContentType != "image/png" {
		t.Errorf("file = (%q, %q), want (alice_1_histogram.png, image/png)", file.Name, file.ContentType)
	}
	raw, err := io.ReadAll(file.Reader)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
		t.Errorf("file reader is not valid PNG: %v", err)
	}
}
