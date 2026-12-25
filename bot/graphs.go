package bot

import (
	"bytes"
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
	"gonum.org/v1/plot"
	"gonum.org/v1/plot/plotter"
	"gonum.org/v1/plot/vg"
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

func (b *Bot) renderGraph(statArray *[23]Statistic, username string, fillType FillType) ([]byte, error) {
	if b.cfg.HistogramFile == "" {
		return nil, errors.New("histogram file path is not configured")
	}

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

	histogram.Y.Tick.Marker = plot.TickerFunc(func(min, max float64) []plot.Tick {
		var ticks []plot.Tick
		for seconds := min; seconds <= max; seconds += 45 {
			ticks = append(ticks, plot.Tick{
				Value: float64(seconds),
				Label: fmt.Sprintf("%ds", int(seconds)),
			})
		}
		return ticks
	})

	// rotate x-axis labels
	histogram.X.Tick.Label.Rotation = -45

	format := strings.TrimPrefix(strings.ToLower(filepath.Ext(b.cfg.HistogramFile)), ".")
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

func (b *Bot) createAndSendGraph(statArray *[23]Statistic, username string, fillType FillType, message *discordgo.MessageCreate, session discordSender) error {
	imgBytes, err := b.renderGraph(statArray, username, fillType)
	if err != nil {
		return err
	}
	if err := b.writeHistogramFile(imgBytes); err != nil {
		return err
	}
	if _, err := session.ChannelFileSend(message.ChannelID, filepath.Base(b.cfg.HistogramFile), bytes.NewReader(imgBytes)); err != nil {
		return fmt.Errorf("sending histogram image: %w", err)
	}
	return nil
}
