package core

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// RecordGamePlayTime updates only session fields under the store lock. A stale
// game snapshot must not replace concurrent sync, metadata, or backup changes.
func (s *Store) RecordGamePlayTime(gameID string, duration time.Duration, endedAt time.Time) error {
	if duration < 0 || endedAt.IsZero() {
		return errors.New("invalid game session duration or end time")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	gameID = strings.TrimSpace(gameID)
	if _, deleted := s.state.Tombstones.Games[gameID]; deleted {
		return fmt.Errorf("game %s was deleted", gameID)
	}
	for index := range s.state.Games {
		game := &s.state.Games[index]
		if game.ID != gameID {
			continue
		}
		if game.ManagementDisabled {
			return fmt.Errorf("game %s is not managed", gameID)
		}
		previousGame, previousCatalog := *game, s.state.CatalogSync
		game.PlayTime += duration.Minutes()
		if game.LastPlayed == nil || endedAt.After(*game.LastPlayed) {
			game.LastPlayed = &endedAt
		}
		game.LaunchRestoreOverride = nil
		now := time.Now()
		applyGameChangeTimestamps(game, previousGame, now)
		s.state.CatalogSync.Dirty = true
		s.state.CatalogSync.LastQueuedAt = &now
		if err := s.saveLocked(); err != nil {
			*game, s.state.CatalogSync = previousGame, previousCatalog
			return err
		}
		return nil
	}
	return fmt.Errorf("game %s not found", gameID)
}
