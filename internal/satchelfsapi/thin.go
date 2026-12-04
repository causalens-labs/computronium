package satchelfsapi

import "time"

// thin picks which of a file's versions to drop so that keep remain; ats are their creation times in num order.
// It repeatedly drops the unprotected version with the least cost, the gap its neighbours would span relative to its age:
// (t_next - t_prev) / max(now - t_i, 1ms). Bursts collapse first and survivors approach geometric spacing in age.
// The latest is always kept, the oldest too when keep >= 3; an unprotected end uses its own time for the missing neighbour.
// Ties drop the older version.
func thin(ats []time.Time, keep int, now time.Time) []int {
	keep = max(keep, 1)
	alive := make([]int, len(ats))
	for i := range alive {
		alive[i] = i
	}
	var dropped []int
	for len(alive) > keep {
		best, bestCost := -1, 0.0
		for pos, i := range alive {
			if pos == len(alive)-1 || (pos == 0 && keep >= 3) {
				continue
			}
			prev, next := ats[i], ats[i]
			if pos > 0 {
				prev = ats[alive[pos-1]]
			}
			if pos < len(alive)-1 {
				next = ats[alive[pos+1]]
			}
			cost := float64(next.Sub(prev)) / float64(max(now.Sub(ats[i]), time.Millisecond))
			if best < 0 || cost < bestCost {
				best, bestCost = pos, cost
			}
		}
		dropped = append(dropped, alive[best])
		alive = append(alive[:best], alive[best+1:]...)
	}
	return dropped
}
