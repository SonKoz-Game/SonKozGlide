package glide

import "strings"

const defaultStrategyID = "ttl-split"

type desyncMode int

const (
	// modeSplit sends the hello in two segments.
	modeSplit desyncMode = iota
	// modeFakeSplit sends a decoy in place of the head, up to the split point.
	modeFakeSplit
	// modeFakeWhole does so for all of the hello but its last byte.
	modeFakeWhole
	// modeDisorder makes the head arrive after the rest.
	modeDisorder
)

type strategy struct {
	ID       string
	Mode     desyncMode
	TTL      int
	SplitPos int
	SplitSNI bool
}

func (s strategy) usesDecoy() bool { return s.Mode == modeFakeSplit || s.Mode == modeFakeWhole }

var strategyCatalog = []strategy{
	{ID: "ttl-split", Mode: modeFakeSplit, TTL: 5, SplitSNI: true},
	{ID: "ttl-fake", Mode: modeFakeWhole, TTL: 5},
	{ID: "disorder", Mode: modeDisorder, TTL: 1, SplitSNI: true},
	{ID: "ttl-split-mid", Mode: modeFakeSplit, TTL: 4, SplitSNI: true},
	{ID: "ttl-split-high", Mode: modeFakeSplit, TTL: 6, SplitSNI: true},
	{ID: "ttl-split-low", Mode: modeFakeSplit, TTL: 3, SplitSNI: true},
	{ID: "ttl-fake-low", Mode: modeFakeWhole, TTL: 3},
	{ID: "ttl-fake-high", Mode: modeFakeWhole, TTL: 7},
	{ID: "split-sni", Mode: modeSplit, SplitSNI: true},
	{ID: "split-pos", Mode: modeSplit, SplitPos: 1},
}

func strategyByID(id string) (strategy, bool) {
	for _, s := range strategyCatalog {
		if s.ID == id {
			return s, true
		}
	}
	return strategy{}, false
}

// normalizeStrategy returns id if it can be used here, else the first that can.
func normalizeStrategy(id string, decoys bool) string {
	return strategyOrder(strings.TrimSpace(id), decoys)[0].ID
}

func strategyOrder(preferred string, decoys bool) []strategy {
	out := make([]strategy, 0, len(strategyCatalog))
	for _, first := range []bool{true, false} {
		for _, s := range strategyCatalog {
			if (s.ID == preferred) == first && (decoys || !s.usesDecoy()) {
				out = append(out, s)
			}
		}
	}
	return out
}
