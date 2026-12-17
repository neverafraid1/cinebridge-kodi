// Package progress defines conflict-safe playback updates.
package progress

// Snapshot contains server state as observed immediately before a playback.
type Snapshot struct {
	Offset     int64 `json:"offset"`
	Count      int   `json:"count"`
	LastViewed int64 `json:"lastViewed"`
}
type Record struct {
	ID        string   `json:"id"`
	Scope     string   `json:"-"`
	Server    string   `json:"-"`
	Key       string   `json:"key"`
	State     string   `json:"state"`
	Seq       int64    `json:"seq"`
	Offset    int64    `json:"offset"`
	Duration  int64    `json:"duration"`
	Base      Snapshot `json:"-"`
	Conflict  bool     `json:"conflict"`
	Attempted bool     `json:"attempted,omitempty"`
}

func (s Snapshot) Equal(other Snapshot) bool {
	return s.Offset == other.Offset && s.Count == other.Count && s.LastViewed == other.LastViewed
}

// MatchesOutcome reports whether observed remote state already reflects the
// effect of r after an interrupted or uncertain Timeline request.
func (r Record) MatchesOutcome(observed Snapshot) bool {
	if r.Duration > 0 && r.State == "stopped" && r.Offset >= (r.Duration*9)/10 {
		return observed.Offset == 0 && observed.Count >= r.Base.Count+1 && observed.LastViewed >= r.Base.LastViewed
	}
	return observed.Offset == r.Offset && observed.Count == r.Base.Count && observed.LastViewed >= r.Base.LastViewed
}

// LocalSnapshot derives the expected local watch state after applying r locally.
func LocalSnapshot(r Record, nowUnix int64) Snapshot {
	snap := r.Base
	if r.Duration > 0 && r.State == "stopped" && r.Offset >= (r.Duration*9)/10 {
		snap.Offset = 0
		snap.Count = r.Base.Count + 1
		if nowUnix > snap.LastViewed {
			snap.LastViewed = nowUnix
		}
		return snap
	}
	snap.Offset = r.Offset
	if r.Offset > 0 && nowUnix > snap.LastViewed {
		snap.LastViewed = nowUnix
	}
	return snap
}
