package app

import (
	"context"
	"sort"
	"time"

	"yingce/backend/internal/model"
	"yingce/backend/internal/repository"
)

const (
	publicModelAvailabilityMinimumSamples = 10
	publicModelAvailabilityCacheTTL       = 30 * time.Second
	publicModelAvailabilityRecentLimit    = 10
)

type publicModelAvailabilityKey struct {
	channelID string
	modelKey  string
}

type publicModelAvailabilityAccumulator struct {
	total   int
	success int
	latest  time.Time
}

func availabilityCacheCovers(cache map[publicModelAvailabilityKey]*PublicModelAvailability, requested map[publicModelAvailabilityKey]struct{}) bool {
	for key := range requested {
		if _, ok := cache[key]; !ok {
			return false
		}
	}
	return true
}

func copyRequestedAvailability(cache map[publicModelAvailabilityKey]*PublicModelAvailability, requested map[publicModelAvailabilityKey]struct{}) map[publicModelAvailabilityKey]*PublicModelAvailability {
	result := make(map[publicModelAvailabilityKey]*PublicModelAvailability, len(requested))
	// Compact sequence numbers for restricted catalogs so gaps never reveal
	// the number of calls to models outside the user's group.
	var visible []*PublicModelAvailabilityRun
	for key := range requested {
		if value, ok := cache[key]; ok {
			if len(requested) < len(cache) && len(value.RecentRuns) > 0 {
				item := *value
				item.RecentRuns = append([]PublicModelAvailabilityRun(nil), value.RecentRuns...)
				for i := range item.RecentRuns {
					visible = append(visible, &item.RecentRuns[i])
				}
				value = &item
			}
			result[key] = value
		}
	}
	sort.Slice(visible, func(i, j int) bool { return visible[i].Seq < visible[j].Seq })
	for i, run := range visible {
		run.Seq = int64(i)
	}
	return result
}

// publicModelAvailability builds a deliberately small public read model. The
// current binary Available field remains owned by the catalog/route-health
// logic; these values describe only recorded user-facing create outcomes.
//
// Availability is always computed across ALL enabled system channels (merged
// with the caller's channels) so a restricted user group can never poison the
// shared cache for other groups, and refresh is serialized to prevent cache
// stampedes.
func (s *Service) publicModelAvailability(channels []PublicChannelCatalog, now time.Time) (map[publicModelAvailabilityKey]*PublicModelAvailability, error) {
	return s.publicModelAvailabilityContext(context.Background(), channels, now)
}

func (s *Service) publicModelAvailabilityContext(ctx context.Context, channels []PublicChannelCatalog, now time.Time) (map[publicModelAvailabilityKey]*PublicModelAvailability, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	trendFrom := dayStart.AddDate(0, 0, -6)
	requestedKnown := make(map[publicModelAvailabilityKey]struct{})
	for _, channel := range channels {
		if channel.ID == "" {
			continue
		}
		for _, item := range channel.Models {
			requestedKnown[publicModelAvailabilityKey{channelID: channel.ID, modelKey: item.ModelKey}] = struct{}{}
		}
	}
	if len(requestedKnown) == 0 {
		return map[publicModelAvailabilityKey]*PublicModelAvailability{}, nil
	}

	// Fast path: 30s TTL cache hit covering all requested keys.
	s.modelAvailabilityMu.RLock()
	cache, at := s.modelAvailabilityCache, s.modelAvailabilityAt
	s.modelAvailabilityMu.RUnlock()
	age := now.Sub(at)
	if age >= 0 && age < publicModelAvailabilityCacheTTL && !at.Before(dayStart) && availabilityCacheCovers(cache, requestedKnown) {
		return copyRequestedAvailability(cache, requestedKnown), nil
	}

	result := s.modelAvailabilityRefresh.DoChan(dayStart.Format(time.DateOnly), func() (any, error) {
		queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		repo := s.repo.WithContext(queryCtx)
		// Collect ALL enabled system channels and their enabled models so the
		// shared cache is never scoped to a single restricted user group.
		allChannelIDSet := make(map[string]struct{}, len(channels))
		allKnown := make(map[publicModelAvailabilityKey]struct{}, len(requestedKnown))
		for _, channel := range channels {
			if channel.ID == "" {
				continue
			}
			allChannelIDSet[channel.ID] = struct{}{}
			for _, item := range channel.Models {
				allKnown[publicModelAvailabilityKey{channelID: channel.ID, modelKey: item.ModelKey}] = struct{}{}
			}
		}
		if systemChannels, chErr := repo.SystemChannels(true); chErr == nil && len(systemChannels) > 0 {
			enabledIDs := make([]string, 0, len(systemChannels))
			for _, ch := range systemChannels {
				if ch.Enabled && ch.ID != "" {
					enabledIDs = append(enabledIDs, ch.ID)
					allChannelIDSet[ch.ID] = struct{}{}
				}
			}
			if len(enabledIDs) > 0 {
				if modelsByCh, cmErr := repo.ChannelModelsByChannelIDs(enabledIDs, false); cmErr == nil {
					for chID, cms := range modelsByCh {
						for _, cm := range cms {
							if cm.Enabled && cm.ModelKey != "" {
								allKnown[publicModelAvailabilityKey{channelID: chID, modelKey: cm.ModelKey}] = struct{}{}
							}
						}
					}
				}
			}
		}
		allChannelIDs := make([]string, 0, len(allChannelIDSet))
		for id := range allChannelIDSet {
			allChannelIDs = append(allChannelIDs, id)
		}

		from := trendFrom
		filter7d := repository.PublicModelAvailabilityFilter{From: from, To: now, ChannelIDs: allChannelIDs}
		filter24h := repository.PublicModelAvailabilityFilter{From: now.Add(-24 * time.Hour), To: now, ChannelIDs: allChannelIDs}

		dailyRows, err := repo.PublicModelAvailabilityDailyStats(filter7d)
		if err != nil {
			return nil, err
		}
		windowRows, err := repo.PublicModelAvailabilityWindowStats(filter24h)
		if err != nil {
			return nil, err
		}
		recentRows, err := repo.PublicModelAvailabilityRecentResults(filter7d, publicModelAvailabilityRecentLimit)
		if err != nil {
			return nil, err
		}

		last24 := make(map[publicModelAvailabilityKey]*publicModelAvailabilityAccumulator, len(windowRows))
		for _, row := range windowRows {
			key := publicModelAvailabilityKey{channelID: row.ChannelID, modelKey: row.Model}
			if _, ok := allKnown[key]; !ok {
				continue
			}
			acc := &publicModelAvailabilityAccumulator{
				total:   row.Total,
				success: row.Success,
			}
			if row.LatestEpoch > 0 {
				acc.latest = time.Unix(row.LatestEpoch, 0).UTC()
			}
			last24[key] = acc
		}

		dayIndexByName := make(map[string]int, 7)
		for index := 0; index < 7; index++ {
			dayIndexByName[from.Add(time.Duration(index)*24*time.Hour).UTC().Format("2006-01-02")] = index
		}
		trend := make([]map[publicModelAvailabilityKey]*publicModelAvailabilityAccumulator, 7)
		for index := range trend {
			trend[index] = make(map[publicModelAvailabilityKey]*publicModelAvailabilityAccumulator)
		}
		for _, row := range dailyRows {
			key := publicModelAvailabilityKey{channelID: row.ChannelID, modelKey: row.Model}
			if _, ok := allKnown[key]; !ok {
				continue
			}
			segment, ok := dayIndexByName[row.Day]
			if !ok {
				continue
			}
			acc := &publicModelAvailabilityAccumulator{
				total:   row.Total,
				success: row.Success,
			}
			if row.LatestEpoch > 0 {
				acc.latest = time.Unix(row.LatestEpoch, 0).UTC()
			}
			trend[segment][key] = acc
		}

		recentMap := make(map[publicModelAvailabilityKey][]PublicModelAvailabilityRun)
		var seq int64
		for _, row := range recentRows {
			key := publicModelAvailabilityKey{channelID: row.ChannelID, modelKey: row.Model}
			if _, ok := allKnown[key]; !ok {
				continue
			}
			recentMap[key] = append(recentMap[key], PublicModelAvailabilityRun{
				Seq: seq, Success: row.Status == model.ApiCallStatusSucceeded,
			})
			seq++
		}

		fullResult := make(map[publicModelAvailabilityKey]*PublicModelAvailability, len(allKnown))
		for key := range allKnown {
			primary := last24[key]
			runs := recentMap[key]
			if runs == nil {
				runs = []PublicModelAvailabilityRun{}
			}
			results := make([]bool, len(runs))
			for i, run := range runs {
				results[i] = run.Success
			}
			item := &PublicModelAvailability{
				Trend7d:       make([]PublicModelAvailabilityDay, 0, 7),
				RecentResults: results,
				RecentRuns:    runs,
				DataState:     publicAvailabilityState(sampleCount(primary), publicModelAvailabilityMinimumSamples),
				ComputedAt:    now,
			}
			if primary != nil {
				item.SampleCount = primary.total
				if primary.total >= publicModelAvailabilityMinimumSamples {
					item.Rate24h = publicAvailabilityRate(primary)
				}
				if !primary.latest.IsZero() {
					latest := primary.latest.UTC()
					item.DataThrough = &latest
				}
			}
			for index := range trend {
				bucket := trend[index][key]
				bucketStart := from.Add(time.Duration(index) * 24 * time.Hour)
				day := PublicModelAvailabilityDay{
					Day:         bucketStart.UTC().Format("2006-01-02"),
					SampleCount: sampleCount(bucket),
					DataState:   publicAvailabilityState(sampleCount(bucket), publicModelAvailabilityMinimumSamples),
				}
				if bucket != nil {
					if bucket.total >= publicModelAvailabilityMinimumSamples {
						day.Rate = publicAvailabilityRate(bucket)
					}
					if !bucket.latest.IsZero() && (item.DataThrough == nil || bucket.latest.After(*item.DataThrough)) {
						latest := bucket.latest.UTC()
						item.DataThrough = &latest
					}
				}
				item.Trend7d = append(item.Trend7d, day)
			}
			fullResult[key] = item
		}
		s.modelAvailabilityMu.Lock()
		s.modelAvailabilityCache = fullResult
		s.modelAvailabilityAt = now
		s.modelAvailabilityMu.Unlock()
		return fullResult, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-result:
		if res.Err != nil {
			return nil, res.Err
		}
		return copyRequestedAvailability(res.Val.(map[publicModelAvailabilityKey]*PublicModelAvailability), requestedKnown), nil
	}
}

func addAvailabilityLog(target map[publicModelAvailabilityKey]*publicModelAvailabilityAccumulator, key publicModelAvailabilityKey, log model.ApiCallLog) {
	item := target[key]
	if item == nil {
		item = &publicModelAvailabilityAccumulator{}
		target[key] = item
	}
	item.total++
	if log.Status == model.ApiCallStatusSucceeded {
		item.success++
	}
	if log.CreatedAt.After(item.latest) {
		item.latest = log.CreatedAt
	}
}

func sampleCount(item *publicModelAvailabilityAccumulator) int {
	if item == nil {
		return 0
	}
	return item.total
}

func publicAvailabilityRate(item *publicModelAvailabilityAccumulator) *float64 {
	if item == nil || item.total == 0 {
		return nil
	}
	rate := float64(item.success) / float64(item.total)
	return &rate
}

func publicAvailabilityState(samples int, minimum int) PublicModelAvailabilityDataState {
	switch {
	case samples == 0:
		return PublicModelAvailabilityNoData
	case samples < minimum:
		return PublicModelAvailabilityInsufficient
	default:
		return PublicModelAvailabilityReady
	}
}

func attachPublicModelAvailability(channels []PublicChannelCatalog, availability map[publicModelAvailabilityKey]*PublicModelAvailability) {
	for channelIndex := range channels {
		for modelIndex := range channels[channelIndex].Models {
			item := channels[channelIndex].Models[modelIndex]
			if value := availability[publicModelAvailabilityKey{channelID: channels[channelIndex].ID, modelKey: item.ModelKey}]; value != nil {
				channels[channelIndex].Models[modelIndex].Availability = value
			}
		}
	}
}
