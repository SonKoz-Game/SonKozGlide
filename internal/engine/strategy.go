package engine

import (
	"sort"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/internal/desync"
)

// Strategy is a way to send the start of a connection past the DPI.
type Strategy = desync.Strategy

var (
	firstByte   = []desync.Position{desync.AfterFirstByte}
	byteAndName = []desync.Position{desync.AfterFirstByte, desync.MiddleOfDomain}
)

// strategyCatalog starts with strategies that suit any site.
var strategyCatalog = []Strategy{
	{ID: "md5-disorder2", Fake: true, Split: firstByte, Reverse: true, MD5: true, TTL: 5, QUICTTL: 5},
	{ID: "ttl-fake", Fake: true, TTL: 5, QUICTTL: 5},
	{ID: "ttl-hostfake", FakeName: true, TTL: 5, QUICTTL: 5},
	{ID: "md5-split", Fake: true, FakePieces: true, Split: firstByte, MD5: true, TTL: 4, QUICTTL: 4},
	{ID: "md5-disorder", Fake: true, Split: byteAndName, Reverse: true, MD5: true, QUICTTL: 5},
	{ID: "md5-fake", Fake: true, MD5: true, QUICTTL: 5},
	{ID: "badseq-disorder", Fake: true, Split: firstByte, Reverse: true, MD5: true, BadSeq: true, TTL: 6, QUICTTL: 6},
	{ID: "badseq-split", Fake: true, Split: firstByte, MD5: true, BadSeq: true, TTL: 5, QUICTTL: 5},
	{ID: "seqovl-split", Split: firstByte, Overlap: 681, QUICTTL: 5},
	{ID: "plain-disorder", Split: byteAndName, Reverse: true, QUICTTL: 5},
}

var ispPreferredStrategy = map[ISPProfile]string{
	ISPTurkTelekom: "md5-disorder2",
	ISPSuperonline: "md5-split",
	ISPVodafone:    "badseq-disorder",
	ISPGeneric:     "md5-disorder2",
}

func strategyByID(id string) (Strategy, bool) {
	for _, s := range strategyCatalog {
		if s.ID == id {
			return s, true
		}
	}
	return Strategy{}, false
}

func isKnownStrategy(id string) bool {
	_, ok := strategyByID(id)
	return ok
}

func preferredStrategy(profile ISPProfile) string {
	return ispPreferredStrategy[profile]
}

func strategyOrder(preferred string, demoted string) []Strategy {
	adaptiveMu.Lock()
	state := loadAdaptiveStateLocked()
	adaptiveMu.Unlock()

	now := time.Now()
	type ranked struct {
		strategy Strategy
		score    float64
	}
	list := make([]ranked, 0, len(strategyCatalog))
	for order, s := range strategyCatalog {
		stats, hasStats := state.ProfileStats[s.ID]
		list = append(list, ranked{
			strategy: s,
			score:    adaptiveProfileScore(stats, hasStats, order, now, state.LastProfile == s.ID),
		})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].score < list[j].score })

	result := make([]Strategy, 0, len(list))
	if s, ok := strategyByID(preferred); ok && preferred != demoted {
		result = append(result, s)
	}
	var tail []Strategy
	for _, item := range list {
		switch item.strategy.ID {
		case preferred:
			if preferred != demoted {
				continue
			}
			tail = append(tail, item.strategy)
		case demoted:
			tail = append(tail, item.strategy)
		default:
			result = append(result, item.strategy)
		}
	}
	return append(result, tail...)
}

func LearnedStrategy() (string, float64, bool) {
	adaptiveMu.Lock()
	state := loadAdaptiveStateLocked()
	adaptiveMu.Unlock()

	best := ""
	bestScore := 0.0
	for _, s := range strategyCatalog {
		stats, ok := state.ProfileStats[s.ID]
		if !ok || stats.LastSuccessAt.IsZero() {
			continue
		}
		score := adaptiveProfileScore(stats, true, 0, time.Now(), state.LastProfile == s.ID)
		if best == "" || score < bestScore {
			best = s.ID
			bestScore = score
		}
	}
	if best == "" {
		return "", 0, false
	}
	return best, clamp01(state.ProfileStats[best].SuccessEWMA), true
}
