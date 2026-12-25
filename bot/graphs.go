package bot

import (
	"bytes"
	"fmt"
	"image/color"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
	"gonum.org/v1/plot"
	"gonum.org/v1/plot/plotter"
	"gonum.org/v1/plot/vg"
	"gonum.org/v1/plot/vg/draw"
)

const (
	defaultHistogramName = "histogram.png"
	baseYAxisTickStep    = 45.0
	targetYAxisTicks     = 10.0
	maxYAxisTickCount    = 20
)

// FillType defines the color scheme for histogram bars.
type FillType int

const (
	// FillStandard renders histogram bars in the default blue color.
	FillStandard FillType = iota
	// FillWinner renders histogram bars in green.
	FillWinner
	// FillLoser renders histogram bars in red.
	FillLoser
)

func (b *Bot) histogramNameAndFormat() (string, string) {
	if b.cfg.HistogramFile == "" {
		return defaultHistogramName, "png"
	}
	name := filepath.Base(b.cfg.HistogramFile)
	format := strings.TrimPrefix(strings.ToLower(filepath.Ext(b.cfg.HistogramFile)), ".")
	return name, format
}

func formatSecondsTick(seconds float64) string {
	if seconds >= math.MinInt64 && seconds < float64(math.MaxInt64) {
		return strconv.FormatInt(int64(seconds), 10) + "s"
	}
	return fmt.Sprintf("%.0fs", seconds)
}

func completionTimeTicks(minVal, maxVal float64) []plot.Tick {
	if math.IsNaN(minVal) || math.IsNaN(maxVal) || math.IsInf(minVal, 0) || math.IsInf(maxVal, 0) || maxVal <= minVal {
		return nil
	}
	span := maxVal - minVal
	if math.IsNaN(span) || math.IsInf(span, 0) || span <= 0 {
		return nil
	}

	step := baseYAxisTickStep
	if needed := math.Ceil((span/targetYAxisTicks)/baseYAxisTickStep) * baseYAxisTickStep; needed > step {
		step = needed
	}
	// Guard float64 ULP stalls at large magnitudes (for example >= 2^59).
	if minVal+step == minVal || maxVal-step == maxVal {
		step = span / targetYAxisTicks
		if step <= 0 || math.IsNaN(step) || math.IsInf(step, 0) || minVal+step == minVal {
			return []plot.Tick{
				{Value: minVal, Label: formatSecondsTick(minVal)},
				{Value: maxVal, Label: formatSecondsTick(maxVal)},
			}
		}
	}

	ticks := make([]plot.Tick, 0, maxYAxisTickCount+1)
	for i := range maxYAxisTickCount + 1 {
		seconds := minVal + float64(i)*step
		if seconds > maxVal {
			break
		}
		ticks = append(ticks, plot.Tick{
			Value: seconds,
			Label: formatSecondsTick(seconds),
		})
	}
	return ticks
}

func (b *Bot) renderGraph(statArray *[numSkillTestLevels + 1]Statistic, username string, fillType FillType) ([]byte, error) {
	// extract relevant values from the array of Statistics
	completionTimes := make(plotter.Values, numSkillTestLevels)
	for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
		levelTime, err := strconv.Atoi(statArray[popLevel].Time)
		if err != nil {
			continue
		}
		completionTimes[popLevel-1] = float64(levelTime)
	}

	// construct histogram from completion time data
	histogram := plot.New()
	bars, err := plotter.NewBarChart(completionTimes, 10)
	if err != nil {
		return nil, fmt.Errorf("creating histogram bar chart: %w", err)
	}

	// bar color handling
	switch fillType {
	case FillStandard:
		bars.Color = color.RGBA{B: 128, A: 255}
	case FillWinner:
		bars.Color = color.RGBA{G: 128, A: 255}
	case FillLoser:
		bars.Color = color.RGBA{R: 128, A: 255}
	}

	histogram.Add(bars)

	// label histogram
	histogram.Title.Text = "Skill Test Histogram: " + username
	histogram.X.Label.Text = "Skill Test Level"
	histogram.Y.Label.Text = "Completion Time"

	// add title padding
	histogram.Title.Padding = vg.Points(30)

	// label the x-axis
	histogram.X.Tick.Marker = plot.TickerFunc(func(min, max float64) []plot.Tick {
		ticks := make([]plot.Tick, numSkillTestLevels)
		for popLevel := 1; popLevel <= numSkillTestLevels; popLevel++ {
			ticks[popLevel-1] = plot.Tick{
				Value: float64(popLevel - 1),
				Label: popToLevel(popLevel),
			}
		}
		return ticks
	})

	histogram.Y.Tick.Marker = plot.TickerFunc(completionTimeTicks)

	// Rotate x-axis labels clockwise 45 degrees and anchor top-left below ticks.
	histogram.X.Tick.Label.Rotation = -math.Pi / 4
	histogram.X.Tick.Label.XAlign = draw.XLeft
	histogram.X.Tick.Label.YAlign = draw.YTop

	_, format := b.histogramNameAndFormat()
	writerTo, err := histogram.WriterTo(6*vg.Inch, 4*vg.Inch, format)
	if err != nil {
		return nil, fmt.Errorf("rendering histogram plot: %w", err)
	}

	var buf bytes.Buffer
	if _, err := writerTo.WriteTo(&buf); err != nil {
		return nil, fmt.Errorf("encoding histogram plot: %w", err)
	}

	return buf.Bytes(), nil
}

func (b *Bot) writeHistogramFile(data []byte) error {
	if b.cfg.HistogramFile == "" {
		return nil
	}

	b.graphMu.Lock()
	defer b.graphMu.Unlock()

	dir := filepath.Dir(b.cfg.HistogramFile)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("creating histogram directory: %w", err)
		}
	}

	tmpFile, err := os.CreateTemp(dir, filepath.Base(b.cfg.HistogramFile)+".tmp.*")
	if err != nil {
		return fmt.Errorf("creating temporary histogram file: %w", err)
	}
	tmpName := tmpFile.Name()
	cleanupTemp := true
	defer func() {
		if cleanupTemp {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("writing temporary histogram file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("syncing temporary histogram file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("closing temporary histogram file: %w", err)
	}

	if err := os.Rename(tmpName, b.cfg.HistogramFile); err != nil {
		return fmt.Errorf("renaming temporary histogram file: %w", err)
	}
	cleanupTemp = false

	return nil
}

func histogramContentType(format string) string {
	switch format {
	case "png":
		return "image/png"
	case "svg":
		return "image/svg+xml"
	case "jpg", "jpeg":
		return "image/jpeg"
	default:
		return "application/octet-stream"
	}
}

func histogramAttachmentName(username string, index int, baseName string) string {
	ext := filepath.Ext(baseName)
	if ext == "" {
		ext = ".png"
	}
	var slug strings.Builder
	for _, r := range username {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			slug.WriteRune(r)
		}
		if slug.Len() >= 32 {
			break
		}
	}
	if slug.Len() == 0 {
		if index > 0 {
			return fmt.Sprintf("user%d_histogram%s", index, ext)
		}
		return baseName
	}
	if index > 0 {
		return fmt.Sprintf("%s_%d_histogram%s", slug.String(), index, ext)
	}
	return fmt.Sprintf("%s_histogram%s", slug.String(), ext)
}

func (b *Bot) renderAndSaveGraph(statArray *[numSkillTestLevels + 1]Statistic, username string, fillType FillType) ([]byte, error) {
	imgBytes, err := b.renderGraph(statArray, username, fillType)
	if err != nil {
		return nil, err
	}
	if err := b.writeHistogramFile(imgBytes); err != nil {
		log.Printf("Warning: failed to write histogram file %q: %v", b.cfg.HistogramFile, err)
	}
	return imgBytes, nil
}

func (b *Bot) buildHistogramFile(statArray *[numSkillTestLevels + 1]Statistic, username string, fillType FillType, index int) (*discordgo.File, error) {
	imgBytes, err := b.renderAndSaveGraph(statArray, username, fillType)
	if err != nil {
		return nil, err
	}
	baseName, format := b.histogramNameAndFormat()
	return &discordgo.File{
		Name:        histogramAttachmentName(username, index, baseName),
		ContentType: histogramContentType(format),
		Reader:      bytes.NewReader(imgBytes),
	}, nil
}

func (b *Bot) createAndSendGraph(statArray *[numSkillTestLevels + 1]Statistic, username string, fillType FillType, message *discordgo.MessageCreate, session discordSender) error {
	imgBytes, err := b.renderAndSaveGraph(statArray, username, fillType)
	if err != nil {
		return err
	}
	filename, _ := b.histogramNameAndFormat()
	if _, err := session.ChannelFileSend(message.ChannelID, filename, bytes.NewReader(imgBytes)); err != nil {
		return fmt.Errorf("sending histogram image: %w", err)
	}
	return nil
}
