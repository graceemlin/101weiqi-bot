package bot

import (
	"errors"
	"time"
)

var errFollowLimitReached = errors.New("hourly follow limit reached")

func (b *Bot) acquireCommandSlot() bool {
	if b.cmdSem == nil {
		return true
	}
	select {
	case b.cmdSem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (b *Bot) releaseCommandSlot() {
	if b.cmdSem == nil {
		return
	}
	<-b.cmdSem
}

// checkUserCooldown checks and updates per-user command rate limiting.
func (b *Bot) checkUserCooldown(userID string) (time.Duration, bool) {
	if b.cfg.CommandCooldown <= 0 || userID == "" {
		return 0, true
	}
	now := b.currentTime()

	b.limitMu.Lock()
	defer b.limitMu.Unlock()

	if b.userLastCommand == nil {
		b.userLastCommand = make(map[string]time.Time)
	}
	if last, ok := b.userLastCommand[userID]; ok {
		if elapsed := now.Sub(last); elapsed < b.cfg.CommandCooldown {
			return b.cfg.CommandCooldown - elapsed, false
		}
	}
	if len(b.userLastCommand) > 1024 {
		for id, ts := range b.userLastCommand {
			if now.Sub(ts) >= b.cfg.CommandCooldown {
				delete(b.userLastCommand, id)
			}
		}
	}
	b.userLastCommand[userID] = now
	return 0, true
}

func (b *Bot) pruneFollowTimestampsLocked(now time.Time) {
	cutoff := now.Add(-time.Hour)
	keep := 0
	for keep < len(b.followTimestamps) && !b.followTimestamps[keep].After(cutoff) {
		keep++
	}
	if keep > 0 {
		b.followTimestamps = append(b.followTimestamps[:0], b.followTimestamps[keep:]...)
	}
}

func (b *Bot) hasFollowQuota() bool {
	if b.cfg.MaxFollowsPerHour <= 0 {
		return true
	}
	now := b.currentTime()
	b.limitMu.Lock()
	defer b.limitMu.Unlock()
	b.pruneFollowTimestampsLocked(now)
	return len(b.followTimestamps) < b.cfg.MaxFollowsPerHour
}

func (b *Bot) tryReserveFollowQuota() bool {
	if b.cfg.MaxFollowsPerHour <= 0 {
		return true
	}
	now := b.currentTime()
	b.limitMu.Lock()
	defer b.limitMu.Unlock()
	b.pruneFollowTimestampsLocked(now)
	if len(b.followTimestamps) >= b.cfg.MaxFollowsPerHour {
		return false
	}
	b.followTimestamps = append(b.followTimestamps, now)
	return true
}
