//go:build race

package pg

// The race detector makes sync.Pool drop items at random and instruments allocation, so
// allocation counts are not meaningful under -race.
const raceEnabled = true
